package harness

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/divmora/zenith/internal/prompt"
	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/llm/llmtest"
	"github.com/divmora/zenith/pkg/protocol"
)

const scanSource = `package app

const adminPassword = "hunter2"

func User(id string) {
	db.Query("SELECT * FROM users WHERE id = " + id)
}
`

func scanRepo(t *testing.T) string {
	t.Helper()
	dir := repo(t)
	if err := os.WriteFile(filepath.Join(dir, "app.go"), []byte(scanSource), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, dir, "add", ".")
	gitRun(t, dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "app")
	return dir
}

func reportStep(title string, line int) llmtest.Step {
	return llmtest.Call("r", "report_finding", map[string]any{
		"title": title, "category": "security", "severity": "high", "confidence": "high", "path": "app.go",
		"start_line": line, "end_line": line, "description": "d", "suggested_fix": "f", "how_to_check": "c",
	})
}

func finishScan(summary string) llmtest.Step {
	return llmtest.Call("f", "finish_scan", map[string]any{"summary": summary})
}

func scanRun(t *testing.T, dir string, sc ScanConfig, change func(*Config), steps ...llmtest.Step) (*protocol.Result, *llmtest.Client, []protocol.Event) {
	t.Helper()
	var events []protocol.Event
	model := llmtest.New(steps...)
	cfg := config(t, dir, model, &events)
	cfg.Task = ""
	cfg.Scan = &sc
	cfg.Persona = &protocol.Persona{Name: "sentinel", Title: "Security", Instructions: "Fix ONE issue."}
	if change != nil {
		change(&cfg)
	}
	res, err := Run(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return res, model, events
}

func TestScanReportsFindingsAndChangesNothing(t *testing.T) {
	dir := scanRepo(t)
	refs := gitRun(t, dir, "for-each-ref")
	res, model, events := scanRun(t, dir, ScanConfig{}, nil,
		llmtest.Call("1", "read_file", map[string]any{"path": "app.go"}),
		llmtest.Call("2", "write_file", map[string]any{"path": "x.txt", "content": "x"}), // not offered
		reportStep("Password in the code", 3),
		reportStep("SQL injection", 6),
		finishScan("Checked app.go."),
	)
	if res.Status != protocol.StatusDone || res.Summary != "Checked app.go." || len(res.Findings) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if res.Branch != "" || res.CommitSHA != "" || res.Verified != nil || res.BaseSHA != gitRun(t, dir, "rev-parse", "HEAD") || res.Limits.MaxFindings != 20 {
		t.Errorf("result = %+v", res)
	}
	if f := res.Findings[1]; f.Path != "app.go" || f.StartLine != 6 || !strings.Contains(f.Evidence, "SELECT * FROM users") || f.Fingerprint == "" {
		t.Errorf("finding = %+v", f)
	}
	if got := gitRun(t, dir, "status", "--porcelain", "--ignored"); got != "" {
		t.Errorf("the work tree changed: %s", got)
	}
	if got := gitRun(t, dir, "for-each-ref"); got != refs {
		t.Errorf("the branches changed: %s", got)
	}
	n := 0
	for _, e := range events {
		if e.Phase != protocol.PhaseScan {
			t.Errorf("%s event in phase %q", e.Type, e.Phase)
		}
		if e.Type == protocol.EventFinding && e.Finding != nil {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d finding events", n)
	}
	data, _ := json.Marshal(res)
	if strings.Contains(string(data), "hunter2") {
		t.Errorf("the password is in the result: %s", data)
	}
	req := model.Requests()[0]
	for _, tool := range req.Tools {
		if tool.Name == "write_file" || tool.Name == "edit_file" || tool.Name == "run_command" || tool.Name == "finish" {
			t.Errorf("a scan offers %s", tool.Name)
		}
	}
	if !strings.Contains(req.System, "Your role: Security (sentinel)") || !strings.Contains(req.Messages[0].Text, "(sentinel)") {
		t.Error("the persona is missing from the prompt")
	}
}

func TestScanAgainWithKnownFindings(t *testing.T) {
	dir := scanRepo(t)
	first, _, _ := scanRun(t, dir, ScanConfig{}, nil, reportStep("SQL injection", 6), finishScan("ok"))
	again, model, _ := scanRun(t, dir, ScanConfig{Known: first.Findings}, nil,
		reportStep("User lookup can be injected", 6), finishScan("ok"))
	if again.Status != protocol.StatusDone || len(again.Findings) != 0 {
		t.Errorf("result = %+v", again)
	}
	reqs := model.Requests()
	if !strings.Contains(reqs[0].Messages[0].Text, "K1 [security] app.go:6: SQL injection") {
		t.Errorf("first message = %s", reqs[0].Messages[0].Text)
	}
	last := reqs[1].Messages[len(reqs[1].Messages)-1]
	if len(last.ToolResults) != 1 || !last.ToolResults[0].IsError || !strings.Contains(last.ToolResults[0].Content, "K1") {
		t.Errorf("tool result = %+v", last.ToolResults)
	}
}

func TestScanKeepsFindingsAtLimits(t *testing.T) {
	dir := scanRepo(t)
	res, _, _ := scanRun(t, dir, ScanConfig{MaxFindings: 1}, nil, reportStep("One", 3))
	if res.Status != protocol.StatusDone || len(res.Findings) != 1 || !strings.Contains(strings.Join(res.Warnings, "\n"), "limit of 1 findings") {
		t.Errorf("findings limit: %+v", res)
	}

	spent := reportStep("One", 3)
	spent.Response.Usage = llm.Usage{InputTokens: 1000}
	res, _, _ = scanRun(t, dir, ScanConfig{}, func(c *Config) { c.MaxTokens = 1000 }, spent)
	if res.Status != protocol.StatusBudgetExceeded || len(res.Findings) != 1 || res.Error == "" {
		t.Errorf("token limit: %+v", res)
	}
}

func TestScanDirtyCheckoutAndProse(t *testing.T) {
	dir := scanRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "new.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, _, _ := scanRun(t, dir, ScanConfig{}, nil, llmtest.Text("a"), llmtest.Text("b"), llmtest.Text("All good."))
	if res.Status != protocol.StatusDone || res.Summary != "All good." || !strings.Contains(strings.Join(res.Warnings, "\n"), "uncommitted changes") {
		t.Errorf("result = %+v", res)
	}
}

func TestScanCompactionKeepsReportedFindings(t *testing.T) {
	dir := scanRepo(t)
	big := reportStep("SQL injection", 6)
	big.Response.Message.Text = strings.Repeat("words ", 4000)
	calls := 0
	next := llmtest.Step{Reply: func(req *llm.Request) (*llm.Response, error) {
		if req.System == prompt.SummarySystem {
			return &llm.Response{Message: llm.Message{Text: "Read app.go."}}, nil
		}
		step := llmtest.Call("l", "read_file", map[string]any{"path": "app.go"})
		if calls++; calls == 6 {
			step = finishScan("ok")
		}
		return step.Response, nil
	}}
	steps := []llmtest.Step{big}
	for range 12 {
		steps = append(steps, next)
	}
	res, model, _ := scanRun(t, dir, ScanConfig{}, func(c *Config) { c.ContextTokens = 11000 }, steps...)
	reqs := model.Requests()
	last := reqs[len(reqs)-1]
	if res.Status != protocol.StatusDone || res.Compactions == 0 {
		t.Fatalf("result = %+v", res)
	}
	alternates(t, last.Messages)
	if !strings.Contains(last.Messages[0].Text, "F1 [security] app.go:6: SQL injection") {
		t.Errorf("first message after the summary = %s", last.Messages[0].Text)
	}
}
