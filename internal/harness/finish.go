package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/divmora/zenith/internal/secrets"
	"github.com/divmora/zenith/internal/toolchain"
	"github.com/divmora/zenith/pkg/protocol"
)

// artefactExcludes keep build and tool output out of zenith's commit even
// when the repository doesn't ignore it (issue #16).
var artefactExcludes = []string{
	":(exclude,glob)**/__pycache__/**",
	":(exclude,glob)**/*.pyc",
	":(exclude,glob)**/.pytest_cache/**",
	":(exclude,glob)**/.mypy_cache/**",
	":(exclude,glob)**/.ruff_cache/**",
	":(exclude,glob)**/node_modules/**",
	":(exclude,glob)**/.DS_Store",
}

// warn emits a warning event (which also lands in Result.Warnings).
func (r *runner) warn(text string) {
	r.emit(protocol.Event{Type: protocol.EventWarning, Text: text})
}

// scanStaged looks for credentials in the lines about to be committed.
func (r *runner) scanStaged(ctx context.Context) {
	diff, err := r.git.Run(ctx, "diff", "--cached", "-U0", "--no-color", "--no-ext-diff")
	if err != nil {
		r.cfg.Logger.Warn("secret scan", "error", err)
		return
	}
	found := secrets.ScanDiff(diff)
	if len(found) == 0 {
		return
	}
	var where []string
	for _, f := range found {
		r.result.SecretFindings = append(r.result.SecretFindings, protocol.SecretFinding(f))
		where = append(where, fmt.Sprintf("%s:%d (%s)", f.Path, f.Line, f.Rule))
	}
	r.warn("the commit adds lines that look like credentials: " + strings.Join(where, ", ") +
		". Check them before publishing; zenith publish refuses to push them without --allow-secrets")
}

// commitNotes are lines added to the commit message about what was not
// checked or looks wrong.
func (r *runner) commitNotes() []string {
	var notes []string
	switch {
	case len(r.checks) == 0:
		notes = append(notes, "Not verified: zenith found no checks to run for this repository.")
	case r.result.Verified == nil:
		notes = append(notes, "UNVERIFIED: zenith's checks did not run on this commit.")
	case !*r.result.Verified:
		notes = append(notes, "UNVERIFIED: zenith's checks did not all pass on this commit (see the result file).")
	}
	if len(r.result.SecretFindings) > 0 {
		notes = append(notes, fmt.Sprintf("WARNING: %d added line(s) look like credentials.", len(r.result.SecretFindings)))
	}
	return notes
}

// stoppedSummary describes a run that stopped before the agent finished.
func (r *runner) stoppedSummary(ctx context.Context) string {
	s := "Stopped before finishing"
	if r.result.Error != "" {
		s += ": " + r.result.Error
	}
	s += "."
	if out, err := r.git.Run(ctx, "status", "--porcelain", "--untracked-files=all"); err == nil && out != "" {
		var files []string
		for _, l := range strings.Split(out, "\n") {
			if len(l) > 3 {
				files = append(files, strings.TrimSpace(l[3:]))
			}
		}
		if len(files) > 20 {
			files = append(files[:20], fmt.Sprintf("and %d more", len(files)-20))
		}
		s += " Files changed so far: " + strings.Join(files, ", ") + "."
	}
	return s + " The work is incomplete and was not reviewed by the agent."
}

// afterCommit reports what the commit covers and puts the user's checkout
// back where it was.
func (r *runner) afterCommit(ctx context.Context) {
	if len(r.result.Files) > 0 {
		if un := toolchain.Uncovered(r.result.Files); len(un) > 0 {
			r.result.UncoveredFiles = un
			r.warn(fmt.Sprintf("%d changed file(s) are in languages with no toolchain here (%s), so no check could have run them: %s",
				len(un), strings.Join(toolchain.Missing(r.result.Files), ", "), strings.Join(firstN(un, 10), ", ")))
		}
		for _, f := range r.result.Files {
			if !r.touched[f] {
				r.result.FilesByCommands = append(r.result.FilesByCommands, f)
			}
		}
		if bad := r.unknownPaths(ctx, r.result.Summary); len(bad) > 0 {
			r.warn("the summary mentions files that are not in the change or the repository: " + strings.Join(bad, ", "))
		}
	}
	r.restoreCheckout(ctx)
}

