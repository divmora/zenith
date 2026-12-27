// Package harness runs one task: the agent loop (model → tool calls →
// results → model ...), its budgets, the optional plan-approval stop, and
// the git branch and commit around it.
//
// A run is one of:
//   - execute: explore, edit, test, finish, commit on a new branch;
//   - plan first: explore read-only, propose a plan, save a checkpoint and
//     stop with awaiting_approval;
//   - resume with approval: continue the checkpoint in the execute phase;
//   - resume with feedback: continue planning and propose a revised plan;
//   - scan: explore read-only and report findings (scan.go);
//   - revise: execute on a branch that exists, with review comments and
//     CI logs as extra input (revise.go).
package harness

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/divmora/zenith/internal/gitx"
	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/internal/scan"
	"github.com/divmora/zenith/internal/secrets"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/internal/verify"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// Config is everything one run needs.
type Config struct {
	Task string // ignored when resuming: the checkpoint has it
	// Persona is the specialist role, if any (ignored when resuming: the
	// checkpoint has it).
	Persona *protocol.Persona
	// PersonaFile is the absolute path Persona was read from, if any, so
	// a summary that mentions it isn't flagged.
	PersonaFile string
	Model       llm.Client
	// ModelSpec is the provider:model spec saved in checkpoints.
	ModelSpec string
	// Tools are for the execute phase; nil = tools.Default(). A task whose
	// plan is approved first offers them, with propose_plan, in both phases;
	// the plan phase refuses all that aren't read-only (tools.ForPlanning).
	Tools     *tools.Set
	ToolEnv   *tools.Env
	MaxSteps  int // model calls in this invocation; 0 = 100
	MaxTokens int // tokens over the whole task; 0 = 5,000,000
	// MaxCost is the most the whole task may cost, in Currency; 0 = no
	// limit. It needs a price for every model.
	MaxCost float64
	// Prices are per-model prices (key provider:model; "" for every
	// model without its own). With them, usage reports a cost.
	Prices map[string]llm.Price
	// Currency of Prices and MaxCost; "" = the checkpoint's, else USD.
	Currency string
	Timeout  time.Duration // this invocation; 0 = 1 hour
	// Branch to create for the work; "" = BranchPrefix + <slug>-<random>,
	// where the slug comes from the agent's plan or finish, else the task.
	// When resuming, "" means the checkpoint's branch.
	Branch string
	// BranchPrefix starts generated branch names (and default worktree
	// names); "" = "zenith/" (or, when resuming, the checkpoint's prefix).
	// When resuming with a prefix different from the one the checkpoint's
	// branch was generated with, the branch keeps its <slug>-<random>
	// suffix under the new prefix.
	BranchPrefix string
	// AllowDirty lets a run start with uncommitted changes, which then end
	// up in zenith's commit.
	AllowDirty bool
	// CommitName and CommitEmail set the author (default Zenith
	// <zenith@noreply.divmora.com>); CommitterName and CommitterEmail set
	// the committer (default: the author). When resuming, empty values are
	// taken from the checkpoint first.
	CommitName, CommitEmail       string
	CommitterName, CommitterEmail string
	// CoAuthors are "Name <email>" values added to the commit message as
	// Co-authored-by trailers. When resuming, nil means the checkpoint's.
	CoAuthors []string
	// CommitPrefix, when set, starts every commit subject (used as given,
	// "" for none). nil = no prefix on the agent's own subject, and
	// "zenith(<persona>): " on the task-derived fallback. When resuming,
	// nil means the checkpoint's.
	CommitPrefix *string

	// Verify lists the check commands zenith runs itself after the agent
	// finishes; nil detects them from the project (see verify.Detect).
	// NoVerify turns verification off.
	Verify   []string
	NoVerify bool
	// MaxFixAttempts is how many times the agent gets the failing output
	// back to fix it; 0 = 3, negative = none.
	MaxFixAttempts int
	// MaxFixSteps is how many model calls one fix round may use before
	// zenith checks again as if the agent had called finish; 0 = 15,
	// negative = no limit.
	MaxFixSteps int
	// Review, when set, has the finished change reviewed in a separate
	// conversation, which can send it back to the agent (review.go).
	Review *ReviewConfig
	// NoRedact turns off secret redaction in events and the result.
	NoRedact bool
	// CheckTimeout bounds each check command; 0 = 10 minutes.
	CheckTimeout time.Duration
	// ContextTokens is the model's context window; the conversation is
	// compacted before it would pass 75% of it. 0 = the smallest window of
	// the models (llm.ContextWindow), counting unknown ones as 128,000.
	ContextTokens int

	// Worktree runs the task in a new git worktree instead of the
	// workspace's own checkout, which is then never touched: its branch,
	// HEAD and uncommitted changes stay as they are. The work starts from
	// the checkout's HEAD commit (or the checkpoint's base commit).
	Worktree bool
	// WorktreeDir is where to create it; "" = DefaultWorktreeDir.
	WorktreeDir string

	// PlanFirst stops after a plan is proposed (new runs only).
	PlanFirst bool
	// CheckpointPath is where a proposed plan's checkpoint is written.
	// Required for PlanFirst and for resuming with Feedback.
	CheckpointPath string
	// Resume continues from a checkpoint, with either Approve or Feedback.
	Resume   *protocol.Checkpoint
	Approve  bool
	Feedback string
	// ApproveNotes are reviewer notes sent with an approval.
	ApproveNotes string

	// Scan, when set, makes this a scan: it only reads and reports
	// findings. Everything about branches, commits, checks, plans and
	// resuming is ignored.
	Scan *ScanConfig

	// Revise, when set, continues the existing branch Branch instead of
	// creating one.
	Revise *ReviseConfig

	// Emit receives every event (in order, from one goroutine). Optional.
	Emit func(protocol.Event)
	// OnDelta receives streaming text while the model replies. When nil,
	// non-streaming calls are used. Optional.
	OnDelta llm.EventHandler
	Logger  *slog.Logger
}

