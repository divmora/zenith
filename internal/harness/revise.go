package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/protocol"
)

// ReviseConfig makes the run continue on a branch that exists, usually one
// with an open pull request (issue #65): Config.Branch names it, and the
// work becomes a new commit on top. Comments and logs are untrusted.
type ReviseConfig struct {
	// Base is the branch the pull request merges into, if known. It is only
	// used to tell the agent what the pull request changed so far.
	Base     string
	Comments []protocol.Comment
	Logs     []CILog
}

// CILog is the output of a failed CI job.
type CILog struct{ Name, Text string }

const (
	maxComments = 100
	// Sizes, in bytes, of what the agent is shown. All of it stays in the
	// conversation's first message, which compaction never shortens.
	maxCommentsSize = 80_000
	maxCommentSize  = 8_000
	maxLogsSize     = 40_000
	maxStatSize     = 6_000
	maxCommitLines  = 30
)

// ParseComments reads a JSON array of review comments (protocol.Comment).
// IDs may be numbers, as in the APIs of code hosts; missing ones become C1,
// C2, ... by position.
func ParseComments(data []byte) ([]protocol.Comment, error) {
	var raw []struct {
		ID any `json:"id"`
		protocol.Comment
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber() // ids are too long for a float64
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("want a JSON array of comments with id and body: %w", err)
	}
	if len(raw) > maxComments {
		return nil, fmt.Errorf("%d comments are too many for one run (at most %d)", len(raw), maxComments)
	}
	out := make([]protocol.Comment, 0, len(raw))
	seen := map[string]bool{}
	for i, r := range raw {
		c := r.Comment
		switch id := r.ID.(type) {
		case nil:
		case string:
			c.ID = strings.TrimSpace(id)
		case json.Number:
			c.ID = id.String()
		default:
			return nil, fmt.Errorf("comment %d: the id must be a string or a number", i+1)
		}
		if c.ID == "" {
			c.ID = fmt.Sprintf("C%d", i+1)
		}
		switch {
		case strings.TrimSpace(c.Body) == "":
			return nil, fmt.Errorf("comment %s has no body", c.ID)
		case len(c.ID) > 200 || strings.ContainsAny(c.ID, "\r\n"):
			return nil, fmt.Errorf("comment %d: the id must be one line of at most 200 characters", i+1)
		case seen[c.ID]:
			return nil, fmt.Errorf("two comments have the id %s", c.ID)
		}
		seen[c.ID] = true
		out = append(out, c)
	}
	return out, nil
}

// reviseTask is the task when only comments or logs were given.
func reviseTask(rc *ReviseConfig) string {
	switch {
	case len(rc.Comments) > 0 && len(rc.Logs) > 0:
		return "Address the review comments on this pull request and fix its failing CI"
	case len(rc.Logs) > 0:
		return "Fix the failing CI of this pull request"
	case len(rc.Comments) > 0:
		return "Address the review comments on this pull request"
	}
	return ""
}

