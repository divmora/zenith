package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

func TestScanCommand(t *testing.T) {
	dir := gitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n\nvar x = eval(input)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "a"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	steps := []llmtest.Step{
		llmtest.Call("1", "report_finding", map[string]any{
			"title": "Input is evaluated", "category": "security", "severity": "critical", "confidence": "high", "path": "a.go",
			"start_line": 3, "end_line": 3, "description": "d", "suggested_fix": "f", "how_to_check": "c"}),
		llmtest.Call("2", "finish_scan", map[string]any{"summary": "Checked a.go."}),
	}
	resultPath := filepath.Join(t.TempDir(), "result.json")
	scan := func(extra ...string) (protocol.Result, string) {
		t.Helper()
		script(steps...)
		var stdout, stderr bytes.Buffer
		args := append([]string{"scan", "--persona", "sentinel", "--workspace", dir, "--model", "fake:m"}, extra...)
		if code := run(args, &stdout, &stderr); code != protocol.ExitDone {
			t.Fatalf("exit %d\n%s", code, stderr.String())
		}
		data := stdout.Bytes()
		if len(data) == 0 {
			data, _ = os.ReadFile(resultPath)
		}
		var res protocol.Result
		if err := json.Unmarshal(data, &res); err != nil {
			t.Fatalf("result: %v\n%s", err, data)
		}
		return res, stderr.String()
	}

	res, progress := scan("--result", resultPath)
	if len(res.Findings) != 1 || res.Persona != "sentinel" {
		t.Errorf("result = %+v", res)
	}
	for _, want := range []string{"! critical (security, high confidence) a.go:3: Input is evaluated", "1 new finding(s)"} {
		if !strings.Contains(progress, want) {
			t.Errorf("progress is missing %q:\n%s", want, progress)
		}
	}
	if strings.Contains(progress, "branch ") {
		t.Errorf("a scan has no branch:\n%s", progress)
	}
	// The result of one scan is the known list of the next.
	if res, _ := scan("--known", resultPath); len(res.Findings) != 0 {
		t.Errorf("reported again: %+v", res.Findings)
	}
}

func TestScanUsageErrors(t *testing.T) {
	dir := gitRepo(t)
	bad := filepath.Join(t.TempDir(), "known.json")
	if err := os.WriteFile(bad, []byte("nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"persona":      {"--persona", "jarvis"},
		"known":        {"--known", bad},
		"missing file": {"--known", bad + ".x"},
		"max":          {"--max-findings", "0"},
		"run flag":     {"--branch", "x"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(append([]string{"scan", "--workspace", dir, "--model", "fake:m"}, args...), &stdout, &stderr); code != protocol.ExitUsage {
			t.Errorf("%s: exit %d", name, code)
		}
	}
}