// SetupError means the run could not start (not a repo, dirty tree, wrong
// commit for a checkpoint, ...). No model call was made.
type SetupError struct{ Err error }

func (e *SetupError) Error() string { return e.Err.Error() }
func (e *SetupError) Unwrap() error { return e.Err }

const (
	defaultSteps   = 100
	defaultTokens  = 5_000_000
	defaultTimeout = time.Hour
	maxNudges      = 2

	defaultFixAttempts  = 3
	defaultFixSteps     = 15
	defaultCheckTimeout = 10 * time.Minute
)

type runner struct {
	cfg    Config
	git    gitx.Git
	tools  *tools.Set // offered in this phase, and what the phase lets run
	seq    int
	phase  protocol.Phase
	usage  protocol.Usage // token totals; cost lives in models
	models []protocol.ModelUsage
	// currency of the costs in models.
	currency string
	rounds   int
	branch   string // branch for the execute phase
	// branchPrefix is the prefix branch was generated with; "" when the
	// branch was given explicitly.
	branchPrefix string
	result       protocol.Result
	// startBranch ("" = detached at startSHA) is what the user's checkout
	// goes back to.
	startBranch, startSHA string
	// newLocal: the existing branch was only on the remote, so the local
	// one is zenith's.
	newLocal bool
	// logRedactor hides secrets in CI logs, also when redact is off.
	logRedactor *secrets.Redactor
	// commitSubject is the subject the agent gave finish, if any.
	commitSubject string
	// branchSlug is the name the agent gave finish for the branch.
	branchSlug string

	checks    []string         // verification commands (execute phase)
	baseline  []protocol.Check // the checks before any change
	fixRounds int              // verification failures sent back to the model
	fixBase   int              // fixRounds when a review last sent the work back
	// round names what the agent is working on after the work was sent
	// back, such as "fix round 1"; "" before that.
	round string
	// requiredChecks: the checks came from --verify, so they must pass.
	requiredChecks bool
	roundStart     int  // r.result.Steps when the current fix round began
	finalChecked   bool // final checks ran on the current work

	redact  *secrets.Redactor // nil when redaction is off
	touched map[string]bool   // files the agent wrote with its file tools
	noCache bool              // the provider reports no prompt caching

	contextSource      protocol.ContextSource // where cfg.ContextTokens came from
	modelContext       int                    // the default window for the models
	knownContext       bool                   // every model is in the table
	contextCompactions int                    // model calls that needed a compaction to fit
	budgetCompaction   bool                   // some of them because of MaxTokens, not the window

	lastInput    int // prompt tokens of the last model call
	lastMsgCount int // messages in that call

	repo     gitx.Git       // the workspace's repository (the user's checkout)
	worktree string         // the worktree directory, when Config.Worktree
	guard    *gitx.Snapshot // git config and hooks at the start

	book *scan.Book // the findings, when scanning

	commandLog     []commandRun   // commands the agent ran with their output, for reviews
	reviewUsage    protocol.Usage // tokens of reviews; not in usage
	reviewCost     float64
	reviewUnpriced bool // a model that reviewed has no price
}

