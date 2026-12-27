package harness

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/internal/toolchain"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// ReviewConfig has the finished change reviewed (issue #64): a separate
// conversation sees the task, the diff, the checks, the commands the agent
// ran and its summary, reads what it needs, and makes remarks. A review can
// send the work back but never fails the run.
type ReviewConfig struct {
	// Model reviews the change; nil = the run's own model.
	Model llm.Client
	// ModelSpec is Model's provider:model spec, comma-separated for
	// fallbacks.
	ModelSpec string
	// MaxTokens is what all reviews of the run may use together, apart
	// from Config.MaxTokens; 0 = 500,000.
	MaxTokens int
	// MaxRounds is how many times remarks go back to the agent; 0 = none,
	// they are only reported.
	MaxRounds int
}

const (
	defaultReviewTokens = 500_000

	// maxReviewCalls is when one review is told to conclude, and
	// reviewGrace how many calls it then still gets.
	maxReviewCalls = 20
	reviewGrace    = 3

	// minReviewSteps is how many model calls the agent must have left for
	// the work to be sent back: too few would turn a finished run into one
	// that ran out of budget.
	minReviewSteps = 5

	// Sizes, in bytes, of what the reviewer is shown.
	maxReviewDiff     = 100_000
	maxReviewFileDiff = 25_000
	maxReviewCheck    = 10_000
	maxReviewCommands = 30_000
	maxLoggedOutput   = 2_000
	maxReviewLogs     = 15_000
)

// commandRun is a command the agent ran and (the start and end of) what
// came back.
type commandRun struct{ command, output string }

// reviewFinished reviews work that passed the checks. When there are
// remarks to act on and rounds left, it returns the message for the agent
// and again=true. Anything that goes wrong in the review is recorded in
// the result and leaves the run done.
func (r *runner) reviewFinished(ctx, parent context.Context) (report string, again bool) {
	in, err := r.reviewInput(ctx)
	if err == nil && len(in.Files) == 0 {
		// Nothing to review. Remarks on a change since undone are moot.
		if rev := r.result.Review; rev != nil {
			for i := range rev.Remarks {
				rev.Remarks[i].Resolved = true
			}
		}
		return "", false
	}
	if r.result.Review == nil {
		r.result.Review = &protocol.Review{}
	}
	rev := r.result.Review
	rev.Rounds++
	rev.Status, rev.Error = protocol.ReviewCompleted, ""
	rev.Model = r.reviewer().Name()
	if err == nil {
		rev.DiffTruncated = in.Truncated
		err = r.review(ctx, in)
	}
	if err != nil {
		if parent.Err() != nil {
			err = errors.New("the run was cancelled")
		} else if ctx.Err() != nil {
			err = fmt.Errorf("time limit reached (%s)", r.cfg.Timeout)
		}
		rev.Status, rev.Error = protocol.ReviewIncomplete, err.Error()
	}
	snapshot := *rev
	snapshot.Remarks = slices.Clone(rev.Remarks)
	r.emit(protocol.Event{Type: protocol.EventReview, Step: r.result.Steps, Review: &snapshot})
	if parent.Err() != nil {
		r.stopCtx(parent)
		return "", false
	}
	if err != nil || !r.canSendBack(ctx) {
		return "", false
	}

	rev.SentBack++
	r.fixBase = r.fixRounds
	r.round = fmt.Sprintf("review round %d", rev.SentBack)
	r.roundStart = r.result.Steps
	// The work is about to change, so what the checks said no longer holds.
	r.result.Status = ""
	r.result.Verified = nil
	r.result.Checks = slices.Clone(r.baseline)
	r.finalChecked = false
	return prompt.ReviewFailed(remarkList(rev.Unresolved()), rev.SentBack, r.cfg.Review.MaxRounds), true
}

// canSendBack reports whether a remark is worth another round, and the
// agent has the budget for one.
func (r *runner) canSendBack(ctx context.Context) bool {
	rev := r.result.Review
	serious := slices.ContainsFunc(rev.Unresolved(), func(m protocol.ReviewRemark) bool { return m.Severity != protocol.SeverityLow })
	return serious && rev.SentBack < r.cfg.Review.MaxRounds && ctx.Err() == nil && !r.costReached() &&
		r.cfg.MaxSteps-r.result.Steps >= minReviewSteps && r.usage.Total() < r.cfg.MaxTokens
}

