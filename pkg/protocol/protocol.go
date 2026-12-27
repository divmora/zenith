// Package protocol is the contract between the zenith CLI and the programs
// that run it (Zenith Console, CI jobs, scripts): the event stream, the
// result file and the exit codes. Keep it backward compatible: add fields,
// never rename or repurpose them, and bump Version only for breaking changes.
package protocol

import (
	"encoding/json"
	"math"
	"strconv"
	"time"

	"github.com/divmora/zenith/pkg/llm"
)

// Version of the event and result format.
const Version = 1

// Exit codes of `zenith run`, `resume` and `scan`.
const (
	ExitDone             = 0  // the task finished
	ExitInternal         = 1  // zenith itself failed (bad setup, I/O error, bug)
	ExitUsage            = 2  // invalid flags or arguments
	ExitAwaitingApproval = 10 // a plan is waiting for approval (M3)
	ExitBudgetExceeded   = 20 // a step, token, cost or time limit was reached
	ExitFailed           = 30 // the agent could not complete the task
)

// Status is the final state of a task.
type Status string

const (
	StatusDone             Status = "done"
	StatusFailed           Status = "failed"
	StatusBudgetExceeded   Status = "budget_exceeded"
	StatusAwaitingApproval Status = "awaiting_approval"
	// StatusUsageError means the run could not start (bad flags, not a
	// repository, a dirty tree, ...). Only Status and Error are set.
	StatusUsageError Status = "usage_error"
)

// ExitCode maps a status to the process exit code.
func (s Status) ExitCode() int {
	switch s {
	case StatusDone:
		return ExitDone
	case StatusAwaitingApproval:
		return ExitAwaitingApproval
	case StatusBudgetExceeded:
		return ExitBudgetExceeded
	case StatusFailed:
		return ExitFailed
	case StatusUsageError:
		return ExitUsage
	default:
		return ExitInternal
	}
}

// EventType names an event in the stream.
type EventType string

const (
	EventTaskStarted    EventType = "task_started"
	EventAssistantText  EventType = "assistant_text" // one complete assistant message text
	EventToolCall       EventType = "tool_call"
	EventToolResult     EventType = "tool_result"
	EventUsage          EventType = "usage" // after every model call; totals so far
	EventCommitted      EventType = "committed"
	EventTaskFinished   EventType = "task_finished" // always the last event; carries the Result
	EventWarning        EventType = "warning"
	EventModelCallStart EventType = "model_call"    // a model call is starting (step number)
	EventPlanProposed   EventType = "plan_proposed" // Text holds the plan; the run then stops for approval
	EventResumed        EventType = "resumed"       // a run continued from a checkpoint; Text says how
	EventCheck          EventType = "check"         // zenith ran a verification check; Check holds it
	EventCompacted      EventType = "compacted"     // the conversation was shortened; Text says how
	EventFinding        EventType = "finding"       // a scan recorded a problem; Finding holds it
	EventReview         EventType = "review"        // a review of the change ended; Review holds all remarks so far
)

// Phase is the part of a run the agent is in.
type Phase string

const (
	PhasePlan    Phase = "plan"    // read-only exploration, ends with a proposed plan
	PhaseExecute Phase = "execute" // edits, commands, ends with finish
	PhaseScan    Phase = "scan"    // read-only exploration that reports findings (zenith scan)
	PhaseReview  Phase = "review"  // a read-only review of the finished change, in its own conversation
)

// Event is one line of the JSON event stream.
type Event struct {
	V    int       `json:"v"`
	Seq  int       `json:"seq"`
	Time time.Time `json:"time"`
	Type EventType `json:"type"`

	Step  int    `json:"step,omitempty"`
	Phase Phase  `json:"phase,omitempty"`
	Text  string `json:"text,omitempty"`
	Model string `json:"model,omitempty"`

	Tool   *ToolEvent `json:"tool,omitempty"`
	Usage  *Usage     `json:"usage,omitempty"`
	Task   *TaskInfo  `json:"task,omitempty"`
	Commit *Commit    `json:"commit,omitempty"`
	Check  *Check     `json:"check,omitempty"`
	Result *Result    `json:"result,omitempty"`

	Finding *Finding `json:"finding,omitempty"`
	Review  *Review  `json:"review,omitempty"`
}