// Run executes the task. Failures of the task itself (the model gave up, a
// budget ran out, the model API failed) are reported in the Result; the
// error is only for setup problems (*SetupError) and for failing to commit
// or write the checkpoint at the end.
func Run(ctx context.Context, cfg Config) (*protocol.Result, error) {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = defaultSteps
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = defaultTokens
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Tools == nil {
		cfg.Tools = tools.Default()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.MaxFixAttempts == 0 {
		cfg.MaxFixAttempts = defaultFixAttempts
	}
	if cfg.MaxFixSteps == 0 {
		cfg.MaxFixSteps = defaultFixSteps
	}
	if cfg.MaxFixAttempts < 0 {
		cfg.MaxFixAttempts = 0
	}
	if cfg.CheckTimeout <= 0 {
		cfg.CheckTimeout = defaultCheckTimeout
	}
	if cfg.Scan != nil {
		sc := *cfg.Scan
		if sc.MaxFindings <= 0 {
			sc.MaxFindings = defaultMaxFindings
		}
		cfg.Scan = &sc
		if strings.TrimSpace(cfg.Task) == "" {
			cfg.Task = scanTask(cfg.Persona)
		}
		cfg.Resume, cfg.PlanFirst, cfg.Worktree, cfg.Review, cfg.Revise = nil, false, false, nil, nil
		cfg.MaxFixAttempts, cfg.MaxFixSteps = 0, 0
	}
	if cfg.Revise != nil && strings.TrimSpace(cfg.Task) == "" {
		cfg.Task = reviseTask(cfg.Revise)
	}
	if cfg.Review != nil {
		rc := *cfg.Review
		if rc.MaxTokens <= 0 {
			rc.MaxTokens = defaultReviewTokens
		}
		rc.MaxRounds = max(rc.MaxRounds, 0)
		cfg.Review = &rc
	}
	if cp := cfg.Resume; cp != nil {
		cfg.Task = cp.Task
		cfg.Persona = cp.Persona
		if id := cp.Identity; id != nil {
			cfg.CommitName = firstNonEmpty(cfg.CommitName, id.AuthorName)
			cfg.CommitEmail = firstNonEmpty(cfg.CommitEmail, id.AuthorEmail)
			cfg.CommitterName = firstNonEmpty(cfg.CommitterName, id.CommitterName)
			cfg.CommitterEmail = firstNonEmpty(cfg.CommitterEmail, id.CommitterEmail)
			if cfg.CoAuthors == nil {
				cfg.CoAuthors = id.CoAuthors
			}
		}
		if cfg.CommitPrefix == nil {
			cfg.CommitPrefix = cp.CommitPrefix
		}
	}
	cfg.CommitName = firstNonEmpty(cfg.CommitName, "Zenith")
	cfg.CommitEmail = firstNonEmpty(cfg.CommitEmail, "zenith@noreply.divmora.com")
	cfg.CommitterName = firstNonEmpty(cfg.CommitterName, cfg.CommitName)
	cfg.CommitterEmail = firstNonEmpty(cfg.CommitterEmail, cfg.CommitEmail)

	r := &runner{cfg: cfg, repo: gitx.Git{Dir: cfg.ToolEnv.WS.Root}, touched: map[string]bool{}}
	if !cfg.NoRedact {
		r.redact = secrets.NewRedactor()
	}
	r.logRedactor = r.redact
	if r.logRedactor == nil {
		r.logRedactor = secrets.NewRedactor()
	}
	r.git = r.repo
	r.setupContext()
	r.result = protocol.Result{
		V:         protocol.Version,
		Task:      cfg.Task,
		Persona:   personaName(cfg.Persona),
		Model:     cfg.Model.Name(),
		StartedAt: time.Now().UTC(),
		Limits: protocol.Limits{MaxSteps: cfg.MaxSteps, MaxTokens: cfg.MaxTokens, MaxCost: max(cfg.MaxCost, 0), TimeoutS: int64(cfg.Timeout / time.Second),
			MaxFixAttempts: cfg.MaxFixAttempts, MaxFixSteps: max(cfg.MaxFixSteps, 0), ContextTokens: r.cfg.ContextTokens, ContextSource: r.contextSource},
	}
	if rc := cfg.Review; rc != nil {
		r.result.Limits.MaxReviewTokens, r.result.Limits.MaxReviewRounds = rc.MaxTokens, rc.MaxRounds
	}
	if rc := cfg.Revise; rc != nil {
		r.result.Revision = true
		for _, c := range rc.Comments {
			r.result.Comments = append(r.result.Comments, protocol.HandledComment{
				ID: c.ID, Author: c.Author, Path: c.Path, Line: c.Line, Outcome: protocol.CommentUnanswered})
		}
		if len(rc.Comments) > 0 {
			r.cfg.Tools = cfg.Tools.With(tools.FinishRevisionTool(r.recordComments))
		}
	}
	setup := r.setup
	if cfg.Scan != nil {
		r.result.Limits.MaxFindings = cfg.Scan.MaxFindings
		setup = r.setupScan
	}
	req, warnings, err := setup(ctx)
	if err != nil {
		r.removeWorktree()
		return nil, &SetupError{Err: err}
	}
	r.emit(protocol.Event{Type: protocol.EventTaskStarted, Model: r.result.Model, Task: &protocol.TaskInfo{
		Task: cfg.Task, Workspace: cfg.ToolEnv.WS.Root, Model: r.result.Model, BaseSHA: r.result.BaseSHA, Branch: r.result.Branch,
		Worktree: r.worktree, Persona: r.result.Persona, ContextTokens: r.cfg.ContextTokens, ContextSource: r.contextSource,
	}})
	for _, w := range warnings {
		r.emit(protocol.Event{Type: protocol.EventWarning, Text: w})
	}
	if cp := cfg.Resume; cp != nil {
		how := "approved"
		if cfg.ApproveNotes != "" {
			how = "approved with notes: " + cfg.ApproveNotes
		}
		if !cfg.Approve {
			how = "feedback: " + cfg.Feedback
		}
		r.emit(protocol.Event{Type: protocol.EventResumed, Text: how})
	}

	runCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	set := r.tools
	if r.phase == protocol.PhaseScan {
		set = r.scanTools()
	}
	var out outcome
	if r.phase == protocol.PhaseExecute && !r.runBaseline(runCtx, req) {
		r.stopCtx(ctx)
	} else {
		out = r.loop(runCtx, ctx, req, set)
	}

	// Finish with a fresh context: the run's own may have expired.
	fctx, fcancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer fcancel()
	// Undo anything the model's commands did to git config or hooks
	// before zenith's own git calls, and before the user's git sees them.
	if r.guard != nil {
		restored, err := r.guard.Restore()
		if len(restored) > 0 {
			r.emit(protocol.Event{Type: protocol.EventWarning, Text: "restored git files changed during the run: " + strings.Join(restored, ", ")})
		}
		if err != nil {
			r.cfg.Logger.Warn("restore git files", "error", err)
		}
	}
	var endErr error
	switch {
	case r.phase == protocol.PhasePlan && out.plan != nil:
		endErr = r.saveCheckpoint(req, *out.plan)
	case r.phase == protocol.PhaseExecute:
		if r.result.Status != protocol.StatusDone {
			// The run stopped early: check what it left, so the result
			// and the commit say whether it is broken (issue #11).
			r.checkStopped(ctx)
			if r.result.Summary == "" {
				r.result.Summary = r.stoppedSummary(fctx)
			}
		}
		r.warnReview()
		// Commit even when the run stopped early, so partial work is
		// kept on the branch; the status and commit message say whether
		// it is complete and verified.
		endErr = r.commit(fctx)
		r.settleComments()
		if endErr == nil {
			r.afterCommit(fctx)
		}
	}
	if r.phase == protocol.PhasePlan {
		r.removeWorktree() // planning changed nothing; keep no checkout around
	}
	r.warnCompactions()
	r.redactResult()
	r.result.Usage = r.usageSnapshot(false)
	r.result.FinishedAt = time.Now().UTC()
	if endErr != nil {
		r.result.Status = protocol.StatusFailed
		r.result.Error = strings.TrimSpace(r.result.Error + "\n" + endErr.Error())
	}
	res := r.result
	r.emit(protocol.Event{Type: protocol.EventTaskFinished, Result: &res})
	return &res, endErr
}

// setup checks the repository, picks the phase, creates the branch for the
// execute phase, and builds the first request.
func (r *runner) setup(ctx context.Context) (*llm.Request, []string, error) {
	cfg := r.cfg
	if strings.TrimSpace(cfg.Task) == "" {
		return nil, nil, errors.New("task is empty")
	}
	if err := validIdentity(cfg); err != nil {
		return nil, nil, err
	}
	cp := cfg.Resume
	switch {
	case cp != nil && cfg.Approve == (strings.TrimSpace(cfg.Feedback) != ""):
		return nil, nil, errors.New("resume needs exactly one of approve or feedback")
	case cp != nil && cp.V != protocol.CheckpointVersion:
		return nil, nil, fmt.Errorf("checkpoint version %d is not supported (want %d)", cp.V, protocol.CheckpointVersion)
	case cfg.ApproveNotes != "" && (cp == nil || !cfg.Approve):
		return nil, nil, errors.New("approval notes need a resume with approve")
	case cp != nil && len(cp.Messages) == 0:
		return nil, nil, errors.New("checkpoint has no conversation")
	}
	if err := r.setupCost(cp); err != nil {
		return nil, nil, err
	}
	planning := (cp == nil && cfg.PlanFirst) || (cp != nil && !cfg.Approve)
	if planning && cfg.CheckpointPath == "" {
		return nil, nil, errors.New("a checkpoint path is required to stop for plan approval")
	}

	if !r.repo.IsRepo(ctx) {
		return nil, nil, fmt.Errorf("%s is not a git repository", cfg.ToolEnv.WS.Root)
	}
	head, err := r.repo.Head(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("the repository has no commits yet: %w", err)
	}
	base := head
	switch {
	case cfg.Revise != nil:
		if base, err = r.setupRevise(ctx); err != nil {
			return nil, nil, err
		}
	case cp != nil:
		base = cp.BaseSHA
	}
	var warnings []string
	dirty, err := r.repo.Dirty(ctx)
	if err != nil {
		return nil, nil, err
	}
	switch {
	case cfg.Worktree:
		// The checkout is left alone, so it may be anywhere and dirty;
		// only the base commit has to exist.
		if _, err := r.repo.Run(ctx, "cat-file", "-e", base+"^{commit}"); err != nil {
			return nil, nil, fmt.Errorf("commit %s is not in this repository; fetch it first", short(base))
		}
		if dirty && cp == nil {
			warnings = append(warnings, "your checkout has uncommitted changes; the worktree starts from "+short(base)+" and does not include them")
		}
	case cp != nil && head != base:
		return nil, nil, fmt.Errorf("the workspace is at %s but the checkpoint was planned at %s; check out that commit first, or use a worktree", short(head), short(base))
	case dirty && !cfg.AllowDirty:
		return nil, nil, errors.New("the work tree has uncommitted changes; commit or stash them, pass --allow-dirty, or use a worktree")
	}
	r.result.BaseSHA = base
	r.result.Workspace = r.repo.Dir
	r.result.BaseBranch = r.repo.CurrentBranch(ctx)
	if cp != nil {
		r.result.BaseBranch = cp.BaseBranch
	}
	r.startBranch, r.startSHA = r.result.BaseBranch, base
	if cfg.Revise != nil {
		r.startSHA = head
		r.result.BaseBranch = strings.TrimSpace(cfg.Revise.Base)
	}

	r.branch, r.branchPrefix = pickBranch(cfg, cp)
	if _, err := r.repo.Run(ctx, "check-ref-format", "--branch", r.branch); err != nil {
		return nil, nil, fmt.Errorf("invalid branch name %q", r.branch)
	}
	if !planning && cfg.Revise == nil {
		if _, err := r.repo.Run(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+r.branch); err == nil {
			return nil, nil, fmt.Errorf("branch %s already exists", r.branch)
		}
	}

	if r.guard, err = r.repo.Snapshot(ctx); err != nil {
		return nil, nil, fmt.Errorf("snapshot git config: %w", err)
	}
	switch {
	case cfg.Worktree:
		if err := r.addWorktree(ctx, base, planning); err != nil {
			return nil, nil, err
		}
	case cfg.Revise != nil:
		// Now, so that the guidance files and checks below are the branch's.
		if err := r.checkoutRevised(ctx); err != nil {
			return nil, nil, err
		}
	}

	r.phase, r.tools = protocol.PhaseExecute, cfg.Tools
	if planning || cp != nil {
		plan, execute := cfg.Tools.ForPlanning()
		r.tools = execute
		if planning {
			r.phase, r.tools = protocol.PhasePlan, plan
		}
	}
	req := &llm.Request{System: prompt.System(r.cfg.ToolEnv.WS.Root, cfg.Persona), Tools: r.tools.Defs(), Cache: true}
	if cp != nil {
		r.usage = cp.Usage
		r.usage.Cost, r.usage.Currency, r.usage.Models = nil, "", nil
		r.usage.Compactions = maps.Clone(cp.Usage.Compactions)
		r.rounds = cp.Rounds
		r.result.Plan = cp.Plan
		req.Messages = append([]llm.Message(nil), cp.Messages...)
		// Keep the conversation exactly as it was when what comes before it
		// is the same too, so the provider still has it cached (issue #69).
		// Otherwise, for example when a new sandbox changed the system
		// prompt, signed reasoning would be rejected (issue #56).
		if cp.PrefixHash == "" || cp.PrefixHash != r.prefixHash(req) {
			llm.DropBoundReasoning(req.Messages)
		}
	}
	switch {
	case cfg.Revise != nil:
		req.Messages = []llm.Message{{Role: llm.User, Text: r.revisePrompt(ctx)}}
	case cp == nil && !planning:
		req.Messages = []llm.Message{{Role: llm.User, Text: prompt.Task(cfg.Task)}}
	case cp == nil:
		req.Messages = []llm.Message{{Role: llm.User, Text: prompt.TaskPlanFirst(cfg.Task)}}
	case cfg.Approve:
		req.Messages = append(req.Messages, llm.Message{Role: llm.User, Text: prompt.Approved(cfg.ApproveNotes)})
	default:
		req.Messages = append(req.Messages, llm.Message{Role: llm.User, Text: prompt.Feedback(cfg.Feedback)})
	}

	if planning {
		return req, warnings, nil
	}
	switch {
	case cfg.NoVerify:
	case cfg.Verify != nil:
		r.checks = cfg.Verify
		r.requiredChecks = true
	default:
		r.checks = verify.Detect(r.cfg.ToolEnv.WS.Root)
	}
	if !cfg.Worktree && cfg.Revise == nil {
		if _, err := r.git.Run(ctx, "switch", "--quiet", "--create", r.branch); err != nil {
			return nil, nil, fmt.Errorf("create branch %s: %w", r.branch, err)
		}
	}
	r.result.Branch = r.branch
	r.result.Worktree = r.worktree
	return req, warnings, nil
}

// addWorktree creates the worktree at base, on the new branch for the
// execute phase or detached for planning, and points the tools at it.
func (r *runner) addWorktree(ctx context.Context, base string, planning bool) error {
	dir := r.cfg.WorktreeDir
	if dir == "" {
		d, err := DefaultWorktreeDir(r.cfg.ToolEnv.WS.Root, r.branch, r.branchPrefix, planning)
		if err != nil {
			return err
		}
		dir = d
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if rel, err := filepath.Rel(r.cfg.ToolEnv.WS.Root, dir); err == nil && !strings.HasPrefix(rel, "..") {
		return fmt.Errorf("worktree directory %s is inside the repository; choose one outside it", dir)
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("worktree directory %s already exists", dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	args := []string{"worktree", "add", "--quiet"}
	switch {
	case planning:
		args = append(args, "--detach", dir, base)
	case r.cfg.Revise != nil && !r.newLocal:
		args = append(args, dir, r.branch)
	default:
		args = append(args, "--no-track", "-b", r.branch, dir, base)
	}
	if _, err := r.repo.Run(ctx, args...); err != nil {
		return fmt.Errorf("create worktree: %w", err)
	}
	r.worktree = dir
	ws, err := policy.NewWorkspace(dir)
	if err != nil {
		return err
	}
	env := *r.cfg.ToolEnv
	env.WS = ws
	r.cfg.ToolEnv = &env
	r.git = gitx.Git{Dir: ws.Root}
	return nil
}

// removeWorktree deletes the worktree (after planning, or a failed setup).
func (r *runner) removeWorktree() {
	if r.worktree == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := r.repo.Run(ctx, "worktree", "remove", "--force", r.worktree); err != nil {
		r.cfg.Logger.Warn("remove worktree", "dir", r.worktree, "error", err)
	}
	r.worktree = ""
}

// DefaultWorktreeDir is where worktrees go when no directory is given:
// the user cache directory, never inside the repository. The branch's
// prefix (DefaultBranchPrefix when "") is left out of the name.
func DefaultWorktreeDir(repoRoot, branch, prefix string, planning bool) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("no cache directory for worktrees (pass a directory): %w", err)
	}
	if prefix == "" {
		prefix = DefaultBranchPrefix
	}
	trimmed := strings.Trim(strings.TrimPrefix(branch, prefix), "/")
	if trimmed == "" {
		trimmed = branch
	}
	name := filepath.Base(repoRoot) + "-" + strings.ReplaceAll(trimmed, "/", "-")
	if planning {
		name += "-plan-" + randHex(3)
	}
	return filepath.Join(cache, "zenith", "worktrees", name), nil
}

// outcome is how a loop ended: with finish, with a plan, or stopped (the
// status is then already set).
type outcome struct {
	finish *tools.FinishInput
	plan   *string
}

// loop runs the agent until its phase ends (finish or propose_plan), a
// budget, or a failure, and fills in the status. parent is the caller's
// context, to tell a timeout from a cancellation.
func (r *runner) loop(ctx, parent context.Context, req *llm.Request, set *tools.Set) outcome {
	nudge, terminal := prompt.Nudge, tools.Finish
	switch r.phase {
	case protocol.PhasePlan:
		nudge, terminal = prompt.NudgePlan, tools.ProposePlan
	case protocol.PhaseScan:
		nudge, terminal = prompt.NudgeScan, tools.FinishScan
	}
	nudges := 0
	for {
		if r.phase == protocol.PhaseExecute && r.fixRoundOver() {
			// The agent has used this fix round's model calls without
			// calling finish: check again, and count it as an attempt
			// (issue #10).
			r.warn(fmt.Sprintf("%s used its %d model calls without finishing; checking the work as it is", r.round, r.cfg.MaxFixSteps))
			report, again := r.checkFinished(ctx, parent)
			if !again {
				return outcome{}
			}
			last := &req.Messages[len(req.Messages)-1]
			last.Text = strings.TrimSpace(last.Text + "\n\n" + report)
			nudges = 0
		}
		switch {
		case r.result.Steps >= r.cfg.MaxSteps:
			r.stop(protocol.StatusBudgetExceeded, fmt.Sprintf("step limit reached (%d model calls)", r.cfg.MaxSteps))
			return outcome{}
		case r.usage.Total() >= r.cfg.MaxTokens:
			r.stop(protocol.StatusBudgetExceeded, fmt.Sprintf("token limit reached (%d of %d)", r.usage.Total(), r.cfg.MaxTokens))
			return outcome{}
		case r.overCost():
			return outcome{}
		case ctx.Err() != nil:
			r.stopCtx(parent)
			return outcome{}
		}

		r.maybeCompact(ctx, req)
		r.result.Steps++
		r.emit(protocol.Event{Type: protocol.EventModelCallStart, Step: r.result.Steps})
		r.lastMsgCount = len(req.Messages)
		resp, err := r.cfg.Model.Chat(ctx, req, r.cfg.OnDelta)
		if err != nil {
			if ctx.Err() != nil {
				r.stopCtx(parent)
			} else {
				r.stop(protocol.StatusFailed, "model call failed: "+err.Error())
			}
			return outcome{}
		}
		r.addUsage(resp)
		r.lastInput = resp.Usage.InputTokens
		req.Messages = append(req.Messages, resp.Message)
		text := cleanText(resp.Message.Text)
		if text != "" {
			r.emit(protocol.Event{Type: protocol.EventAssistantText, Step: r.result.Steps, Text: text})
		}

		if len(resp.Message.ToolCalls) == 0 {
			if resp.StopReason == llm.StopMaxTokens {
				req.Messages = append(req.Messages, llm.Message{Role: llm.User, Text: prompt.Continue})
				continue
			}
			if nudges >= maxNudges && text != "" {
				// The model keeps answering in prose: take its last
				// answer as the summary (or plan) rather than loop forever.
				if r.phase == protocol.PhasePlan {
					return r.planned(text, "")
				}
				r.result.Summary = text
				if r.phase == protocol.PhaseScan {
					r.result.Status = protocol.StatusDone
					return outcome{}
				}
				if report, again := r.checkFinished(ctx, parent); again {
					nudges = 0
					req.Messages = append(req.Messages, llm.Message{Role: llm.User, Text: report})
					continue
				}
				return outcome{}
			}
			nudges++
			req.Messages = append(req.Messages, llm.Message{Role: llm.User, Text: nudge})
			continue
		}

		results, end := r.runTools(ctx, set, terminal, resp.Message.ToolCalls)
		req.Messages = append(req.Messages, llm.Message{Role: llm.User, ToolResults: results})
		if r.phase == protocol.PhaseScan && end != nil {
			var in tools.FinishScanInput
			_ = json.Unmarshal(end, &in)
			r.result.Summary = cleanText(in.Summary)
			r.result.Status = protocol.StatusDone
			return outcome{}
		}
		if r.scanFull() {
			return outcome{}
		}
		if end == nil {
			continue
		}
		if r.phase == protocol.PhasePlan {
			var in tools.PlanInput
			_ = json.Unmarshal(end, &in)
			return r.planned(in.Plan, in.BranchSlug)
		}
		var in tools.FinishInput
		_ = json.Unmarshal(end, &in)
		r.result.Summary = cleanText(in.Summary)
		if subj := strings.TrimSpace(in.CommitSubject); subj != "" {
			r.commitSubject = subj // a later finish without one keeps it
		}
		if in.BranchSlug != "" {
			r.branchSlug = in.BranchSlug
		}
		if !in.Success {
			r.result.Status = protocol.StatusFailed
			r.result.Error = "the agent reported that it could not complete the task"
			return outcome{finish: &in}
		}
		if report, again := r.checkFinished(ctx, parent); again {
			// Not done yet: replace finish's result and add what is wrong,
			// in the same user turn so roles keep alternating.
			last := &req.Messages[len(req.Messages)-1]
			why := "Not finished: zenith's verification failed; see below."
			if r.result.Review != nil && r.fixRounds == r.fixBase {
				why = "Not finished: zenith's review of the change has remarks; see below."
			}
			for i := range last.ToolResults {
				if last.ToolResults[i].Name == tools.Finish {
					last.ToolResults[i].Content = why
					last.ToolResults[i].IsError = true
				}
			}
			last.Text = report
			continue
		}
		return outcome{finish: &in}
	}
}

// planned ends the plan phase. The branch the checkpoint records is named
// after the plan rather than the task when the agent gave it a name.
func (r *runner) planned(plan, branchSlug string) outcome {
	plan = cleanText(plan)
	if s := r.firstSlug(branchSlug, planTitle(plan)); s != "" {
		r.branch = r.renamedBranch(s)
	}
	r.rounds++
	r.result.Status = protocol.StatusAwaitingApproval
	r.result.Plan = plan
	r.result.Checkpoint = r.cfg.CheckpointPath
	r.emit(protocol.Event{Type: protocol.EventPlanProposed, Step: r.result.Steps, Text: plan})
	return outcome{plan: &plan}
}

// runTools runs the calls in order. A valid terminal call (finish or
// propose_plan) ends the phase after the other calls in the same reply have
// run; its input is returned.
func (r *runner) runTools(ctx context.Context, set *tools.Set, terminal string, calls []llm.ToolCall) ([]llm.ToolResult, json.RawMessage) {
	var end json.RawMessage
	results := make([]llm.ToolResult, 0, len(calls))
	for _, c := range calls {
		r.emit(protocol.Event{Type: protocol.EventToolCall, Step: r.result.Steps, Tool: &protocol.ToolEvent{ID: c.ID, Name: c.Name, Input: c.Input}})
		start := time.Now()
		var out string
		var isErr bool
		if ctx.Err() != nil {
			out, isErr = "skipped: the run was stopped", true
		} else {
			out, isErr = set.Call(ctx, r.cfg.ToolEnv, c)
		}
		r.emit(protocol.Event{Type: protocol.EventToolResult, Step: r.result.Steps, Tool: &protocol.ToolEvent{
			ID: c.ID, Name: c.Name, Output: out, IsError: isErr, DurationMS: time.Since(start).Milliseconds(),
		}})
		results = append(results, llm.ToolResult{CallID: c.ID, Name: c.Name, Content: out, IsError: isErr})
		r.recordCommand(c, out)
		if !isErr && (c.Name == "write_file" || c.Name == "edit_file") {
			var in struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(c.Input, &in) == nil && in.Path != "" {
				p := in.Path
				if filepath.IsAbs(p) {
					if rel, err := filepath.Rel(r.cfg.ToolEnv.WS.Root, p); err == nil {
						p = rel
					}
				}
				r.touched[filepath.ToSlash(filepath.Clean(p))] = true
			}
		}
		if c.Name == terminal && !isErr && end == nil {
			end = c.Input
		}
	}
	return results, end
}

// maxCommands caps the commands listed in the result (and so in a PR body).
const maxCommands = 100

// recordCommand keeps the shell commands the agent ran, for the result and
// (with their output) for reviews.
func (r *runner) recordCommand(c llm.ToolCall, output string) {
	if c.Name != "run_command" || r.phase == protocol.PhasePlan { // refused while planning
		return
	}
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(c.Input, &in) != nil || strings.TrimSpace(in.Command) == "" {
		return
	}
	cmd := strings.TrimSpace(in.Command)
	if len(r.result.Commands) < maxCommands {
		r.result.Commands = append(r.result.Commands, cmd)
	}
	if r.cfg.Review != nil {
		r.commandLog = append(r.commandLog, commandRun{command: cmd, output: policy.Truncate(output, maxLoggedOutput)})
	}
}

// saveCheckpoint writes the conversation so far, so `resume` can continue
// it later, possibly in a fresh sandbox.
func (r *runner) saveCheckpoint(req *llm.Request, plan string) error {
	cp := protocol.Checkpoint{
		V:            protocol.CheckpointVersion,
		Task:         r.cfg.Task,
		Model:        firstNonEmpty(r.cfg.ModelSpec, r.cfg.Model.Name()),
		BaseSHA:      r.result.BaseSHA,
		Branch:       r.branch,
		BranchPrefix: r.branchPrefix,
		BaseBranch:   r.result.BaseBranch,
		Plan:         plan,
		Persona:      r.cfg.Persona,
		Messages:     req.Messages,
		Usage:        r.usageSnapshot(true),
		Rounds:       r.rounds,
		CreatedAt:    time.Now().UTC(),
		Identity: &protocol.CommitIdentity{
			AuthorName: r.cfg.CommitName, AuthorEmail: r.cfg.CommitEmail,
			CommitterName: r.cfg.CommitterName, CommitterEmail: r.cfg.CommitterEmail,
			CoAuthors: r.cfg.CoAuthors,
		},
		CommitPrefix: r.cfg.CommitPrefix,
		PrefixHash:   r.prefixHash(req),
	}
	var data bytes.Buffer
	enc := json.NewEncoder(&data)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false) // would rewrite the tool inputs; see LoadCheckpoint
	if err := enc.Encode(cp); err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	// Write atomically: a resume must never see half a file. The
	// conversation includes repository content, so keep it private.
	tmp, err := os.CreateTemp(filepath.Dir(r.cfg.CheckpointPath), ".checkpoint-*")
	if err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data.Bytes()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write checkpoint: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	if err := os.Rename(tmp.Name(), r.cfg.CheckpointPath); err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	return nil
}

// prefixHash identifies what the provider sees before the conversation, and
// the model it is for. While it stays the same, so does the prompt cache, and
// Claude's signed reasoning is valid.
func (r *runner) prefixHash(req *llm.Request) string {
	b, err := json.Marshal([]any{r.cfg.Model.Name(), req.System, req.Tools})
	if err != nil {
		return "" // matches nothing
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// LoadCheckpoint reads a checkpoint file. It undoes the indentation of the
// tool inputs: some providers get them as text, where different whitespace is
// a different prompt and misses the cache.
func LoadCheckpoint(path string) (*protocol.Checkpoint, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cp protocol.Checkpoint
	if err := json.Unmarshal(data, &cp); err != nil {
		return nil, fmt.Errorf("checkpoint %s: %w", path, err)
	}
	for _, m := range cp.Messages {
		for i, c := range m.ToolCalls {
			var b bytes.Buffer
			if json.Compact(&b, c.Input) == nil {
				m.ToolCalls[i].Input = b.Bytes()
			}
		}
	}
	return &cp, nil
}

func (r *runner) stop(status protocol.Status, msg string) {
	r.result.Status = status
	r.result.Error = msg
	r.cfg.Logger.Warn("run stopped", "status", status, "reason", msg)
}

func (r *runner) stopCtx(parent context.Context) {
	if parent.Err() != nil {
		r.stop(protocol.StatusFailed, "the run was cancelled")
		return
	}
	r.stop(protocol.StatusBudgetExceeded, fmt.Sprintf("time limit reached (%s)", r.cfg.Timeout))
}

// commit stages everything and commits it on the run's branch. The model
// may also have committed on its own; files are reported against the base.
func (r *runner) commit(ctx context.Context) error {
	if r.cfg.Revise != nil {
		if err := r.keepHistory(ctx); err != nil {
			return fmt.Errorf("commit failed: %w", err)
		}
	}
	r.renameBranch(ctx)
	if _, err := r.git.Run(ctx, append([]string{"add", "--all", "--", "."}, artefactExcludes...)...); err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}
	subject := commitSubject(r.cfg.Task, r.result.Persona, r.commitSubject, r.result.Summary, r.result.Status, r.cfg.CommitPrefix)
	staged, err := r.git.Run(ctx, "diff", "--cached", "--name-only")
	if err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}
	if staged != "" {
		r.scanStaged(ctx)
		msg := subject + commitBody(r.result.Summary, r.commitNotes()) + commitTrailers(r.result.Persona, r.cfg.CoAuthors)
		// user.* is the committer; --author overrides the author. Git runs
		// with a scrubbed environment, so GIT_AUTHOR_* etc. never apply here.
		_, err := r.git.Run(ctx,
			"-c", "user.name="+r.cfg.CommitterName, "-c", "user.email="+r.cfg.CommitterEmail,
			"commit", "--quiet", "--no-verify",
			"--author="+r.cfg.CommitName+" <"+r.cfg.CommitEmail+">", "-m", msg)
		if err != nil {
			return fmt.Errorf("commit failed: %w", err)
		}
	}
	head, err := r.git.Head(ctx)
	if err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}
	if head == r.result.BaseSHA {
		return nil // nothing changed
	}
	files, err := r.git.Run(ctx, "diff", "--name-only", r.result.BaseSHA, head)
	if err != nil {
		return fmt.Errorf("commit failed: %w", err)
	}
	r.result.CommitSHA = head
	if files != "" {
		r.result.Files = strings.Split(files, "\n")
	}
	r.emit(protocol.Event{Type: protocol.EventCommitted, Commit: &protocol.Commit{
		SHA: head, Branch: r.result.Branch, Message: subject, Files: r.result.Files,
	}})
	return nil
}

