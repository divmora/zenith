package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/divmora/zenith/internal/harness"
	"github.com/divmora/zenith/internal/persona"
	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

const runUsage = `Usage: zenith run --task "..." [flags]
       zenith run --persona NAME [--task "..."] [flags]

Run one task in a git repository: zenith creates a branch, lets the model
explore, edit and test, and commits the result on that branch.

With --persona (see zenith personas), the model works as a specialist
(security, performance, UX, maintainability, tests, docs) and the persona's
default task is used unless you pass --task.

With --worktree, all of that happens in a new git worktree instead, so your
checkout is never touched; the result's "worktree" field says where it is.

With --approve-plan, the model only explores (read-only) and proposes a
plan; zenith saves --checkpoint and exits 10. Continue with zenith resume.

Output: progress for humans on stderr; the result JSON on stdout (or in
--result). With --events, a JSON event per line (use "-" for stdout).
When the checks pass, a separate review looks for bugs, claims in the summary
that nothing supports and gaps in the checks; --no-review turns it off.
With --price, usage also reports the cost; --max-cost limits it.
Exit codes: 0 done, 10 awaiting plan approval, 20 budget exceeded,
30 task failed, 1 internal error, 2 invalid usage.

Flags:
`

type runFlags struct {
	task, taskFile, workspace, model string
	approvePlan                      bool
	persona, personaFile             string
	checkpoint                       string
	approve                          bool
	feedback, feedbackFile, notes    string
	maxSteps, maxTokens              int
	timeout                          time.Duration
	events, result, branch           string
	branchPrefix                     string
	allowDirty, quiet, noStream      bool
	worktree                         bool
	worktreeDir                      string
	personaInfo                      *protocol.Persona
	verify                           multiFlag
	noVerify                         bool
	maxFixAttempts, contextTokens    int
	maxFixSteps                      int
	noRedact                         bool
	eventsLevel                      string
	checkTimeout                     time.Duration
	noReview                         bool
	reviewModel                      string
	maxReviewTokens, maxReviewRounds int
	verbose                          bool
	passEnv                          string
	commitName, commitEmail          string
	coAuthors                        multiFlag
	commitPrefix                     optFlag
	prices                           multiFlag
	priceCurrency                    string
	maxCost                          float64
	scan                             *harness.ScanConfig   // zenith scan
	revise                           *harness.ReviseConfig // zenith revise
}

// baseFlags registers the flags run, resume and scan share: where to work,
// limits and output.
func baseFlags(fs *flag.FlagSet, f *runFlags) {
	fs.StringVar(&f.workspace, "workspace", ".", "git repository to work in")
	fs.IntVar(&f.maxSteps, "max-steps", 100, "maximum model calls")
	fs.IntVar(&f.maxTokens, "max-tokens", 5_000_000, "maximum input+output tokens over the run")
	fs.DurationVar(&f.timeout, "timeout", time.Hour, "maximum run time")
	fs.Float64Var(&f.maxCost, "max-cost", 0, "maximum cost of the whole task, in --price-currency (needs --price for every model; 0 = no limit)")
	fs.Var(&f.prices, "price", "[PROVIDER:MODEL=]INPUT,OUTPUT or ...=INPUT,CACHED_INPUT,CACHE_WRITE,OUTPUT, per 1M tokens (repeatable; without a model it applies to every model without its own; env ZENITH_PRICES, ;-separated)")
	fs.StringVar(&f.priceCurrency, "price-currency", "", "currency of --price and --max-cost, reported with the cost (env ZENITH_PRICE_CURRENCY; on resume, the checkpoint's; default USD)")
	fs.StringVar(&f.events, "events", "", "write JSON events to this file (- for stdout)")
	fs.StringVar(&f.result, "result", "", "write the result JSON to this file instead of stdout")
	fs.StringVar(&f.eventsLevel, "events-level", "full", "what --events records: full, or summary (no tool or check output)")
	fs.IntVar(&f.contextTokens, "context-tokens", 0, "the model's context window; the conversation is compacted before 75% of it (0 = the model's own where zenith knows it, else 128000)")
	fs.BoolVar(&f.quiet, "quiet", false, "no progress on stderr")
	fs.BoolVar(&f.noStream, "no-stream", false, "use non-streaming model calls")
	fs.BoolVar(&f.verbose, "verbose", false, "debug logging on stderr")
}