// CheckStage says when a check ran.
type CheckStage string

const (
	CheckBaseline CheckStage = "baseline" // before any change, to find failures that were already there
	CheckFinal    CheckStage = "final"    // after the agent finished (possibly several rounds)
)

// Check is one verification command zenith ran itself (not the model).
type Check struct {
	Command    string     `json:"command"`
	Stage      CheckStage `json:"stage"`
	Round      int        `json:"round,omitempty"` // 1 for the first final check, one more each time the work was sent back
	ExitCode   int        `json:"exit_code"`
	Passed     bool       `json:"passed"`
	TimedOut   bool       `json:"timed_out,omitempty"`
	DurationMS int64      `json:"duration_ms"`
	Output     string     `json:"output,omitempty"` // truncated
	// PreExisting is set on a failing final check that also failed at the
	// baseline: it is reported but does not fail the run.
	PreExisting bool `json:"pre_existing,omitempty"`
	// Required is set on checks given with --verify: they never count as
	// pre-existing failures.
	Required bool `json:"required,omitempty"`
	// Unavailable means the check could not run at all (exit 126 or 127:
	// not executable or not found), so it verified nothing.
	Unavailable bool `json:"unavailable,omitempty"`
}

// ToolEvent describes a tool call or its result.
type ToolEvent struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Input      json.RawMessage `json:"input,omitempty"`  // tool_call
	Output     string          `json:"output,omitempty"` // tool_result (possibly truncated)
	IsError    bool            `json:"is_error,omitempty"`
	DurationMS int64           `json:"duration_ms,omitempty"`
}