var (
	urlRE  = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://\S+`)
	pathRE = regexp.MustCompile(`[A-Za-z0-9_.\-]+(?:/[A-Za-z0-9_.\-]+)+\.[A-Za-z0-9]{1,8}\b`)
)

// unknownPaths returns file paths named in text that are neither changed
// files nor files in the commit (issue #19).
func (r *runner) unknownPaths(ctx context.Context, text string) []string {
	changed := map[string]bool{}
	for _, f := range r.result.Files {
		changed[f] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range pathRE.FindAllString(urlRE.ReplaceAllString(text, " "), -1) {
		p = strings.TrimPrefix(strings.Trim(p, "."), "./")
		if seen[p] || changed[p] {
			continue
		}
		seen[p] = true
		if _, err := r.git.Run(ctx, "cat-file", "-e", r.result.CommitSHA+":"+p); err != nil {
			out = append(out, p)
		}
	}
	return out
}

// restoreCheckout leaves the user's checkout as it was before the run
// (issue #19): back on the base branch, with the work kept on the zenith
// branch. A branch or worktree that got no commit is removed.
func (r *runner) restoreCheckout(ctx context.Context) {
	if r.worktree != "" {
		if r.result.CommitSHA == "" {
			r.removeWorktree()
			r.dropBranch(ctx)
		}
		return
	}
	target := r.result.BaseBranch
	args := []string{"switch", "--quiet", target}
	if target == "" {
		args = []string{"switch", "--quiet", "--detach", r.result.BaseSHA}
	}
	if _, err := r.git.Run(ctx, args...); err != nil {
		r.warn("could not switch the checkout back after the run: " + err.Error())
		return
	}
	if r.result.CommitSHA == "" {
		r.dropBranch(ctx)
	}
}

func (r *runner) dropBranch(ctx context.Context) {
	if r.result.Branch == "" {
		return
	}
	if _, err := r.repo.Run(ctx, "branch", "--quiet", "-D", r.result.Branch); err != nil {
		r.cfg.Logger.Warn("delete empty branch", "branch", r.result.Branch, "error", err)
		return
	}
	r.result.Branch = ""
}

// redactEvent hides secrets in what an event carries (issue #17). The
// model still sees everything; this is about files on disk and logs.
func (r *runner) redactEvent(e protocol.Event) protocol.Event {
	if r.redact == nil {
		return e
	}
	e.Text = r.redact.Redact(e.Text)
	if e.Tool != nil {
		t := *e.Tool
		if len(t.Input) > 0 {
			if red := r.redact.Redact(string(t.Input)); red != string(t.Input) && json.Valid([]byte(red)) {
				t.Input = json.RawMessage(red)
			}
		}
		t.Output = r.redact.Redact(t.Output)
		e.Tool = &t
	}
	if e.Check != nil {
		c := *e.Check
		c.Output = r.redact.Redact(c.Output)
		e.Check = &c
	}
	if e.Commit != nil {
		c := *e.Commit
		c.Message = r.redact.Redact(c.Message)
		e.Commit = &c
	}
	return e
}

// redactResult hides secrets in the result's free text and commands.
func (r *runner) redactResult() {
	if r.redact == nil {
		return
	}
	res := &r.result
	for i := range res.Commands {
		res.Commands[i] = r.redact.Redact(res.Commands[i])
	}
	res.Summary = r.redact.Redact(res.Summary)
	res.Plan = r.redact.Redact(res.Plan)
	res.Error = r.redact.Redact(res.Error)
	for i := range res.Checks {
		res.Checks[i].Output = r.redact.Redact(res.Checks[i].Output)
	}
}

func firstN(s []string, n int) []string {
	if len(s) <= n {
		return s
	}
	return append(append([]string(nil), s[:n]...), fmt.Sprintf("and %d more", len(s)-n))
}
