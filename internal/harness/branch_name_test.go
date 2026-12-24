package harness

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/divmora/zenith/internal/secrets"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

func TestSlugCutsAtWords(t *testing.T) {
	for in, want := range map[string]string{
		"Find the most severe security weakness in this repository": "find-the-most-severe-security-weakness",
		strings.Repeat("a", 36) + " bcd ef":                         strings.Repeat("a", 36) + "-bcd", // ends exactly at the limit
		strings.Repeat("x", 50):                                     strings.Repeat("x", 40),
		"été":                                                       "t",
		"日本語":                                                       "",
		"../Fix\nthis; rm -rf":                                      "fix-this-rm-rf",
	} {
		if got := toSlug(in); got != want {
			t.Errorf("toSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPlanTitle(t *testing.T) {
	for in, want := range map[string]string{
		"# Confine Jira attachments\n\n1. x":             "Confine Jira attachments",
		"\n# Implementation plan: cache templates\n":     "cache templates",
		"# Plan to cache templates":                      "cache templates",
		"# Plan — cache templates":                       "cache templates",
		"# Planner: skip empty rows":                     "Planner: skip empty rows",
		"# fix(api): reject empty names":                 "reject empty names",
		"# Implementation Plan\n\nText":                  "",
		"# Overview\n\nText":                             "",
		"1. Add calc.go\n# Not the title of this plan\n": "",
		"": "",
	} {
		if got := planTitle(in); got != want {
			t.Errorf("planTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func finishSlug(subject, slug string) llmtest.Step {
	return llmtest.Call("f", "finish", map[string]any{"summary": "Done.", "success": true, "commit_subject": subject, "branch_slug": slug})
}

func wantBranch(t *testing.T, got, prefixAndSlug string) {
	t.Helper()
	if !regexp.MustCompile(`^` + regexp.QuoteMeta(prefixAndSlug) + `-[0-9a-f]{6}$`).MatchString(got) {
		t.Errorf("branch = %q, want %s-<random>", got, prefixAndSlug)
	}
}

func TestBranchRenamedFromFinish(t *testing.T) {
	for _, tc := range []struct {
		name, subject, slug, branch string
		worktree                    bool
		want                        string // without the random suffix; "" = exactly tc.branch
	}{
		{name: "slug", subject: "feat: add calc", slug: "calc-package", want: "zenith/calc-package"},
		{name: "slug normalised", slug: "Fix/The Calc..", want: "zenith/fix-the-calc"},
		{name: "subject", subject: "fix(security): confine Jira attachments to files", want: "zenith/confine-jira-attachments-to-files"},
		{name: "unusable slug", subject: "feat: add sums", slug: "!!", want: "zenith/add-sums"},
		{name: "neither", want: "zenith/add-a-calc-package"},
		{name: "worktree", slug: "calc-package", worktree: true, want: "zenith/calc-package"},
		{name: "given branch", slug: "calc-package", branch: "PROJ-1-fix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			dir := repo(t)
			var events []protocol.Event
			cfg := config(t, dir, llmtest.New(writeCalc(), finishSlug(tc.subject, tc.slug)), &events)
			cfg.Branch, cfg.Worktree = tc.branch, tc.worktree
			res, err := Run(context.Background(), cfg)
			if err != nil || res.CommitSHA == "" {
				t.Fatalf("res=%+v err=%v", res, err)
			}
			if tc.want == "" {
				if res.Branch != tc.branch {
					t.Errorf("branch = %q, want %q", res.Branch, tc.branch)
				}
			} else {
				wantBranch(t, res.Branch, tc.want)
			}
			if got := gitRun(t, dir, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads"); !strings.Contains(got, res.Branch+" "+res.CommitSHA) || strings.Count(got, "\n") != 1 {
				t.Errorf("want only main and %s, got:\n%s", res.Branch, got)
			}
			for _, e := range events {
				if e.Type == protocol.EventCommitted && e.Commit.Branch != res.Branch {
					t.Errorf("committed event branch = %q, result has %q", e.Commit.Branch, res.Branch)
				}
			}
			if tc.worktree {
				if got := gitRun(t, res.Worktree, "rev-parse", "--abbrev-ref", "HEAD"); got != res.Branch {
					t.Errorf("worktree is on %q", got)
				}
			}
		})
	}
}

func TestPushedBranchKeepsItsName(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	model := llmtest.New(writeCalc(), llmtest.Step{Reply: func(*llm.Request) (*llm.Response, error) {
		// What a push by one of the agent's commands leaves behind.
		b := gitRun(t, dir, "rev-parse", "--abbrev-ref", "HEAD")
		gitRun(t, dir, "update-ref", "refs/remotes/origin/"+b, "HEAD")
		return finishSlug("", "calc-package").Response, nil
	}})
	res, err := Run(context.Background(), config(t, dir, model, &events))
	if err != nil {
		t.Fatal(err)
	}
	wantBranch(t, res.Branch, "zenith/add-a-calc-package")
}

func proposeSlug(plan, slug string) llmtest.Step {
	return llmtest.Call("p", "propose_plan", map[string]any{"plan": plan, "branch_slug": slug})
}

func TestBranchNamedAfterPlan(t *testing.T) {
	for _, tc := range []struct{ name, plan, slug, planned, final string }{
		{"slug", "# Add sums\n\n1. x", "calc-sums", "zenith/calc-sums", "zenith/calc-sums"},
		{"title", "# Plan: add sums\n\n1. x", "", "zenith/add-sums", "zenith/add-sums"},
		// The plan gave no name, so finish may.
		{"untitled", "1. Add calc.go", "", "zenith/add-a-calc-package", "zenith/from-finish"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := repo(t)
			_, cpPath, _ := planRun(t, dir, proposeSlug(tc.plan, tc.slug))
			cp, err := LoadCheckpoint(cpPath)
			if err != nil {
				t.Fatal(err)
			}
			wantBranch(t, cp.Branch, tc.planned)
			var events []protocol.Event
			cfg := config(t, dir, llmtest.New(writeCalc(), finishSlug("", "from-finish")), &events)
			cfg.Resume, cfg.Approve = cp, true
			res, err := Run(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			wantBranch(t, res.Branch, tc.final)
			if res.Branch[len(res.Branch)-6:] != cp.Branch[len(cp.Branch)-6:] {
				t.Errorf("suffix changed: %s -> %s", cp.Branch, res.Branch)
			}
		})
	}
}

func TestRevisedPlanRenamesBranch(t *testing.T) {
	dir := repo(t)
	_, cpPath, _ := planRun(t, dir, proposeSlug("v1", "rewrite-everything"))
	cp, _ := LoadCheckpoint(cpPath)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(proposeSlug("v2", "one-small-change")), &events)
	cfg.Resume, cfg.Feedback, cfg.CheckpointPath = cp, "Smaller.", cpPath
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cp2, err := LoadCheckpoint(cpPath)
	if err != nil {
		t.Fatal(err)
	}
	wantBranch(t, cp2.Branch, "zenith/one-small-change")
}

func TestStoppedRunKeepsTaskBranch(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	model := llmtest.New(writeCalc(), llmtest.Step{Reply: func(*llm.Request) (*llm.Response, error) {
		return nil, errors.New("boom")
	}})
	res, err := Run(context.Background(), config(t, dir, model, &events))
	if err != nil || res.CommitSHA == "" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	wantBranch(t, res.Branch, "zenith/add-a-calc-package")
}

func TestBranchSlugHidesSecrets(t *testing.T) {
	r := &runner{redact: secrets.NewRedactor()}
	key := "AKIA" + "QWERTYUIOPASDFGH"
	if got := r.firstSlug("rotate " + key); got != "rotate-redacted" {
		t.Errorf("slug = %q", got)
	}
}