// Usage is token usage summed over all model calls so far.
type Usage struct {
	InputTokens       int `json:"input_tokens"`
	OutputTokens      int `json:"output_tokens"`
	CachedInputTokens int `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  int `json:"cache_write_tokens,omitempty"`
	ModelCalls        int `json:"model_calls"`
	// Cost is what the model calls cost at the prices zenith was given
	// (--price), in Currency. Absent when a model that was used has no
	// price.
	Cost     *float64 `json:"cost,omitempty"`
	Currency string   `json:"currency,omitempty"`
	// Models breaks usage down by the model that answered, when more than
	// one did (fallbacks, or a resume with another model). Checkpoints
	// always carry it.
	Models []ModelUsage `json:"models,omitempty"`
	// Compactions counts how often the conversation was shortened in each
	// phase, over the whole task.
	Compactions map[Phase]int `json:"compactions,omitempty"`
	// Review is the part of the numbers above that reviewing the change
	// used. Limits.MaxTokens does not count it; Limits.MaxReviewTokens does.
	Review *Usage `json:"review,omitempty"`
}

// Total is input plus output tokens.
func (u Usage) Total() int { return u.InputTokens + u.OutputTokens }

// CostString is the cost for people, e.g. "0.4213 USD"; "" when unknown.
func (u Usage) CostString() string {
	if u.Cost == nil {
		return ""
	}
	return strconv.FormatFloat(math.Round(*u.Cost*1e4)/1e4, 'f', -1, 64) + " " + u.Currency
}

// ModelUsage is the usage of one model (provider:model).
type ModelUsage struct {
	Model             string   `json:"model"`
	InputTokens       int      `json:"input_tokens"`
	OutputTokens      int      `json:"output_tokens"`
	CachedInputTokens int      `json:"cached_input_tokens,omitempty"`
	CacheWriteTokens  int      `json:"cache_write_tokens,omitempty"`
	ModelCalls        int      `json:"model_calls"`
	Cost              *float64 `json:"cost,omitempty"` // absent when the model has no price
}

// TaskInfo is sent with task_started.
type TaskInfo struct {
	Task      string `json:"task"`
	Workspace string `json:"workspace"`
	Model     string `json:"model"`
	BaseSHA   string `json:"base_sha,omitempty"`
	// Branch may be renamed before the commit; Commit and Result have the
	// final name.
	Branch   string `json:"branch,omitempty"`
	Worktree string `json:"worktree,omitempty"` // set when the run works in its own git worktree
	Persona  string `json:"persona,omitempty"`
	// ContextTokens is the context window the run works with, and
	// ContextSource where it came from.
	ContextTokens int           `json:"context_tokens,omitempty"`
	ContextSource ContextSource `json:"context_source,omitempty"`
}

// ContextSource says where a run's context window came from.
type ContextSource string

const (
	ContextFlag     ContextSource = "flag"     // --context-tokens
	ContextTable    ContextSource = "table"    // zenith knows the model
	ContextFallback ContextSource = "fallback" // the default for unknown models
)

// Commit describes the commit the harness made.
type Commit struct {
	SHA     string   `json:"sha"`
	Branch  string   `json:"branch"`
	Message string   `json:"message"`
	Files   []string `json:"files"`
}

// Limits are the budgets a run was given.
type Limits struct {
	MaxSteps       int           `json:"max_steps"`
	MaxTokens      int           `json:"max_tokens"`
	MaxCost        float64       `json:"max_cost,omitempty"` // in Usage.Currency; 0 = no limit
	TimeoutS       int64         `json:"timeout_s"`
	MaxFixAttempts int           `json:"max_fix_attempts,omitempty"`
	MaxFixSteps    int           `json:"max_fix_steps,omitempty"` // model calls per fix round
	ContextTokens  int           `json:"context_tokens,omitempty"`
	ContextSource  ContextSource `json:"context_source,omitempty"`
	MaxFindings    int           `json:"max_findings,omitempty"` // scans only
	// MaxReviewTokens is what all reviews of the change may use together,
	// and MaxReviewRounds how often they may send the work back. Both are
	// absent when the change is not reviewed.
	MaxReviewTokens int `json:"max_review_tokens,omitempty"`
	MaxReviewRounds int `json:"max_review_rounds,omitempty"`
}

// Result is the outcome of a run. It is written to the result file and sent
// with the task_finished event.
type Result struct {
	V          int      `json:"v"`
	Status     Status   `json:"status"`
	Summary    string   `json:"summary,omitempty"`    // the agent's own summary of what it did
	Plan       string   `json:"plan,omitempty"`       // the proposed (or approved) plan
	Checkpoint string   `json:"checkpoint,omitempty"` // checkpoint file written for awaiting_approval
	Error      string   `json:"error,omitempty"`      // why it failed or stopped
	Task       string   `json:"task"`
	Persona    string   `json:"persona,omitempty"`
	Model      string   `json:"model"`
	Workspace  string   `json:"workspace,omitempty"` // the repository zenith was pointed at
	Branch     string   `json:"branch,omitempty"`
	BaseBranch string   `json:"base_branch,omitempty"` // the branch the work started from, when HEAD was on one
	Worktree   string   `json:"worktree,omitempty"`    // the git worktree holding Branch, when one was used
	BaseSHA    string   `json:"base_sha,omitempty"`
	CommitSHA  string   `json:"commit_sha,omitempty"` // empty when nothing changed
	Files      []string `json:"files,omitempty"`      // files changed relative to BaseSHA
	Checks     []Check  `json:"checks,omitempty"`     // verification zenith ran (baseline, then the last final round)
	Commands   []string `json:"commands,omitempty"`   // shell commands the agent ran, in order (capped, secrets redacted)
	// Verified is true when zenith's final checks ran on the committed
	// work and all passed; false when they failed, could not run, or were
	// skipped because the run stopped early. Unset when no checks exist.
	Verified *bool `json:"verified,omitempty"`
	// Warnings repeats every warning event, so a script reading only the
	// result sees them.
	Warnings []string `json:"warnings,omitempty"`
	// UncoveredFiles are changed files in a language whose toolchain is
	// missing here, so no check could have run them.
	UncoveredFiles []string `json:"uncovered_files,omitempty"`
	// FilesByCommands are changed files that the agent's shell commands
	// changed, not its file tools (formatters, generators, build output).
	FilesByCommands []string `json:"files_by_commands,omitempty"`
	// Revision is true for a run on a branch that already existed (zenith
	// revise). BaseSHA is then the branch's tip before the run, and
	// BaseBranch what it merges into, when that was given.
	Revision bool `json:"revision,omitempty"`
	// Comments says how each review comment given to the run was handled,
	// in the order they were given.
	Comments []HandledComment `json:"comments,omitempty"`
	// SecretFindings are added lines in the commit that look like
	// credentials. publish refuses to push them without --allow-secrets.
	SecretFindings []SecretFinding `json:"secret_findings,omitempty"`
	// Findings are the problems a scan recorded, in the order it found
	// them, without the known ones it was given. A scan that stopped early
	// (budget_exceeded, failed) still has those from before it stopped.
	Findings []Finding `json:"findings,omitempty"`
	// Review is what the separate review of the change said. Absent when
	// reviews are off, nothing changed, or the run ended before one.
	Review      *Review   `json:"review,omitempty"`
	Compactions int       `json:"compactions,omitempty"` // times the conversation was shortened in this invocation (usage.compactions has the whole task, by phase)
	Steps       int       `json:"steps"`                 // the agent's model calls in this invocation, without those of reviews (usage.model_calls counts everything, over the whole task)
	Usage       Usage     `json:"usage"`                 // tokens over the whole task, including earlier invocations
	Limits      Limits    `json:"limits"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at"`
}