// setupRevise checks the options and finds the branch. It returns the
// commit the run starts from.
func (r *runner) setupRevise(ctx context.Context) (string, error) {
	rc, branch := r.cfg.Revise, strings.TrimSpace(r.cfg.Branch)
	switch {
	case r.cfg.Resume != nil || r.cfg.PlanFirst:
		return "", errors.New("plan approval is not supported on an existing branch")
	case branch == "":
		return "", errors.New("the branch to continue is required")
	case branch == strings.TrimSpace(rc.Base):
		return "", fmt.Errorf("the branch to continue and the base branch are both %s", branch)
	}
	commit := func(ref string) string {
		sha, err := r.repo.Run(ctx, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if err != nil {
			return ""
		}
		return sha
	}
	local, remote := commit("refs/heads/"+branch), commit("refs/remotes/origin/"+branch)
	switch {
	case local == "" && remote == "":
		return "", fmt.Errorf("branch %s is not in this repository; fetch it first", branch)
	case local == "":
		r.newLocal = true
		return remote, nil
	case remote != "" && !r.isAncestor(ctx, remote, local):
		// Working on without them would only fail at publish.
		return "", fmt.Errorf("branch %s lacks commits that origin/%s has; update it first, e.g. git merge --ff-only origin/%s", branch, branch, branch)
	}
	return local, nil
}

func (r *runner) isAncestor(ctx context.Context, a, b string) bool {
	_, err := r.repo.Run(ctx, "merge-base", "--is-ancestor", a, b)
	return err == nil
}

// checkoutRevised puts the checkout on the branch.
func (r *runner) checkoutRevised(ctx context.Context) error {
	args := []string{"switch", "--quiet", r.branch}
	switch {
	case r.newLocal:
		args = []string{"switch", "--quiet", "--no-track", "--create", r.branch, r.result.BaseSHA}
	case r.git.CurrentBranch(ctx) == r.branch:
		return nil
	}
	if _, err := r.git.Run(ctx, args...); err != nil {
		return fmt.Errorf("switch to branch %s: %w", r.branch, err)
	}
	return nil
}

// revisePrompt is the first message: the task, the branch so far, and the
// comments and logs.
func (r *runner) revisePrompt(ctx context.Context) string {
	rc := r.cfg.Revise
	in := prompt.ReviseInput{Task: r.cfg.Task, Branch: r.branch, Base: rc.Base, Comments: r.shownComments(), Logs: r.shownLogs(maxLogsSize)}
	tip := r.result.BaseSHA
	if rc.Base != "" {
		for _, ref := range []string{"refs/remotes/origin/" + rc.Base, "refs/heads/" + rc.Base} {
			// It fails when the base wasn't fetched or the clone is too shallow.
			if fork, err := r.repo.Run(ctx, "merge-base", ref, tip); err == nil && fork != tip {
				in.Fork = fork
				break
			}
		}
	}
	revs := tip
	if in.Fork != "" {
		revs = in.Fork + ".." + tip
		if stat, err := r.repo.Run(ctx, "diff", "--stat=120", "--no-color", "--no-ext-diff", in.Fork, tip); err == nil {
			in.Stat = policy.Truncate(stat, maxStatSize)
		}
	}
	if log, err := r.repo.Run(ctx, "log", "--no-color", "--format=%h %an: %s", fmt.Sprintf("-%d", maxCommitLines), revs); err == nil {
		in.Commits = log
	}
	return prompt.TaskRevise(in)
}

// shownComments renders the comments, cut so that all of them fit.
func (r *runner) shownComments() string {
	comments := slices.Clone(r.cfg.Revise.Comments)
	if len(comments) == 0 {
		return ""
	}
	each := min(maxCommentSize, maxCommentsSize/len(comments))
	for i := range comments {
		c := &comments[i]
		c.Body = policy.Truncate(c.Body, each)
		// The end of a hunk is the line the comment is on.
		if room := each / 4; len(c.DiffHunk) > room {
			c.DiffHunk = "[...]" + strings.ToValidUTF8(c.DiffHunk[len(c.DiffHunk)-room:], "")
		}
	}
	return prompt.ReviewComments(comments)
}

// ansiRE matches terminal escape sequences, which fill CI logs.
var ansiRE = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")

// shownLogs renders the CI logs in about max bytes together. Secret values
// in them are hidden from the model too: CI jobs have credentials that the
// run must never see.
func (r *runner) shownLogs(max int) string {
	logs := r.cfg.Revise.Logs
	parts := make([]string, 0, len(logs))
	for _, l := range logs {
		text := strings.ReplaceAll(ansiRE.ReplaceAllString(l.Text, ""), "\r\n", "\n")
		text = r.logRedactor.Redact(strings.ToValidUTF8(text, "\uFFFD"))
		parts = append(parts, prompt.CILog(l.Name, logTail(text, max/len(logs))))
	}
	return strings.Join(parts, "\n\n")
}

// logTail cuts a log to about max bytes. Failures are usually near the
// end, so most of what is kept is from there.
func logTail(s string, max int) string {
	if len(s) <= max {
		return s
	}
	head, start := max/5, len(s)-max*4/5
	return strings.ToValidUTF8(s[:head], "") + fmt.Sprintf("\n\n[... %d bytes left out ...]\n\n", start-head) + strings.ToValidUTF8(s[start:], "")
}

// recordComments keeps what finish says about the comments. It returns an
// error for the agent when an answer is missing or can't be true.
func (r *runner) recordComments(ctx context.Context, in []tools.CommentInput) error {
	answers := map[string]tools.CommentInput{}
	changed := false
	for _, a := range in {
		id := strings.TrimSpace(a.ID)
		if !slices.ContainsFunc(r.result.Comments, func(c protocol.HandledComment) bool { return c.ID == id }) {
			return fmt.Errorf("comments: there is no review comment %q", id)
		}
		if _, dup := answers[id]; dup {
			return fmt.Errorf("comments: %q is there twice; give one entry per comment", id)
		}
		answers[id] = a
		changed = changed || a.Outcome == string(protocol.CommentChanged)
	}
	var missing []string
	for _, c := range r.result.Comments {
		if _, ok := answers[c.ID]; !ok {
			missing = append(missing, c.ID)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("comments: say how you handled every review comment; missing: %s", strings.Join(missing, ", "))
	}
	if changed {
		_, files, err := r.git.DiffWorktree(ctx, r.result.BaseSHA, artefactExcludes...)
		if err == nil && len(files) == 0 {
			return errors.New("comments: an outcome is changed, but there are no changes in the workspace")
		}
	}
	for i := range r.result.Comments {
		c := &r.result.Comments[i]
		a := answers[c.ID]
		c.Outcome, c.Note = protocol.CommentOutcome(a.Outcome), cleanText(a.Note)
	}
	return nil
}

// commentReport lists the agent's answers for the reviewer.
func (r *runner) commentReport() string {
	var b strings.Builder
	for _, c := range r.result.Comments {
		fmt.Fprintf(&b, "%s: %s. %s\n", c.ID, c.Outcome, c.Note)
	}
	return strings.TrimSpace(b.String())
}

// settleComments makes the answers fit how the run ended: nothing counts
// as changed without a commit.
func (r *runner) settleComments() {
	var open []string
	for i := range r.result.Comments {
		c := &r.result.Comments[i]
		if c.Outcome == protocol.CommentChanged && r.result.CommitSHA == "" {
			c.Outcome, c.Note = protocol.CommentUnanswered, ""
		}
		if c.Outcome == protocol.CommentUnanswered {
			open = append(open, c.ID)
		}
	}
	if len(open) > 0 {
		r.warn("the agent did not say how it handled these review comments: " + strings.Join(firstN(open, 20), ", "))
	}
}

// keepHistory makes sure the commits that were on the branch stay on it,
// whatever the agent's commands did to them.
func (r *runner) keepHistory(ctx context.Context) error {
	if cur := r.git.CurrentBranch(ctx); cur != r.branch {
		return fmt.Errorf("the agent left branch %s, so its work can't be put there", r.branch)
	}
	if _, err := r.git.Run(ctx, "merge-base", "--is-ancestor", r.result.BaseSHA, "HEAD"); err == nil {
		return nil
	}
	if _, err := r.git.Run(ctx, "reset", "--quiet", "--soft", r.result.BaseSHA); err != nil {
		return fmt.Errorf("restore the commits of branch %s: %w", r.branch, err)
	}
	r.warn("the agent rewrote commits that were already on the branch; they were restored and its work was put on top as a new commit")
	return nil
}