// commitSubject picks the commit's subject (issue #31): the agent's own,
// else a Conventional Commits line opening its summary, else the task's
// first line. prefix, when set, starts it; by default only the task-derived
// subject gets "zenith(<persona>): ". Unfinished runs are marked incomplete.
func commitSubject(task, persona, agent, summary string, status protocol.Status, prefix *string) string {
	subject := oneLineSubject(agent)
	if subject == "" {
		subject = conventionalLine(summary)
	}
	fromTask := subject == ""
	if fromTask {
		subject = truncateSubject(strings.TrimSpace(strings.SplitN(strings.TrimSpace(task), "\n", 2)[0]), 64)
	}
	incomplete := status != protocol.StatusDone
	if prefix == nil && fromTask {
		p := "zenith"
		if persona != "" {
			p += "(" + persona + ")"
		}
		if incomplete {
			p += " (incomplete)"
		}
		return p + ": " + subject
	}
	p := ""
	if prefix != nil && !strings.ContainsAny(*prefix, "\r\n") {
		if p = strings.TrimSpace(*prefix); p != "" {
			p += " "
		}
	}
	if incomplete {
		subject = "(incomplete) " + subject
	}
	return p + subject
}

// oneLineSubject is s as a single trimmed line, or "" when s isn't a valid
// agent-supplied subject.
func oneLineSubject(s string) string {
	if tools.ValidCommitSubject(s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

// conventionalRE matches a Conventional Commits header such as
// "perf(api)!: batch lookups".
var conventionalRE = regexp.MustCompile(`^[a-z][a-z0-9-]*(\([^()\r\n]+\))?!?: \S`)

// conventionalLine returns the summary's first line when it is a
// Conventional Commits header short enough to be a subject.
func conventionalLine(summary string) string {
	first := strings.TrimSpace(strings.SplitN(strings.TrimSpace(summary), "\n", 2)[0])
	if !conventionalRE.MatchString(first) {
		return ""
	}
	return oneLineSubject(first)
}

// truncateSubject cuts s to at most max characters, at a word boundary
// where there is one, marking the cut with "...".
func truncateSubject(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	cut := string(r[:max-3])
	if i := strings.LastIndexByte(cut, ' '); i > len(cut)/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(cut, " ,;:.-") + "..."
}

// commitBody is the summary and notes, each after a blank line.
func commitBody(summary string, notes []string) string {
	var msg string
	if summary != "" {
		msg += "\n\n" + summary
	}
	if len(notes) > 0 {
		msg += "\n\n" + strings.Join(notes, "\n")
	}
	return msg
}

// commitTrailers records that zenith (and which persona) wrote the change,
// plus Co-authored-by trailers, after a blank line.
func commitTrailers(persona string, coAuthors []string) string {
	var b strings.Builder
	b.WriteString("\n\nGenerated-by: zenith")
	if persona != "" {
		b.WriteString("\nZenith-Persona: " + persona)
	}
	for _, c := range coAuthors {
		b.WriteString("\nCo-authored-by: " + c)
	}
	return b.String()
}

// identityRE matches "Name <email>".
var identityRE = regexp.MustCompile(`^[^<>\r\n]*[^<>\s][^<>\r\n]* <[^<>\s]+>$`)

// validIdentity rejects names and emails git would mangle or that could
// inject extra lines into the commit message.
func validIdentity(cfg Config) error {
	for _, f := range []struct{ what, name, email string }{
		{"author", cfg.CommitName, cfg.CommitEmail},
		{"committer", cfg.CommitterName, cfg.CommitterEmail},
	} {
		if !identityRE.MatchString(strings.TrimSpace(f.name) + " <" + f.email + ">") {
			return fmt.Errorf("invalid commit %s %q <%s>: want a name and an email without <, > or line breaks", f.what, f.name, f.email)
		}
	}
	for _, c := range cfg.CoAuthors {
		if !identityRE.MatchString(c) {
			return fmt.Errorf("invalid co-author %q: want \"Name <email>\"", c)
		}
	}
	if p := cfg.CommitPrefix; p != nil && strings.ContainsAny(*p, "\r\n") {
		return fmt.Errorf("invalid commit prefix %q: it must be on one line", *p)
	}
	return nil
}

var thinkRE = regexp.MustCompile(`(?s)<think>.*?</think>`)

// cleanText removes reasoning tags some models leak into their answer text.
func cleanText(s string) string {
	s = thinkRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "<think>", "")
	s = strings.ReplaceAll(s, "</think>", "")
	return strings.TrimSpace(s)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

func (r *runner) emit(e protocol.Event) {
	if r.cfg.Emit == nil {
		if e.Type == protocol.EventWarning {
			r.result.Warnings = append(r.result.Warnings, r.redact.Redact(e.Text))
		}
		return
	}
	if e.Type == protocol.EventWarning {
		r.result.Warnings = append(r.result.Warnings, r.redact.Redact(e.Text))
	}
	e = r.redactEvent(e)
	r.seq++
	e.V = protocol.Version
	e.Seq = r.seq
	e.Time = time.Now().UTC()
	e.Phase = r.phase
	r.cfg.Emit(e)
}

func personaName(p *protocol.Persona) string {
	if p == nil {
		return ""
	}
	return p.Name
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