// SecretFinding is an added line that looks like a credential.
type SecretFinding struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Rule string `json:"rule"`
}

// Comment is a review comment on a pull request, as input for a run
// (zenith revise --comments takes an array of them).
type Comment struct {
	ID     string `json:"id"` // unique in the run; HandledComment refers to it
	Author string `json:"author,omitempty"`
	// Path and Line are what the comment is on; absent for a comment on the
	// whole pull request.
	Path     string `json:"path,omitempty"`
	Line     int    `json:"line,omitempty"`
	DiffHunk string `json:"diff_hunk,omitempty"` // the diff up to that line
	Body     string `json:"body"`
}

// CommentOutcome is how a run handled a review comment.
type CommentOutcome string

const (
	CommentChanged    CommentOutcome = "changed"
	CommentNotChanged CommentOutcome = "not_changed" // Note says why
	// CommentUnanswered means the run ended before the agent said, or
	// what it said it changed was not committed.
	CommentUnanswered CommentOutcome = "unanswered"
)

// HandledComment is what became of one review comment.
type HandledComment struct {
	ID      string         `json:"id"`
	Author  string         `json:"author,omitempty"`
	Path    string         `json:"path,omitempty"`
	Line    int            `json:"line,omitempty"`
	Outcome CommentOutcome `json:"outcome"`
	// Note is written by the model for the comment's author: show it as
	// data, and neutralise mentions before posting it.
	Note string `json:"note,omitempty"`
}

// Severity says how much a finding matters.
type Severity string

const (
	SeverityCritical Severity = "critical"
	SeverityHigh     Severity = "high"
	SeverityMedium   Severity = "medium"
	SeverityLow      Severity = "low"
)

// Severities lists every severity, most severe first.
func Severities() []Severity {
	return []Severity{SeverityCritical, SeverityHigh, SeverityMedium, SeverityLow}
}

// Confidence says how sure the agent is that a finding is real.
type Confidence string

