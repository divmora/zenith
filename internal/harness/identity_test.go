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

func writeCalc() llmtest.Step {
	return llmtest.Call("w", "write_file", map[string]any{"path": "calc.go", "content": "package calc\n"})
}

func TestCommitIdentity(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(writeCalc(), finish("Done.", true)), &events)
	cfg.CommitName, cfg.CommitEmail = "Svc Bot", "svc@example.com"
	cfg.CommitterName, cfg.CommitterEmail = "CI", "ci@example.com"
	cfg.CoAuthors = []string{"Zenith <zenith@noreply.divmora.com>"}
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := gitRun(t, dir, "log", "-1", "--format=%an <%ae>|%cn <%ce>", res.Branch)
	if got != "Svc Bot <svc@example.com>|CI <ci@example.com>" {
		t.Errorf("identity = %q", got)
	}
	trailers := gitRun(t, dir, "log", "-1", "--format=%(trailers:key=Co-authored-by,valueonly)", res.Branch)
	if trailers != "Zenith <zenith@noreply.divmora.com>" {
		t.Errorf("co-author trailers = %q", trailers)
	}
}

func TestCommitterDefaultsToAuthor(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(writeCalc(), finish("Done.", true)), &events)
	cfg.CommitName, cfg.CommitEmail = "Svc Bot", "svc@example.com"
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, dir, "log", "-1", "--format=%an <%ae>|%cn <%ce>", res.Branch); got != "Svc Bot <svc@example.com>|Svc Bot <svc@example.com>" {
		t.Errorf("identity = %q", got)
	}
}

func TestInvalidCommitIdentity(t *testing.T) {
	for _, mod := range []func(*Config){
		func(c *Config) { c.CommitEmail = "a@b>\nx" },
		func(c *Config) { c.CommitterName = "x <y>" },
		func(c *Config) { c.CoAuthors = []string{"no email"} },
		func(c *Config) { c.CoAuthors = []string{"A <a@b>\nSigned-off-by: B <b@b>"} },
	} {
		var events []protocol.Event
		cfg := config(t, repo(t), llmtest.New(), &events)
		mod(&cfg)
		if _, err := Run(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "invalid") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestCommitIdentityCarriedThroughCheckpoint(t *testing.T) {
	dir := repo(t)
	var events []protocol.Event
	cfg := config(t, dir, llmtest.New(propose("Add calc.go")), &events)
	cfg.PlanFirst = true
	cfg.CheckpointPath = filepath.Join(t.TempDir(), "cp.json")
	cfg.CommitName, cfg.CommitEmail = "Svc Bot", "svc@example.com"
	cfg.CoAuthors = []string{"Zenith <zenith@noreply.divmora.com>"}
	if _, err := Run(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	cp, err := LoadCheckpoint(cfg.CheckpointPath)
	if err != nil {
		t.Fatal(err)
	}
	want := protocol.CommitIdentity{AuthorName: "Svc Bot", AuthorEmail: "svc@example.com",
		CommitterName: "Svc Bot", CommitterEmail: "svc@example.com", CoAuthors: cfg.CoAuthors}
	if id := cp.Identity; id == nil || id.AuthorName != want.AuthorName || id.CommitterEmail != want.CommitterEmail ||
		len(id.CoAuthors) != 1 || id.CoAuthors[0] != want.CoAuthors[0] {
		t.Fatalf("checkpoint identity = %+v", cp.Identity)
	}

	// Resume in a fresh clone without passing an identity: the checkpoint's is used.
	clone := filepath.Join(t.TempDir(), "clone")
	gitRun(t, dir, "clone", "-q", dir, clone)
	ws, err := policy.NewWorkspace(clone)
	if err != nil {
		t.Fatal(err)
	}
	rcfg := config(t, clone, llmtest.New(writeCalc(), finish("Done.", true)), &events)
	rcfg.ToolEnv = tools.DefaultEnv(ws, policy.CommandEnv(nil))
	rcfg.Resume, rcfg.Approve = cp, true
	res, err := Run(context.Background(), rcfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := gitRun(t, clone, "log", "-1", "--format=%an <%ae>|%cn <%ce>|%(trailers:key=Co-authored-by,valueonly,separator=;)", res.Branch); got != "Svc Bot <svc@example.com>|Svc Bot <svc@example.com>|Zenith <zenith@noreply.divmora.com>" {
		t.Errorf("resumed identity = %q", got)
	}
}