// commonFlags registers the flags run and resume share.
func commonFlags(fs *flag.FlagSet, f *runFlags) {
	workFlags(fs, f)
	fs.StringVar(&f.branch, "branch", "", "branch to create (default <branch-prefix><slug>-<random>, the slug saying what the change does; on resume, overrides the checkpoint's branch)")
	fs.StringVar(&f.branchPrefix, "branch-prefix", "", "prefix of generated branch names, e.g. ai/ (env ZENITH_BRANCH_PREFIX; on resume, the checkpoint's; default zenith/)")
}

// workFlags registers the flags of every command that changes code.
func workFlags(fs *flag.FlagSet, f *runFlags) {
	baseFlags(fs, f)
	fs.BoolVar(&f.allowDirty, "allow-dirty", false, "start even if the work tree has uncommitted changes (they are committed with the result)")
	fs.BoolVar(&f.worktree, "worktree", false, "work in a new git worktree; your checkout (branch, uncommitted changes) is not touched")
	fs.StringVar(&f.worktreeDir, "worktree-dir", "", "where to create the worktree (default: user cache dir, zenith/worktrees/...)")
	fs.StringVar(&f.passEnv, "pass-env", "", "comma-separated extra env vars that commands the model runs may see")
	fs.Var(&f.verify, "verify", "check command zenith runs after the agent finishes (repeatable; default: detected from the project, e.g. make test)")
	fs.BoolVar(&f.noVerify, "no-verify", false, "don't run checks after the agent finishes")
	fs.IntVar(&f.maxFixAttempts, "max-fix-attempts", 3, "times failing checks go back to the agent to fix (0 = report only)")
	fs.IntVar(&f.maxFixSteps, "max-fix-steps", 15, "model calls one fix round may use before zenith checks again and counts the attempt (0 = no limit)")
	fs.BoolVar(&f.noReview, "no-review", false, "don't review the finished change in a separate conversation")
	fs.StringVar(&f.reviewModel, "review-model", "", "provider:model that reviews the change, comma-separated for fallbacks (env ZENITH_REVIEW_MODEL; default: the run's model)")
	fs.IntVar(&f.maxReviewTokens, "max-review-tokens", 500_000, "maximum input+output tokens of all reviews together, on top of --max-tokens")
	fs.IntVar(&f.maxReviewRounds, "max-review-rounds", 2, "times review remarks go back to the agent (0 = report only)")
	fs.BoolVar(&f.noRedact, "no-redact", false, "keep secret values in events and the result (by default they are replaced with [REDACTED])")
	fs.DurationVar(&f.checkTimeout, "check-timeout", 10*time.Minute, "timeout for each check command")
	fs.StringVar(&f.commitName, "commit-name", "", "author and committer name of zenith's commit (env ZENITH_COMMIT_NAME, then GIT_AUTHOR_NAME / GIT_COMMITTER_NAME; default Zenith)")
	fs.StringVar(&f.commitEmail, "commit-email", "", "author and committer email of zenith's commit (env ZENITH_COMMIT_EMAIL, then GIT_AUTHOR_EMAIL / GIT_COMMITTER_EMAIL; default zenith@noreply.divmora.com)")
	fs.Var(&f.coAuthors, "co-author", `add a "Co-authored-by: Name <email>" trailer to zenith's commit (repeatable)`)
	fs.Var(&f.commitPrefix, "commit-prefix", `start every commit subject with this, e.g. "[ai]" ("" for none; env ZENITH_COMMIT_PREFIX; on resume, the checkpoint's; default: none on the agent's subject, "zenith(<persona>):" on the task-derived fallback)`)
}