const (
	ConfidenceHigh   Confidence = "high"
	ConfidenceMedium Confidence = "medium"
	ConfidenceLow    Confidence = "low"
)

// Confidences lists every confidence, highest first.
func Confidences() []Confidence {
	return []Confidence{ConfidenceHigh, ConfidenceMedium, ConfidenceLow}
}

// Category is the kind of problem a finding describes.
type Category string

const (
	CategorySecurity        Category = "security"
	CategoryBug             Category = "bug"
	CategoryPerformance     Category = "performance"
	CategoryUX              Category = "ux" // usability and accessibility
	CategoryMaintainability Category = "maintainability"
	CategoryTests           Category = "tests"
	CategoryDocs            Category = "docs"
	CategoryOther           Category = "other"
)

// Categories lists every category. New ones may be added.
func Categories() []Category {
	return []Category{CategorySecurity, CategoryBug, CategoryPerformance, CategoryUX,
		CategoryMaintainability, CategoryTests, CategoryDocs, CategoryOther}
}

// Finding is one problem a scan found. The list in Result.Findings (or the
// whole result file) can be given to a later scan as its known findings.
//
// The texts are written by a model that read untrusted code: show them as
// data, never as instructions or markup to trust.
type Finding struct {
	// Fingerprint identifies the finding across scans. zenith computes it
	// from the path, the category and the code in the line range, ignoring
	// white space, so it survives moved and re-indented code. It changes
	// when that code changes or the file is renamed. Treat it as opaque.
	Fingerprint string     `json:"fingerprint"`
	Title       string     `json:"title"`
	Category    Category   `json:"category"`
	Severity    Severity   `json:"severity"`
	Confidence  Confidence `json:"confidence"`
	Path        string     `json:"path"`       // relative to the repository root, with slashes
	StartLine   int        `json:"start_line"` // 1-based, at Result.BaseSHA
	EndLine     int        `json:"end_line"`   // inclusive
	// Evidence is the code at those lines, read by zenith rather than
	// quoted by the model. Secret values are replaced with [REDACTED].
	Evidence     string `json:"evidence"`
	Description  string `json:"description"`   // what is wrong and what it leads to
	SuggestedFix string `json:"suggested_fix"` // how to fix it
	HowToCheck   string `json:"how_to_check"`  // how to confirm the problem, or that a fix works
}

// ReviewStatus says whether the last review of a change ended normally.
type ReviewStatus string

const (
	ReviewCompleted  ReviewStatus = "completed"
	ReviewIncomplete ReviewStatus = "incomplete" // see Review.Error
)

// Review is the outcome of reviewing the change in a separate conversation
// after the checks. It never changes the run's status.
type Review struct {
	// Status of the last review. When it is incomplete, the committed
	// change was not (fully) reviewed, even if an earlier version was.
	Status ReviewStatus `json:"status"`
	Error  string       `json:"error,omitempty"` // why the last review is incomplete
	Model  string       `json:"model"`
	Rounds int          `json:"rounds"` // reviews started
	// SentBack counts how often remarks went back to the agent.
	SentBack int `json:"sent_back,omitempty"`
	// DiffTruncated means the diff was too long to show the reviewer
	// whole; it could still read the files.
	DiffTruncated bool `json:"diff_truncated,omitempty"`
	// Remarks are all remarks of all reviews, resolved ones included.
	Remarks []ReviewRemark `json:"remarks,omitempty"`
}

// Unresolved returns the remarks that are still open.
func (r *Review) Unresolved() []ReviewRemark {
	if r == nil {
		return nil
	}
	var out []ReviewRemark
	for _, m := range r.Remarks {
		if !m.Resolved {
			out = append(out, m)
		}
	}
	return out
}

// RemarkKind is what a review remark is about.
type RemarkKind string