func (r *runner) reviewer() llm.Client {
	if m := r.cfg.Review.Model; m != nil {
		return m
	}
	return r.cfg.Model
}

// reviewWindow is the smallest context window of the reviewing models.
func (r *runner) reviewWindow() int {
	if r.cfg.Review.Model == nil {
		return r.cfg.ContextTokens
	}
	window := 0
	for _, spec := range r.reviewSpecs() {
		n := fallbackContextTokens
		if cfg, err := llm.ParseSpec(spec); err == nil {
			if w, ok := llm.ContextWindow(cfg); ok {
				n = w
			}
		}
		if window == 0 || n < window {
			window = n
		}
	}
	return window
}

// review runs one review and adds its remarks to the result. The error
// says why it could not be completed.
func (r *runner) review(ctx context.Context, in prompt.ReviewInput) error {
	phase := r.phase
	r.phase = protocol.PhaseReview
	defer func() { r.phase = phase }()

	set := tools.Reviewing(r.recordReview)
	req := &llm.Request{
		System:   prompt.ReviewSystem(),
		Messages: []llm.Message{{Role: llm.User, Text: prompt.ReviewTask(in)}},
		Tools:    set.Defs(),
		Cache:    true,
	}
	client, window := r.reviewer(), r.reviewWindow()
	lastInput, lastCount := 0, 0 // the previous call's prompt tokens and messages
	concluding := 0
	for call := 1; ; call++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		next := lastInput + chars(req.Messages[lastCount:])/charsPerToken
		left := r.cfg.Review.MaxTokens - r.reviewUsage.Total()
		switch {
		case next >= left:
			return fmt.Errorf("token limit of the review reached (%d of %d used)", r.reviewUsage.Total(), r.cfg.Review.MaxTokens)
		case r.costReached():
			return errors.New("the run's cost limit was reached")
		case concluding >= reviewGrace:
			return errors.New("the reviewer did not submit its review")
		}
		// Conclude while there is still room for it.
		if concluding > 0 || call >= maxReviewCalls || left < 3*next || next > window*3/5 {
			if concluding == 0 {
				last := &req.Messages[len(req.Messages)-1]
				last.Text = strings.TrimSpace(last.Text + "\n\n" + prompt.ReviewConclude)
			}
			concluding++
		}
		r.emit(protocol.Event{Type: protocol.EventModelCallStart, Step: r.result.Steps})
		lastCount = len(req.Messages)
		resp, err := client.Chat(ctx, req, r.cfg.OnDelta)
		if err != nil {
			return fmt.Errorf("model call failed: %w", err)
		}
		r.addReviewUsage(resp, client)
		lastInput = resp.Usage.InputTokens
		req.Messages = append(req.Messages, resp.Message)
		if text := cleanText(resp.Message.Text); text != "" {
			r.emit(protocol.Event{Type: protocol.EventAssistantText, Step: r.result.Steps, Text: text})
		}
		if len(resp.Message.ToolCalls) == 0 {
			next := prompt.NudgeReview
			if resp.StopReason == llm.StopMaxTokens {
				next = prompt.Continue
			}
			req.Messages = append(req.Messages, llm.Message{Role: llm.User, Text: next})
			continue
		}
		results, end := r.runTools(ctx, set, tools.SubmitReview, resp.Message.ToolCalls)
		if end != nil {
			return nil
		}
		req.Messages = append(req.Messages, llm.Message{Role: llm.User, ToolResults: results})
	}
}

