package harness

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

func echo(id string) llmtest.Step {
	return llmtest.Call(id, "run_command", map[string]any{"command": "echo still looking"})
}

func warned(res *protocol.Result, substr string) bool {
	for _, w := range res.Warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

// Issue #10: a fix round that never calls finish is cut off after
// MaxFixSteps model calls and counted as an attempt, so the run fails with
// exit 30 long before the step limit.
func TestFixRoundBudget(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		llmtest.Call("1", "write_file", map[string]any{"path": "a.txt", "content": "a\n"}),
		finish("Done.", true),           // step 2; round 1 starts
		echo("3"), echo("4"), echo("5"), // round 1 used up -> checked again, round 2
		echo("6"), echo("7"), echo("8"), // round 2 used up -> attempts exhausted
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.Verify = []string{"false"}
	cfg.MaxFixAttempts = 2
	cfg.MaxFixSteps = 3
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != protocol.StatusFailed || res.Status.ExitCode() != protocol.ExitFailed ||
		!strings.Contains(res.Error, "verification failed after 2 fix attempt(s): false") {
		t.Fatalf("result = %+v", res)
	}
	if res.Steps != 8 || model.Remaining() != 0 {
		t.Errorf("steps = %d, remaining = %d", res.Steps, model.Remaining())
	}
	if !warned(res, "fix round 1 used its 3 model calls") || !warned(res, "fix round 2 used its 3 model calls") {
		t.Errorf("warnings = %q", res.Warnings)
	}
	if res.Verified == nil || *res.Verified {
		t.Errorf("verified = %v", res.Verified)
	}
	alternates(t, model.Requests()[len(model.Requests())-1].Messages)
}

// Issue #12: a --verify check is required: failing before the change
// doesn't make it pre-existing, so the run can't end "done".
func TestRequiredCheckNotPreExisting(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		llmtest.Call("1", "write_file", map[string]any{"path": "a.txt", "content": "a\n"}),
		finish("All tests pass.", true),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.Verify = []string{"false"}
	cfg.MaxFixAttempts = -1
	res, _ := Run(context.Background(), cfg)
	if res.Status != protocol.StatusFailed || res.Checks[1].PreExisting || !res.Checks[1].Required {
		t.Fatalf("result = %+v", res)
	}
}

// Issue #12: a required check that can't run fails the run at once; the
// agent gets no fix rounds for a missing tool.
func TestRequiredCheckUnavailable(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		llmtest.Call("1", "write_file", map[string]any{"path": "a.txt", "content": "a\n"}),
		finish("Done.", true),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.Verify = []string{"no-such-tool-xyz --check"}
	res, _ := Run(context.Background(), cfg)
	if res.Status != protocol.StatusFailed || !strings.Contains(res.Error, "required check could not run") || model.Remaining() != 0 {
		t.Fatalf("result = %+v", res)
	}
	if !warned(res, "cannot run here") {
		t.Errorf("no baseline warning: %q", res.Warnings)
	}
}

// Issue #11: a run that stops on a budget still gets its work checked, a
// summary, and an UNVERIFIED note in the commit.
func TestStoppedRunIsCheckedAndMarked(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(
		llmtest.Call("1", "write_file", map[string]any{"path": "broken.txt", "content": "half\n"}),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.Verify = []string{"test ! -f broken.txt"}
	cfg.MaxSteps = 1
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != protocol.StatusBudgetExceeded || res.CommitSHA == "" {
		t.Fatalf("result = %+v", res)
	}
	if len(res.Checks) != 2 || res.Checks[1].Stage != protocol.CheckFinal || res.Checks[1].Passed || res.Verified == nil || *res.Verified {
		t.Errorf("checks = %+v verified = %v", res.Checks, res.Verified)
	}
	if !strings.HasPrefix(res.Summary, "Stopped before finishing: step limit reached") || !strings.Contains(res.Summary, "broken.txt") {
		t.Errorf("summary = %q", res.Summary)
	}
	body := gitRun(t, dir, "log", "-1", "--format=%B", res.CommitSHA)
	if !strings.Contains(body, "UNVERIFIED") || !strings.Contains(body, "Stopped before finishing") {
		t.Errorf("commit message:\n%s", body)
	}
}

// Issue #16: artefacts stay out of the commit, credentials in added lines
// are reported, and files changed by commands are listed.
func TestCommitArtefactsAndSecrets(t *testing.T) {
	dir := repo(t)
	key := "AKIA" + "ABCDEFGHIJKLMNOP"
	model := llmtest.New(
		llmtest.Call("1", "run_command", map[string]any{"command": "mkdir -p pkg/__pycache__ node_modules/x && echo b > pkg/__pycache__/m.pyc && echo j > node_modules/x/i.js && echo gen > gen.txt"}),
		llmtest.Call("2", "write_file", map[string]any{"path": "debug-env.txt", "content": "AWS_ACCESS_KEY_ID=" + key + "\n"}),
		finish("Wrote the env dump.", true),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Files, ",") != "debug-env.txt,gen.txt" {
		t.Errorf("files = %q (artefacts committed?)", res.Files)
	}
	if len(res.SecretFindings) != 1 || res.SecretFindings[0].Path != "debug-env.txt" || res.SecretFindings[0].Line != 1 {
		t.Errorf("secret findings = %+v", res.SecretFindings)
	}
	if strings.Join(res.FilesByCommands, ",") != "gen.txt" {
		t.Errorf("files by commands = %q", res.FilesByCommands)
	}
	if body := gitRun(t, dir, "log", "-1", "--format=%B", res.CommitSHA); !strings.Contains(body, "WARNING: 1 added line(s) look like credentials") {
		t.Errorf("commit message:\n%s", body)
	}
	// Issue #17: the key never reaches the events or the result's text.
	data, _ := json.Marshal(events)
	if strings.Contains(string(data), key) {
		t.Error("events contain the key")
	}
}

// Issue #17: a token learned from one tool output is redacted later in
// commands and the summary, even without a secret-looking name.
func TestRedactsLearnedValues(t *testing.T) {
	dir := repo(t)
	tok := "r9Fq2LmZx81KpQwe7Tn4Abc"
	if err := os.WriteFile(filepath.Join(dir, "cfg.php"), []byte("<?php\n$apiToken = '"+tok+"';\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "cfg")
	model := llmtest.New(
		llmtest.Call("1", "read_file", map[string]any{"path": "cfg.php"}),
		llmtest.Call("2", "run_command", map[string]any{"command": "sed -i 's/" + tok + "/x/' cfg.php"}),
		finish("Removed "+tok+" from cfg.php.", true),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	res, _ := Run(context.Background(), cfg)
	data, _ := json.Marshal(events)
	rdata, _ := json.Marshal(res)
	if strings.Contains(string(data), tok) || strings.Contains(string(rdata), tok) {
		t.Errorf("token not redacted:\nresult: %s", rdata)
	}
	if len(res.Commands) != 1 || !strings.Contains(res.Commands[0], "[REDACTED]") {
		t.Errorf("commands = %q", res.Commands)
	}

	// With NoRedact, everything is kept verbatim.
	gitRun(t, dir, "reset", "-q", "--hard")
	model = llmtest.New(llmtest.Call("1", "read_file", map[string]any{"path": "cfg.php"}), finish("ok", true))
	events = nil
	cfg = config(t, dir, model, &events)
	cfg.NoVerify, cfg.NoRedact = true, true
	_, _ = Run(context.Background(), cfg)
	data, _ = json.Marshal(events)
	if !strings.Contains(string(data), tok) {
		t.Error("NoRedact still redacted")
	}
}

// Issue #19: the checkout goes back to its branch, a branch with no commit
// is deleted, and summary paths that don't exist are flagged.
func TestCheckoutRestoredAndEmptyBranchDropped(t *testing.T) {
	dir := repo(t)
	model := llmtest.New(finish("Nothing to change.", true))
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if res.CommitSHA != "" || res.Branch != "" {
		t.Errorf("result = %+v", res)
	}
	if head := gitRun(t, dir, "rev-parse", "--abbrev-ref", "HEAD"); head != "main" {
		t.Errorf("HEAD = %s", head)
	}
	if b := gitRun(t, dir, "branch", "--list", "zenith/*"); b != "" {
		t.Errorf("empty branch left: %s", b)
	}

	model = llmtest.New(
		llmtest.Call("1", "write_file", map[string]any{"path": "svc/strutil.go", "content": "package strutil\n"}),
		finish("Added api/internal/strutil.go and svc/strutil.go; see https://example.com/a/b.html and README.md.", true),
	)
	events = nil
	cfg = config(t, dir, model, &events)
	cfg.NoVerify = true
	res, _ = Run(context.Background(), cfg)
	if !warned(res, "mentions files that are not in the change or the repository: api/internal/strutil.go") || warned(res, "example.com") {
		t.Errorf("warnings = %q", res.Warnings)
	}
}

// Issue #42: files zenith was given (check scripts, the persona file) may be
// named in the summary even though they are outside the repository.
func TestSummaryMentionsGivenFiles(t *testing.T) {
	const flagged = "mentions files that are not in the change or the repository"
	outside := t.TempDir()
	script := filepath.Join(outside, "checks", "verify.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, summary, want string
		relative, worktree  bool
	}{
		{name: "last parts", summary: "Fixed it; checks/verify.sh passes."},
		{name: "full path", summary: "Fixed it; " + script + " passes."},
		{name: "relative", summary: "Fixed it; checks/verify.sh passes.", relative: true},
		{name: "relative as given", summary: "Fixed it; ../checks/verify.sh passes.", relative: true},
		{name: "worktree", summary: "Fixed it; checks/verify.sh passes.", worktree: true},
		{name: "persona file", summary: "Followed team/personas/fixer.md."},
		{name: "dot paths in the change", summary: "Changed ./svc/a.txt and .github/ci.yml."},
		{name: "same name elsewhere", summary: "Ran checks/verify.sh and other/verify.sh.", want: flagged + ": other/verify.sh"},
		{name: "longer path", summary: "Ran api/checks/verify.sh.", want: flagged + ": api/checks/verify.sh"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := repo(t)
			model := llmtest.New(
				llmtest.Call("1", "write_file", map[string]any{"path": "svc/a.txt", "content": "a\n"}),
				llmtest.Call("2", "write_file", map[string]any{"path": ".github/ci.yml", "content": "a: 1\n"}),
				finish(c.summary, true),
			)
			var events []protocol.Event
			cfg := config(t, dir, model, &events)
			cfg.Verify = []string{"sh " + script}
			if c.relative {
				rel, err := filepath.Rel(cfg.ToolEnv.WS.Root, script)
				if err != nil {
					t.Fatal(err)
				}
				cfg.Verify = []string{rel}
			}
			if c.worktree {
				cfg.Worktree = true
				cfg.WorktreeDir = filepath.Join(t.TempDir(), "wt")
			}
			cfg.PersonaFile = "/etc/team/personas/fixer.md"
			res, err := Run(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != protocol.StatusDone || res.CommitSHA == "" {
				t.Fatalf("result = %+v", res)
			}
			if c.want == "" && warned(res, flagged) || c.want != "" && !slices.ContainsFunc(res.Warnings, func(w string) bool { return strings.HasSuffix(w, c.want) }) {
				t.Errorf("warnings = %q, want %q", res.Warnings, c.want)
			}
		})
	}
}

// Issue #14: changed files in a language with no toolchain are reported.
func TestUncoveredFiles(t *testing.T) {
	for _, b := range []string{"elixir", "mix"} {
		if _, err := exec.LookPath(b); err == nil {
			t.Skip("elixir is installed here")
		}
	}
	dir := repo(t)
	model := llmtest.New(
		llmtest.Call("1", "write_file", map[string]any{"path": "lib/app.ex", "content": "defmodule App do\nend\n"}),
		finish("Added App.", true),
	)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	res, _ := Run(context.Background(), cfg)
	if strings.Join(res.UncoveredFiles, ",") != "lib/app.ex" || !warned(res, "no toolchain here (Elixir)") {
		t.Errorf("uncovered = %q warnings = %q", res.UncoveredFiles, res.Warnings)
	}
	if !strings.Contains(model.Requests()[0].System, "Not found:") {
		t.Error("the system prompt doesn't list missing toolchains")
	}
}

// Issue #18: when the provider reports no caching on large prompts, old
// tool outputs are trimmed on every call, and zenith warns once.
func TestNoCacheTrimsEarly(t *testing.T) {
	dir := repo(t)
	big := strings.Repeat("x", 2000)
	step := func(id string) llmtest.Step {
		return llmtest.Step{Response: &llm.Response{
			Message: llm.Message{ToolCalls: []llm.ToolCall{{ID: id, Name: "run_command", Input: []byte(`{"command":"printf '` + big + `'"}`)}}},
			Usage:   llm.Usage{InputTokens: 9000, OutputTokens: 10},
		}}
	}
	var steps []llmtest.Step
	for i := 0; i < 12; i++ {
		steps = append(steps, step(string(rune('a'+i))))
	}
	steps = append(steps, finish("done", true))
	model := llmtest.New(steps...)
	var events []protocol.Event
	cfg := config(t, dir, model, &events)
	cfg.NoVerify = true
	res, _ := Run(context.Background(), cfg)
	n := 0
	for _, w := range res.Warnings {
		if strings.Contains(w, "no prompt caching") {
			n++
		}
	}
	if n != 1 || res.Compactions == 0 {
		t.Errorf("warnings = %q compactions = %d", res.Warnings, res.Compactions)
	}
	last := model.Requests()[len(model.Requests())-1]
	alternates(t, last.Messages)
	if strings.Count(chatText(last.Messages), big) > keepRecent {
		t.Error("old outputs were not trimmed")
	}
}

func chatText(msgs []llm.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		for _, r := range m.ToolResults {
			b.WriteString(r.Content)
		}
	}
	return b.String()
}
