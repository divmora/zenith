package harness

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/internal/policy"
	"github.com/divmora/zenith/internal/tools"
	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

func finishWithSubject(summary, subject string) llmtest.Step {
	return llmtest.Call("f", "finish", map[string]any{"summary": summary, "success": true, "commit_subject": subject})
}

func ptr(s string) *string { return &s }

func TestCommitSubject(t *testing.T) {
	const task = "Find the most worthwhile performance problem in this repository and fix it"
	for _, tc := range []struct {
		name, persona, agent, summary string
		status                        protocol.Status
		prefix                        *string
		want                          string
	}{
		{"agent subject, no prefix", "bolt", "perf: cache parsed templates", "Cached them.", protocol.StatusDone, nil,
			"perf: cache parsed templates"},
		{"conventional summary line", "bolt", "", "fix(api): reject empty names\n\nDetails.", protocol.StatusDone, nil,
			"fix(api): reject empty names"},
		{"plain summary falls back to task", "bolt", "", "I cached the templates.", protocol.StatusDone, nil,
			"zenith(bolt): Find the most worthwhile performance problem in this..."},
		{"no persona", "", "", "", protocol.StatusDone, nil,
			"zenith: Find the most worthwhile performance problem in this..."},
		{"incomplete fallback", "bolt", "", "", protocol.StatusBudgetExceeded, nil,
			"zenith(bolt) (incomplete): Find the most worthwhile performance problem in this..."},
		{"incomplete agent subject", "", "fix: x", "", protocol.StatusFailed, nil,
			"(incomplete) fix: x"},
		{"custom prefix", "bolt", "perf: x", "", protocol.StatusDone, ptr("[ai]"),
			"[ai] perf: x"},
		{"custom prefix on fallback", "bolt", "", "", protocol.StatusDone, ptr("ai: "),
			"ai: Find the most worthwhile performance problem in this..."},
		{"empty prefix on fallback", "bolt", "", "", protocol.StatusDone, ptr(""),
			"Find the most worthwhile performance problem in this..."},
		{"invalid agent subject ignored", "", "two\nlines", "", protocol.StatusDone, ptr(""),
			"Find the most worthwhile performance problem in this..."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := commitSubject(task, tc.persona, tc.agent, tc.summary, tc.status, tc.prefix); got != tc.want {
				t.Errorf("subject = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTruncateSubject(t *testing.T) {
	if got := truncateSubject("short", 64); got != "short" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("é", 70)
	if got := truncateSubject(long, 64); len([]rune(got)) != 64 || !strings.HasSuffix(got, "...") {
		t.Errorf("rune-safe cut = %q", got)
	}
}

func TestRunUsesAgentCommitSubject(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(writeCalc(), finishWithSubject("Added calc.", "feat(calc): add the calc package")), &events)
	cfg.Persona = &protocol.Persona{Name: "bolt"}
	cfg.CoAuthors = []string{"A <a@example.com>"}
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	msg := gitRun(t, dir, "log", "-1", "--format=%B", res.Branch)
	if !strings.HasPrefix(msg, "feat(calc): add the calc package\n\nAdded calc.") {
		t.Errorf("commit message:\n%s", msg)
	}
	trailers := gitRun(t, dir, "log", "-1", "--format=%(trailers:only,unfold)", res.Branch)
	if trailers != "Generated-by: zenith\nZenith-Persona: bolt\nCo-authored-by: A <a@example.com>" {
		t.Errorf("trailers = %q", trailers)
	}
	var committed string
	for _, e := range events {
		if e.Type == protocol.EventCommitted {
			committed = e.Commit.Message
		}
	}
	if committed != "feat(calc): add the calc package" {
		t.Errorf("committed event message = %q", committed)
	}
}

func TestFinishRejectsBadCommitSubject(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	model := llmtest.New(writeCalc(),
		finishWithSubject("Done.", strings.Repeat("x", tools.MaxCommitSubject+1)),
		finishWithSubject("Done.", "feat: add calc"))
	res, err := Run(context.Background(), config(t, dir, model, &events))
	if err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, dir, "log", "-1", "--format=%s", res.Branch); got != "feat: add calc" {
		t.Errorf("subject = %q", got)
	}
}

func TestInvalidCommitPrefix(t *testing.T) {
	var events []protocol.Event
	cfg := config(t, repo(t), llmtest.New(), &events)
	cfg.CommitPrefix = ptr("a\nb")
	if _, err := Run(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "invalid commit prefix") {
		t.Errorf("err = %v", err)
	}
}

func TestCommitPrefixCarriedThroughCheckpoint(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(propose("Add calc.go")), &events)
	cfg.PlanFirst = true
	cfg.CheckpointPath = filepath.Join(t.TempDir(), "cp.json")
	cfg.CommitPrefix = ptr("")
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cp, err := LoadCheckpoint(cfg.CheckpointPath)
	if err != nil {
		t.Fatal(err)
	}
	if cp.CommitPrefix == nil || *cp.CommitPrefix != "" {
		t.Fatalf("checkpoint commit prefix = %v", cp.CommitPrefix)
	}
	ws, err := policy.NewWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	rcfg := config(t, dir, llmtest.New(writeCalc(), finish("Done.", true)), &events)
	rcfg.ToolEnv = tools.DefaultEnv(ws, policy.CommandEnv(nil))
	rcfg.Resume, rcfg.Approve = cp, true
	res, err := Run(context.Background(), rcfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, dir, "log", "-1", "--format=%s", res.Branch); got != "Add a calc package" {
		t.Errorf("resumed subject = %q", got)
	}
}