// recordReview handles submit_review: it checks the whole review, then
// records it.
func (r *runner) recordReview(in tools.ReviewInput) error {
	rev := r.result.Review
	resolved := map[int]bool{}
	for _, id := range in.Resolved {
		i := slices.IndexFunc(rev.Remarks, func(m protocol.ReviewRemark) bool { return strings.EqualFold(m.ID, strings.TrimSpace(id)) })
		if i < 0 {
			return fmt.Errorf("resolved: there is no earlier remark %q", id)
		}
		resolved[i] = true
	}
	// open reports whether a remark of this kind is open after this review.
	open := func(kind protocol.RemarkKind) bool {
		for i, m := range rev.Remarks {
			if m.Kind == kind && !m.Resolved && !resolved[i] {
				return true
			}
		}
		return slices.ContainsFunc(in.Remarks, func(m tools.RemarkInput) bool { return m.Kind == string(kind) })
	}
	if in.PerformanceClaim == tools.ClaimNotMeasured && !open(protocol.RemarkUnsupportedClaim) {
		return errors.New("performance_claim is not_measured, but no open remark says so: add one of kind unsupported_claim that quotes the claim")
	}
	if in.TradeOff == tools.TradeOffNotReported && !open(protocol.RemarkOther) {
		return errors.New("trade_off is not_reported, but no open remark says so: add one of kind other with the numbers that got worse")
	}
	for i := range resolved {
		rev.Remarks[i].Resolved = true
	}
	for _, m := range in.Remarks {
		rev.Remarks = append(rev.Remarks, protocol.ReviewRemark{
			ID: fmt.Sprintf("R%d", len(rev.Remarks)+1), Kind: protocol.RemarkKind(m.Kind), Severity: protocol.Severity(m.Severity),
			Title: strings.TrimSpace(m.Title), Detail: strings.TrimSpace(m.Detail),
			Path: strings.TrimSpace(m.Path), Line: m.Line, Round: rev.Rounds,
		})
	}
	return nil
}

// reviewInput gathers what the reviewer is shown.
func (r *runner) reviewInput(ctx context.Context) (prompt.ReviewInput, error) {
	diff, files, err := r.git.DiffWorktree(ctx, r.result.BaseSHA, artefactExcludes...)
	if err != nil {
		return prompt.ReviewInput{}, fmt.Errorf("read the diff: %w", err)
	}
	window := r.reviewWindow()
	in := prompt.ReviewInput{
		Task: r.cfg.Task, Plan: r.result.Plan, Notes: r.cfg.ApproveNotes,
		Summary: r.result.Summary, CommitSubject: r.commitSubject,
		Files:     files,
		Checks:    r.checkReport(),
		Commands:  commandReport(r.commandLog, min(maxReviewCommands, window/2)),
		Uncovered: toolchain.Uncovered(files),
	}
	in.Diff, in.Truncated = clipDiff(diff, min(maxReviewDiff, window))
	if claim := perfClaimRE.FindString(r.commitSubject + "\n" + r.result.Summary); claim != "" {
		if !slices.ContainsFunc(r.commandLog, func(c commandRun) bool { return measureRE.MatchString(c.command) }) {
			in.UnmeasuredClaim = claim
		}
	}
	if r.cfg.Revise != nil {
		in.Revision = true
		in.Comments, in.Answers = r.shownComments(), r.commentReport()
		in.Logs = r.shownLogs(maxReviewLogs)
	}
	if rev := r.result.Review; rev != nil {
		in.Earlier = remarkList(rev.Unresolved())
	}
	return in, nil
}

// perfClaimRE and measureRE only decide on a hint for the reviewer, who
// judges whether there is a claim and whether it was measured.
var (
	perfClaimRE = regexp.MustCompile(`(?i)\b(fast(er|est)|quicker|speed(s|ed)?[- ]?ups?|speeds? up|sped up|perf|performance|latency|throughput|optimi[sz]\w*|slow(er)?|(less|lower|reduc\w+) (memory|cpu|allocations?))\b`)
	measureRE   = regexp.MustCompile(`(?i)(bench|\btime\b|timeit|hyperfine|pprof|profil|explain|\bperf stat\b|\bwrk\b|\bk6\b|\bab -)`)
)

