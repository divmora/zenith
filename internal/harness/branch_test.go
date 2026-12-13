package harness

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

func TestPickBranch(t *testing.T) {
	gen := &protocol.Checkpoint{Branch: "ai/fix-it-abc123", BranchPrefix: "ai/"}
	given := &protocol.Checkpoint{Branch: "PROJ-1-fix"}
	old := &protocol.Checkpoint{Branch: "zenith/fix-it-abc123"} // written before branch_prefix existed
	for _, tc := range []struct {
		name               string
		branch, prefix     string
		cp                 *protocol.Checkpoint
		wantBranch, wantPx string // wantBranch "" = generated, checked by prefix
	}{
		{name: "default", wantPx: "zenith/"},
		{name: "prefix", prefix: "ai/", wantPx: "ai/"},
		{name: "prefix trimmed", prefix: " feature/ ", wantPx: "feature/"},
		{name: "explicit branch wins", branch: "my-branch", prefix: "ai/", wantBranch: "my-branch"},
		{name: "resume keeps generated", cp: gen, wantBranch: "ai/fix-it-abc123", wantPx: "ai/"},
		{name: "resume same prefix", prefix: "ai/", cp: gen, wantBranch: "ai/fix-it-abc123", wantPx: "ai/"},
		{name: "resume new prefix", prefix: "fix/", cp: gen, wantBranch: "fix/fix-it-abc123", wantPx: "fix/"},
		{name: "resume --branch overrides", branch: "PROJ-2-other", cp: gen, wantBranch: "PROJ-2-other"},
		{name: "resume keeps given branch", prefix: "fix/", cp: given, wantBranch: "PROJ-1-fix"},
		{name: "resume old checkpoint", prefix: "fix/", cp: old, wantBranch: "zenith/fix-it-abc123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, px := pickBranch(Config{Task: "Fix it", Branch: tc.branch, BranchPrefix: tc.prefix}, tc.cp)
			if px != tc.wantPx {
				t.Errorf("prefix = %q, want %q", px, tc.wantPx)
			}
			if tc.wantBranch != "" && b != tc.wantBranch {
				t.Errorf("branch = %q, want %q", b, tc.wantBranch)
			}
			if tc.wantBranch == "" && !strings.HasPrefix(b, tc.wantPx+"fix-it-") {
				t.Errorf("branch = %q, want %sfix-it-<random>", b, tc.wantPx)
			}
		})
	}
}

func TestBranchPrefixInRunAndWorktree(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(propose("Add calc.go")), &events)
	cfg.BranchPrefix = "ai/"
	cfg.PlanFirst = true
	cfg.CheckpointPath = filepath.Join(t.TempDir(), "cp.json")
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cp, err := LoadCheckpoint(cfg.CheckpointPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cp.Branch, "ai/") || cp.BranchPrefix != "ai/" {
		t.Fatalf("checkpoint branch %q prefix %q", cp.Branch, cp.BranchPrefix)
	}

	// Approve with no prefix configured, in a default worktree: the
	// checkpoint's branch is used and the worktree is named without the
	// prefix.
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	cfg = config(t, dir, llmtest.New(
		llmtest.Call("w", "write_file", map[string]any{"path": "calc.go", "content": "package calc\n"}),
		finish("done", true),
	), &events)
	cfg.Resume = cp
	cfg.Approve = true
	cfg.NoVerify = true
	cfg.Worktree = true
	res, err := Run(context.Background(), cfg)
	if err != nil || res.Branch != cp.Branch || res.CommitSHA == "" {
		t.Fatalf("res=%+v err=%v, want branch %s", res, err, cp.Branch)
	}
	want := filepath.Join(cache, "zenith", "worktrees", filepath.Base(dir)+"-"+strings.TrimPrefix(cp.Branch, "ai/"))
	if res.Worktree != want {
		t.Errorf("worktree = %s, want %s", res.Worktree, want)
	}
}

func TestResumeFeedbackRecordsBranchOverride(t *testing.T) {
	dir := repo(t)
	_, cpPath, _ := planRun(t, dir, propose("v1"))
	cp, _ := LoadCheckpoint(cpPath)
	if !strings.HasPrefix(cp.Branch, "zenith/") || cp.BranchPrefix != "zenith/" {
		t.Fatalf("checkpoint branch %q prefix %q", cp.Branch, cp.BranchPrefix)
	}
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(propose("v2")), &events)
	cfg.Resume = cp
	cfg.Feedback = "again"
	cfg.Branch = "PROJ-7-fix"
	cfg.CheckpointPath = cpPath
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cp2, _ := LoadCheckpoint(cpPath)
	if cp2.Branch != "PROJ-7-fix" || cp2.BranchPrefix != "" {
		t.Errorf("checkpoint after override: branch %q prefix %q", cp2.Branch, cp2.BranchPrefix)
	}
}

func TestDefaultWorktreeDirPrefix(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "/cache")
	for branch, px := range map[string]string{"ai/fix-bug-abc123": "ai/", "PROJ-1/fix-bug-abc123": "PROJ-1/"} {
		got, err := DefaultWorktreeDir("/src/myrepo", branch, px, false)
		if err != nil || got != "/cache/zenith/worktrees/myrepo-fix-bug-abc123" {
			t.Errorf("%s: got %q %v", branch, got, err)
		}
	}
	got, _ := DefaultWorktreeDir("/src/myrepo", "feature/x", "", false)
	if got != "/cache/zenith/worktrees/myrepo-feature-x" {
		t.Errorf("given branch: got %q", got)
	}
}