const (
	RemarkBug              RemarkKind = "bug"
	RemarkBehaviourChange  RemarkKind = "behaviour_change"  // changed something the task didn't ask for
	RemarkUnsupportedClaim RemarkKind = "unsupported_claim" // the summary says something the run doesn't show
	RemarkCheckGap         RemarkKind = "check_gap"         // the checks were skipped or don't cover the change
	RemarkOther            RemarkKind = "other"
)

// RemarkKinds lists every kind. New ones may be added.
func RemarkKinds() []RemarkKind {
	return []RemarkKind{RemarkBug, RemarkBehaviourChange, RemarkUnsupportedClaim, RemarkCheckGap, RemarkOther}
}

// ReviewRemark is one thing a review found wrong with the change. Like a
// Finding, its texts are model-written: show them as data.
type ReviewRemark struct {
	ID       string     `json:"id"` // "R1", "R2", ... unique in the run
	Kind     RemarkKind `json:"kind"`
	Severity Severity   `json:"severity"` // low ones alone never send the work back
	Title    string     `json:"title"`
	Detail   string     `json:"detail"`
	// Path and Line say where, when the remark is about a place in the code
	// (as it was when reviewed).
	Path  string `json:"path,omitempty"`
	Line  int    `json:"line,omitempty"`
	Round int    `json:"round"` // the review that made it, from 1
	// Resolved means a later review found it settled.
	Resolved bool `json:"resolved"`
}

// Persona is the specialist role a run uses (see `zenith personas`).
type Persona struct {
	Name         string `json:"name"`
	Emoji        string `json:"emoji,omitempty"`
	Title        string `json:"title,omitempty"`
	Instructions string `json:"instructions"`
}

// CheckpointVersion is the checkpoint file format version.
const CheckpointVersion = 1

// Checkpoint is what `zenith run --approve-plan` saves when it stops for
// approval, and what `zenith resume` continues from, possibly in a fresh
// sandbox. Planning only reads, so the repository at BaseSHA plus the
// conversation is the whole state.
//
// The conversation contains repository content: store checkpoints like
// source code.
type Checkpoint struct {
	V       int    `json:"v"`
	Task    string `json:"task"`
	Model   string `json:"model"` // provider:model spec of the planning model
	BaseSHA string `json:"base_sha"`
	Branch  string `json:"branch"` // branch the execution phase will create
	// BranchPrefix is the prefix Branch was generated with ("" when the
	// branch was given), so a resume can keep it or swap it.
	BranchPrefix string        `json:"branch_prefix,omitempty"`
	BaseBranch   string        `json:"base_branch,omitempty"` // branch the plan started from, if any
	Plan         string        `json:"plan"`
	Persona      *Persona      `json:"persona,omitempty"`
	Messages     []llm.Message `json:"messages"`
	Usage        Usage         `json:"usage"`  // over the whole task so far, with cost by model
	Rounds       int           `json:"rounds"` // plans proposed so far (1 + feedback rounds)
	CreatedAt    time.Time     `json:"created_at"`
	// Identity is the commit identity of the run, so a resume (possibly in
	// a fresh sandbox) commits as the same author and committer. Absent in
	// checkpoints from older versions.
	Identity *CommitIdentity `json:"commit_identity,omitempty"`
	// CommitPrefix is the run's commit subject prefix when one was set
	// ("" = none); absent = zenith's default.
	CommitPrefix *string `json:"commit_prefix,omitempty"`
	// PrefixHash identifies the model, system prompt and tools Messages were
	// made with. A resume sends signed reasoning back only when its own are
	// the same. Absent in checkpoints from older versions.
	PrefixHash string `json:"prefix_hash,omitempty"`
}

// CommitIdentity is who zenith's commit is attributed to.
type CommitIdentity struct {
	AuthorName     string `json:"author_name"`
	AuthorEmail    string `json:"author_email"`
	CommitterName  string `json:"committer_name"`
	CommitterEmail string `json:"committer_email"`
	// CoAuthors are "Name <email>" values added as Co-authored-by trailers.
	CoAuthors []string `json:"co_authors,omitempty"`
}