// commitIdentity resolves the commit identity, per field, from (first wins):
// the flag, ZENITH_COMMIT_*, the checkpoint (on resume), GIT_AUTHOR_* or
// GIT_COMMITTER_*. Empty fields get the harness defaults (the committer
// defaults to the author). --co-author replaces the checkpoint's list.
func commitIdentity(f runFlags, cp *protocol.Checkpoint, getenv func(string) string) protocol.CommitIdentity {
	var saved protocol.CommitIdentity
	if cp != nil && cp.Identity != nil {
		saved = *cp.Identity
	}
	name := firstTrimmed(f.commitName, getenv("ZENITH_COMMIT_NAME"))
	email := firstTrimmed(f.commitEmail, getenv("ZENITH_COMMIT_EMAIL"))
	id := protocol.CommitIdentity{
		AuthorName:     firstTrimmed(name, saved.AuthorName, getenv("GIT_AUTHOR_NAME")),
		AuthorEmail:    firstTrimmed(email, saved.AuthorEmail, getenv("GIT_AUTHOR_EMAIL")),
		CommitterName:  firstTrimmed(name, saved.CommitterName, getenv("GIT_COMMITTER_NAME")),
		CommitterEmail: firstTrimmed(email, saved.CommitterEmail, getenv("GIT_COMMITTER_EMAIL")),
		CoAuthors:      f.coAuthors.list(),
	}
	if id.CoAuthors == nil {
		id.CoAuthors = saved.CoAuthors
	}
	return id
}

func firstTrimmed(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func parse(fs *flag.FlagSet, args []string, stderr io.Writer) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return protocol.ExitDone, false
		}
		return protocol.ExitUsage, false
	}
	if fs.NArg() > 0 {
		return usageErr(stderr, "unexpected arguments: %s", strings.Join(fs.Args(), " ")), false
	}
	return 0, true
}

func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, runUsage)
		fs.PrintDefaults()
	}
	var f runFlags
	fs.StringVar(&f.task, "task", "", "the task to do")
	fs.StringVar(&f.taskFile, "task-file", "", "read the task from a file (- for stdin)")
	fs.StringVar(&f.model, "model", os.Getenv("ZENITH_MODEL"), "provider:model, comma-separated for fallbacks (env ZENITH_MODEL)")
	fs.StringVar(&f.persona, "persona", "", "use a built-in persona (see zenith personas); its default task is used when --task is not given")
	fs.StringVar(&f.personaFile, "persona-file", "", "use a persona from a Markdown file (same format as the built-ins)")
	fs.BoolVar(&f.approvePlan, "approve-plan", false, "stop after a read-only planning phase and wait for approval (needs --checkpoint)")
	fs.StringVar(&f.checkpoint, "checkpoint", "", "where to save the checkpoint when stopping for approval")
	commonFlags(fs, &f)
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	p, err := f.loadPersona()
	if err != nil {
		return f.fail(stderr, "%v", err)
	}
	if p != nil && f.task == "" && f.taskFile == "" {
		f.task = p.Task
		if f.task == "" {
			return f.fail(stderr, "persona %s has no default task; pass --task", p.Name)
		}
	}
	task, err := readTask(f.task, f.taskFile)
	if err != nil {
		return f.fail(stderr, "%v", err)
	}
	if f.noVerify && len(f.verify) > 0 {
		return f.fail(stderr, "use --verify or --no-verify, not both")
	}
	if f.approvePlan && f.checkpoint == "" {
		return f.fail(stderr, "--approve-plan needs --checkpoint FILE")
	}
	return execute(f, task, nil, stdout, stderr)
}

