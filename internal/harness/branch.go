package harness

import (
	"context"
	"regexp"
	"strings"

	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/protocol"
)

// DefaultBranchPrefix starts generated branch names unless another prefix
// is configured.
const DefaultBranchPrefix = "zenith/"

// pickBranch chooses the branch for the run and the prefix it was generated
// with ("" when it was given). First wins: cfg.Branch, the checkpoint's
// branch (moved under cfg.BranchPrefix when that differs from the prefix it
// was generated with), a new <prefix><slug>-<random> name.
func pickBranch(cfg Config, cp *protocol.Checkpoint) (branch, prefix string) {
	want := strings.TrimSpace(cfg.BranchPrefix)
	switch {
	case strings.TrimSpace(cfg.Branch) != "":
		return strings.TrimSpace(cfg.Branch), ""
	case cp != nil && cp.Branch != "":
		if cp.BranchPrefix == "" || !strings.HasPrefix(cp.Branch, cp.BranchPrefix) {
			return cp.Branch, ""
		}
		if want == "" || want == cp.BranchPrefix {
			return cp.Branch, cp.BranchPrefix
		}
		return want + strings.TrimPrefix(cp.Branch, cp.BranchPrefix), want
	}
	if want == "" {
		want = DefaultBranchPrefix
	}
	return want + slug(cfg.Task) + "-" + randHex(branchSuffixBytes), want
}

// branchSuffixBytes is the length of the random part of generated names.
const branchSuffixBytes = 3

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// toSlug turns s into lowercase words joined by hyphens, at most
// tools.MaxBranchSlug characters, cut between words unless the first word
// alone is longer. It is "" when s has no letters or digits it can use.
func toSlug(s string) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) <= tools.MaxBranchSlug {
		return s
	}
	// One character more, so a word that ends exactly at the limit stays.
	if i := strings.LastIndexByte(s[:tools.MaxBranchSlug+1], '-'); i > 0 {
		return s[:i]
	}
	return s[:tools.MaxBranchSlug]
}

// slug is the task's slug, or "task" when it has none.
func slug(task string) string {
	if s := toSlug(task); s != "" {
		return s
	}
	return "task"
}

// firstSlug returns the slug of the first text that has one. Secrets are
// redacted first: branch names end up in events and the result.
func (r *runner) firstSlug(texts ...string) string {
	for _, t := range texts {
		if s := toSlug(r.redact.Redact(t)); s != "" {
			return s
		}
	}
	return ""
}

// planLeadRE matches the "Implementation plan: " that opens many titles.
var planLeadRE = regexp.MustCompile(`(?i)^(implementation\s+)?plan\b\s*([:\x{2013}\x{2014}-]|for\b|to\b)?\s*`)

// planTitle returns the title of a plan that opens with a top-level
// Markdown heading, or "" when there is none or it says nothing about the
// change ("# Plan", "# Overview").
func planTitle(plan string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(plan), "\n")
	title, ok := strings.CutPrefix(first, "# ")
	if !ok {
		return ""
	}
	title = subjectText(planLeadRE.ReplaceAllString(strings.TrimSpace(title), ""))
	if !strings.Contains(toSlug(title), "-") {
		return "" // a single word is a section name, not a title
	}
	return title
}

// subjectText is a commit subject without its Conventional Commits type,
// which would take up much of a slug.
func subjectText(subject string) string {
	if conventionalRE.MatchString(subject) {
		_, subject, _ = strings.Cut(subject, ": ")
	}
	return subject
}

// renamedBranch is the run's branch with another slug: same prefix, same
// random suffix. A branch that was given explicitly keeps its name.
func (r *runner) renamedBranch(slug string) string {
	i := strings.LastIndexByte(r.branch, '-')
	if r.branchPrefix == "" || i < len(r.branchPrefix) {
		return r.branch
	}
	return r.branchPrefix + slug + r.branch[i:]
}

// namedAfterTask reports whether the branch still has the generated name
// based on the task, i.e. neither the user nor a plan named it.
func (r *runner) namedAfterTask() bool {
	return r.branchPrefix != "" && r.branch == r.renamedBranch(slug(r.cfg.Task))
}

// renameBranch renames a branch named after the task to say what the change
// does (issue #41), using the agent's branch_slug, else its commit subject.
// The name is cosmetic, so a rename that isn't possible keeps the old one.
func (r *runner) renameBranch(ctx context.Context) {
	if !r.namedAfterTask() {
		return
	}
	subject := oneLineSubject(r.commitSubject)
	if subject == "" {
		subject = conventionalLine(r.result.Summary)
	}
	s := r.firstSlug(r.branchSlug, subjectText(subject))
	if s == "" {
		return
	}
	to := r.renamedBranch(s)
	if to == r.branch || r.git.CurrentBranch(ctx) != r.branch {
		return
	}
	// A remote-tracking ref means a command of the agent's pushed it.
	if pushed, err := r.git.Run(ctx, "for-each-ref", "refs/remotes/*/"+r.branch); err != nil || pushed != "" {
		return
	}
	if _, err := r.git.Run(ctx, "branch", "-m", r.branch, to); err != nil {
		r.cfg.Logger.Warn("rename branch", "from", r.branch, "to", to, "error", err)
		return
	}
	r.branch, r.result.Branch = to, to
}
