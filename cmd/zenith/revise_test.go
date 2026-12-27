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

func TestReviseCommand(t *testing.T) {
	dir := gitRepo(t)
	if out, err := exec.Command("git", "-C", dir, "branch", "ai/pr").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	tmp := t.TempDir()
	comments, result := filepath.Join(tmp, "comments.json"), filepath.Join(tmp, "result.json")
	if err := os.WriteFile(comments, []byte(`[{"id":5,"body":"Add hello.txt"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	script(
		llmtest.Call("1", "write_file", map[string]any{"path": "hello.txt", "content": "hi\n"}),
		llmtest.Call("2", "finish", map[string]any{"summary": "Added it.", "success": true,
			"comments": []map[string]any{{"id": "5", "outcome": "changed", "note": "Added hello.txt."}}}),
	)
	var stdout, stderr bytes.Buffer
	code := run([]string{"revise", "--workspace", dir, "--branch", "ai/pr", "--model", "fake:m", "--no-review", "--comments", comments, "--result", result}, &stdout, &stderr)
	if code != protocol.ExitDone {
		t.Fatalf("exit %d\n%s", code, stderr.String())
	}
	data, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	var res protocol.Result
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Revision || res.Branch != "ai/pr" || res.CommitSHA == "" || len(res.Comments) != 1 || res.Comments[0].Outcome != protocol.CommentChanged {
		t.Errorf("result = %s", data)
	}
	for _, want := range []string{"5: changed (Added hello.txt.)", "The new commit is on branch ai/pr", "To update the pull request"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("progress lacks %q:\n%s", want, stderr.String())
		}
	}
}

func TestReviseUsageErrors(t *testing.T) {
	dir := gitRepo(t)
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`[{"id":1}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	for want, args := range map[string][]string{
		"--branch is required": {"--task", "x"},
		"nothing to do":        {"--branch", "b"},
		"has no body":          {"--branch", "b", "--comments", bad},
		"--ci-log":             {"--branch", "b", "--ci-log", bad + ".missing"},
		"fetch it first":       {"--branch", "b", "--task", "x"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"revise", "--workspace", dir, "--model", "fake:m"}, args...), &stdout, &stderr)
		if code != protocol.ExitUsage || !strings.Contains(stderr.String(), want) {
			t.Errorf("%v: exit %d, %s", args, code, stderr.String())
		}
	}
}