// checkReport describes the last final checks and what they printed.
func (r *runner) checkReport() string {
	var b strings.Builder
	for _, c := range r.result.Checks {
		if c.Stage != protocol.CheckFinal {
			continue
		}
		state := "passed"
		switch {
		case c.Unavailable:
			state = "could not run: command not found or not executable"
		case c.PreExisting:
			state = fmt.Sprintf("failed with exit code %d, as it did before the change", c.ExitCode)
		case !c.Passed:
			state = fmt.Sprintf("failed with exit code %d", c.ExitCode)
		}
		fmt.Fprintf(&b, "$ %s  (%s)\n%s\n\n", c.Command, state, policy.Truncate(c.Output, maxReviewCheck))
	}
	return strings.TrimSpace(b.String())
}

// commandReport lists the commands with their output, in order. When they
// don't fit in max bytes, the oldest lose their output, then are left out.
func commandReport(log []commandRun, max int) string {
	parts := make([]string, 0, len(log))
	size, omitted := 0, 0
	for i := len(log) - 1; i >= 0; i-- {
		c := log[i]
		part := "$ " + policy.Truncate(c.command, maxLoggedOutput) + "\n"
		if full := part + c.output + "\n"; size+len(full) <= max {
			part = full
		} else {
			part += "[output left out]\n"
		}
		if size+len(part) > max {
			omitted = i + 1
			break
		}
		size += len(part)
		parts = append(parts, part)
	}
	if omitted > 0 {
		parts = append(parts, fmt.Sprintf("[%d earlier commands left out]\n", omitted))
	}
	slices.Reverse(parts)
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// clipDiff cuts a diff to about max bytes, file by file, so that one large
// file (a lock file, generated code) doesn't hide the others.
func clipDiff(diff string, max int) (string, bool) {
	if len(diff) <= max {
		return diff, false
	}
	files := strings.Split(diff, "\ndiff --git ")
	each := min(maxReviewFileDiff, max/2)
	var b strings.Builder
	var omitted int
	for i, f := range files {
		if i > 0 {
			f = "diff --git " + f
		}
		f = policy.Truncate(f, each)
		if b.Len()+len(f) > max {
			omitted++
			continue
		}
		b.WriteString(f + "\n")
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "\n[the diff of %d more file(s) was left out]", omitted)
	}
	return strings.TrimSpace(b.String()), true
}

// remarkList renders remarks for a model.
func remarkList(remarks []protocol.ReviewRemark) string {
	var b strings.Builder
	for _, m := range remarks {
		fmt.Fprintf(&b, "%s (%s, %s)", m.ID, m.Kind, m.Severity)
		if m.Path != "" {
			b.WriteString(" " + remarkPlace(m))
		}
		fmt.Fprintf(&b, ": %s\n%s\n\n", m.Title, m.Detail)
	}
	return strings.TrimSpace(b.String())
}

func remarkPlace(m protocol.ReviewRemark) string {
	if m.Path != "" && m.Line > 0 {
		return fmt.Sprintf("%s:%d", m.Path, m.Line)
	}
	return m.Path
}

// warnReview says, at the end of a run, what the review left open.
func (r *runner) warnReview() {
	rev := r.result.Review
	if rev == nil {
		return
	}
	if rev.Status == protocol.ReviewIncomplete {
		r.warn("the review of the change was not completed: " + rev.Error)
	} else if r.result.Status != protocol.StatusDone && rev.SentBack == rev.Rounds {
		r.warn("the change was not reviewed again after the review sent it back")
	}
	if open := rev.Unresolved(); len(open) > 0 {
		var titles []string
		for _, m := range open {
			titles = append(titles, m.Title)
		}
		r.warn(fmt.Sprintf("the review left %d remark(s) unresolved: %s", len(open), strings.Join(firstN(titles, 5), "; ")))
	}
}

// redactReview returns the review without secrets seen in the run.
func (r *runner) redactReview(rev *protocol.Review) *protocol.Review {
	if rev == nil || r.redact == nil {
		return rev
	}
	out := *rev
	out.Error = r.redact.Redact(out.Error)
	out.Remarks = slices.Clone(rev.Remarks)
	for i := range out.Remarks {
		m := &out.Remarks[i]
		m.Title, m.Detail = r.redact.Redact(m.Title), r.redact.Redact(m.Detail)
	}
	return &out
}