// loadPersona reads the persona the flags name, if any.
func (f *runFlags) loadPersona() (*persona.Persona, error) {
	var p persona.Persona
	var err error
	switch {
	case f.persona != "" && f.personaFile != "":
		return nil, errors.New("use --persona or --persona-file, not both")
	case f.persona != "":
		p, err = persona.Get(f.persona)
	case f.personaFile != "":
		p, err = persona.Load(f.personaFile)
		if abs, aerr := filepath.Abs(f.personaFile); aerr == nil {
			f.personaFile = abs
		}
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.personaInfo = p.Info()
	return &p, nil
}

const resumeUsage = `Usage: zenith resume --checkpoint FILE (--approve | --feedback "...") [flags]

Continue a task that stopped for plan approval. The workspace must be at the
checkpoint's base commit with a clean work tree (a fresh clone is fine), or
pass --worktree: then only the base commit has to exist in the repository.

--approve      implement the plan, then commit on the branch (exit 0);
               add --note "..." for small corrections on top of the plan
--feedback     revise the plan; the checkpoint is updated and zenith exits 10
               again for another review

The model defaults to the one that made the plan. Flags:
`

func cmdResume(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprint(stderr, resumeUsage)
		fs.PrintDefaults()
	}
	var f runFlags
	fs.StringVar(&f.checkpoint, "checkpoint", "", "checkpoint file from zenith run --approve-plan (updated on --feedback)")
	fs.BoolVar(&f.approve, "approve", false, "approve the plan and implement it")
	fs.StringVar(&f.feedback, "feedback", "", "ask for a revised plan with this feedback")
	fs.StringVar(&f.feedbackFile, "feedback-file", "", "read the feedback from a file (- for stdin)")
	fs.StringVar(&f.notes, "note", "", "with --approve: small corrections the agent should apply on top of the plan")
	fs.StringVar(&f.model, "model", "", "override the checkpoint's model (provider:model)")
	commonFlags(fs, &f)
	if code, ok := parse(fs, args, stderr); !ok {
		return code
	}
	if f.checkpoint == "" {
		return f.fail(stderr, "--checkpoint is required")
	}
	if f.feedbackFile != "" {
		fb, err := readTask(f.feedback, f.feedbackFile)
		if err != nil {
			return f.fail(stderr, "feedback: %v", err)
		}
		f.feedback = fb
	}
	if f.approve == (strings.TrimSpace(f.feedback) != "") {
		return f.fail(stderr, "pass exactly one of --approve or --feedback")
	}
	if f.notes != "" && !f.approve {
		return f.fail(stderr, "--note goes with --approve; use --feedback to ask for a new plan")
	}
	cp, err := harness.LoadCheckpoint(f.checkpoint)
	if err != nil {
		return f.fail(stderr, "%v", err)
	}
	if f.model == "" {
		f.model = cp.Model
	}
	return execute(f, cp.Task, cp, stdout, stderr)
}

// execute runs a task (new or resumed) and reports the result.
func execute(f runFlags, task string, cp *protocol.Checkpoint, stdout, stderr io.Writer) int {
	if f.model == "" {
		return f.fail(stderr, "no model: pass --model provider:model or set ZENITH_MODEL (providers: %s)", strings.Join(llm.Providers(), ", "))
	}
	if f.eventsLevel != "full" && f.eventsLevel != "summary" {
		return f.fail(stderr, "--events-level must be full or summary")
	}
	ws, err := policy.NewWorkspace(f.workspace)
	if err != nil {
		return f.fail(stderr, "%v", err)
	}
	for _, p := range []string{f.events, f.result, f.checkpoint} {
		if insideWorkspace(ws.Root, p) {
			return f.fail(stderr, "%s is inside the workspace; it would be committed with the result. Write it elsewhere.", p)
		}
	}

	level := slog.LevelWarn
	if f.verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))

	prices, err := parsePrices(os.Getenv("ZENITH_PRICES"), f.prices)
	if err != nil {
		return f.fail(stderr, "%v", err)
	}
	if f.maxCost < 0 {
		return f.fail(stderr, "--max-cost must not be negative")
	}
	model, err := newModel(f.model, logger)
	if err != nil {
		return f.fail(stderr, "%v", err)
	}
	review, err := reviewConfig(f, os.Getenv, logger)
	if err != nil {
		return f.fail(stderr, "%v", err)
	}

	// Event sinks.
	var sinks []func(protocol.Event)
	var eventsOut io.Writer
	if f.events == "-" {
		eventsOut = stdout
	} else if f.events != "" {
		ef, err := os.Create(f.events)
		if err != nil {
			return internalErr(stderr, "open events file: %v", err)
		}
		defer func() { _ = ef.Close() }()
		eventsOut = ef
	}
	if eventsOut != nil {
		enc := json.NewEncoder(eventsOut)
		summary := f.eventsLevel == "summary"
		sinks = append(sinks, func(e protocol.Event) {
			if summary {
				e = withoutOutput(e)
			}
			_ = enc.Encode(e)
		})
	}
	var prog *progress
	if !f.quiet {
		prog = &progress{w: stderr, resultPath: f.result}
		sinks = append(sinks, prog.event)
	}

	var extra []string
	for _, n := range strings.Split(f.passEnv, ",") {
		if n = strings.TrimSpace(n); n != "" {
			extra = append(extra, n)
		}
	}
	id := commitIdentity(f, cp, os.Getenv)
	cfg := harness.Config{
		CommitName:     id.AuthorName,
		CommitEmail:    id.AuthorEmail,
		CommitterName:  id.CommitterName,
		CommitterEmail: id.CommitterEmail,
		CoAuthors:      id.CoAuthors,
		CommitPrefix:   commitPrefix(f, os.LookupEnv),
		Task:           task,
		Persona:        f.personaInfo,
		PersonaFile:    f.personaFile,
		Model:          model,
		ModelSpec:      f.model,
		PlanFirst:      f.approvePlan,
		CheckpointPath: f.checkpoint,
		Resume:         cp,
		Approve:        f.approve,
		Feedback:       f.feedback,
		ApproveNotes:   f.notes,
		Verify:         f.verify.list(),
		NoVerify:       f.noVerify,
		MaxFixAttempts: fixAttempts(f.maxFixAttempts),
		MaxFixSteps:    fixSteps(f.maxFixSteps),
		Review:         review,
		NoRedact:       f.noRedact,
		CheckTimeout:   f.checkTimeout,
		ContextTokens:  f.contextTokens,
		Worktree:       f.worktree || f.worktreeDir != "",
		WorktreeDir:    f.worktreeDir,
		Tools:          tools.Default(),
		ToolEnv:        tools.DefaultEnv(ws, policy.CommandEnv(extra)),
		MaxSteps:       f.maxSteps,
		MaxTokens:      f.maxTokens,
		MaxCost:        f.maxCost,
		Prices:         prices,
		Currency:       firstTrimmed(f.priceCurrency, os.Getenv("ZENITH_PRICE_CURRENCY")),
		Timeout:        f.timeout,
		Branch:         f.branch,
		BranchPrefix:   firstTrimmed(f.branchPrefix, os.Getenv("ZENITH_BRANCH_PREFIX")),
		AllowDirty:     f.allowDirty,
		Logger:         logger,
		Scan:           f.scan,
		Revise:         f.revise,
		Emit: func(e protocol.Event) {
			for _, s := range sinks {
				s(e)
			}
		},
	}
	if prog != nil && !f.noStream {
		cfg.OnDelta = prog.delta
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := harness.Run(ctx, cfg)
	var setupErr *harness.SetupError
	if errors.As(err, &setupErr) {
		return f.fail(stderr, "%v", setupErr.Err)
	}
	if res == nil {
		return internalErr(stderr, "%v", err)
	}

	data, _ := json.MarshalIndent(res, "", "  ")
	switch {
	case f.result != "":
		if werr := os.WriteFile(f.result, append(data, '\n'), 0o644); werr != nil {
			return internalErr(stderr, "write result: %v", werr)
		}
	case f.events != "-":
		_, _ = fmt.Fprintln(stdout, string(data))
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "zenith: %v\n", err)
		return protocol.ExitInternal
	}
	return res.Status.ExitCode()
}

