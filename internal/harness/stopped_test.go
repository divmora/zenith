package harness

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

// Issue #57: the first unstaged edit lost the first character of its path
// in the summary, which then drew a warning about an unknown file.
func TestStoppedSummaryNamesFiles(t *testing.T) {
	dir := repo(t)
	if err := os.MkdirAll(filepath.Join(dir, "src/app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src/app/Example.php"), []byte("<?php\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "add example")

	model := llmtest.New(
		llmtest.Call("1", "run_command", map[string]any{"command": "echo '// wip' >> src/app/Example.php"}),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	cfg.MaxSteps = 1
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != protocol.StatusBudgetExceeded {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(res.Summary, "Files changed so far: src/app/Example.php.") {
		t.Errorf("summary = %q", res.Summary)
	}
	if warned(res, "the summary mentions files") {
		t.Errorf("warnings = %v", res.Warnings)
	}
}