// newModel builds the client for a comma-separated list of model specs.
func newModel(specs string, logger *slog.Logger) (llm.Client, error) {
	var cfgs []llm.ModelConfig
	for _, spec := range strings.Split(specs, ",") {
		cfg, err := llm.ParseSpec(spec)
		if err != nil {
			return nil, err
		}
		cfg.Region = os.Getenv("AWS_REGION")
		cfgs = append(cfgs, cfg)
	}
	return llm.NewChain(cfgs, logger)
}

// reviewConfig reads the review flags; nil means no review.
func reviewConfig(f runFlags, getenv func(string) string, logger *slog.Logger) (*harness.ReviewConfig, error) {
	if f.noReview || f.scan != nil {
		return nil, nil
	}
	if f.maxReviewTokens <= 0 {
		return nil, errors.New("--max-review-tokens must be positive; use --no-review to turn the review off")
	}
	rc := &harness.ReviewConfig{MaxTokens: f.maxReviewTokens, MaxRounds: f.maxReviewRounds}
	spec := firstTrimmed(f.reviewModel, getenv("ZENITH_REVIEW_MODEL"))
	if spec == "" {
		return rc, nil
	}
	model, err := newModel(spec, logger)
	if err != nil {
		return nil, fmt.Errorf("review model: %w", err)
	}
	rc.Model, rc.ModelSpec = model, spec
	return rc, nil
}

// optFlag is a string flag that knows whether it was given, so "" can
// mean "none" rather than "default".
type optFlag struct {
	val string
	set bool
}

func (o *optFlag) String() string     { return o.val }
func (o *optFlag) Set(v string) error { o.val, o.set = v, true; return nil }

// commitPrefix resolves --commit-prefix, then ZENITH_COMMIT_PREFIX; nil
// leaves it to the checkpoint or the harness default.
func commitPrefix(f runFlags, lookup func(string) (string, bool)) *string {
	if f.commitPrefix.set {
		return &f.commitPrefix.val
	}
	if v, ok := lookup("ZENITH_COMMIT_PREFIX"); ok {
		return &v
	}
	return nil
}

// parsePrices reads ZENITH_PRICES (entries separated by ;) and then the
// --price flags, which win per model. Keys are provider:model specs, ""
// for the default price.
func parsePrices(env string, flags []string) (map[string]llm.Price, error) {
	entries := strings.Split(env, ";")
	entries = append(entries, flags...)
	out := map[string]llm.Price{}
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		key, val := "", e
		if i := strings.LastIndex(e, "="); i >= 0 {
			key, val = strings.TrimSpace(e[:i]), e[i+1:]
			cfg, err := llm.ParseSpec(key)
			if err != nil {
				return nil, fmt.Errorf("price %q: %w", e, err)
			}
			key = cfg.String()
		}
		p, err := llm.ParsePrice(val)
		if err != nil {
			return nil, err
		}
		out[key] = p
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// multiFlag collects a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, "; ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// list returns nil when the flag was not given, so checks are detected.
func (m multiFlag) list() []string {
	if len(m) == 0 {
		return nil
	}
	return []string(m)
}

// fixAttempts maps the flag (0 = none) to the harness (0 = default, <0 = none).
// fixSteps maps the flag (0 = no limit) to the harness (negative = none).
func fixSteps(n int) int {
	if n <= 0 {
		return -1
	}
	return n
}

// withoutOutput drops tool and check output from an event (--events-level summary).
func withoutOutput(e protocol.Event) protocol.Event {
	if e.Tool != nil && e.Tool.Output != "" {
		t := *e.Tool
		t.Output = ""
		e.Tool = &t
	}
	if e.Check != nil && e.Check.Output != "" {
		c := *e.Check
		c.Output = ""
		e.Check = &c
	}
	if e.Result != nil && len(e.Result.Checks) > 0 {
		r := *e.Result
		r.Checks = make([]protocol.Check, len(e.Result.Checks))
		for i, c := range e.Result.Checks {
			c.Output = ""
			r.Checks[i] = c
		}
		e.Result = &r
	}
	return e
}

// fail reports a usage error. With --result, it also writes a minimal
// result (status usage_error), so scripts that always read the result file
// have something to parse (issue #19). A result path inside the workspace
// is never written.
func (f *runFlags) fail(w io.Writer, format string, a ...any) int {
	msg := fmt.Sprintf(format, a...)
	if f.result != "" {
		root := f.workspace
		if abs, err := filepath.Abs(root); err == nil {
			root = abs
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				root = real
			}
		}
		if !insideWorkspace(root, f.result) {
			res := protocol.Result{V: protocol.Version, Status: protocol.StatusUsageError, Error: msg, Task: f.task, FinishedAt: time.Now().UTC()}
			data, _ := json.MarshalIndent(res, "", "  ")
			_ = os.WriteFile(f.result, append(data, '\n'), 0o644)
		}
	}
	return usageErr(w, "%s", msg)
}

func fixAttempts(n int) int {
	if n <= 0 {
		return -1
	}
	return n
}

func readTask(task, file string) (string, error) {
	switch {
	case task != "" && file != "":
		return "", errors.New("use --task or --task-file, not both")
	case file == "-":
		b, err := io.ReadAll(os.Stdin)
		return strings.TrimSpace(string(b)), err
	case file != "":
		b, err := os.ReadFile(file)
		return strings.TrimSpace(string(b)), err
	case strings.TrimSpace(task) == "":
		return "", errors.New("no task: pass --task \"...\" or --task-file")
	}
	return strings.TrimSpace(task), nil
}

func insideWorkspace(root, p string) bool {
	if p == "" || p == "-" {
		return false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(real, filepath.Base(abs))
	}
	rel, err := filepath.Rel(root, abs)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func usageErr(w io.Writer, format string, a ...any) int {
	_, _ = fmt.Fprintf(w, "zenith: "+format+"\n", a...)
	return protocol.ExitUsage
}

func internalErr(w io.Writer, format string, a ...any) int {
	_, _ = fmt.Fprintf(w, "zenith: "+format+"\n", a...)
	return protocol.ExitInternal
}
