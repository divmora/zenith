package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

const (
	// ReportFinding is the name of the tool that records one finding.
	ReportFinding = "report_finding"
	// FinishScan is the name of the tool that ends a scan.
	FinishScan = "finish_scan"
)

// FindingInput is the report_finding tool's input.
type FindingInput struct {
	Title          string `json:"title"`
	Category       string `json:"category"`
	Severity       string `json:"severity"`
	Confidence     string `json:"confidence"`
	Path           string `json:"path"`
	StartLine      int    `json:"start_line"`
	EndLine        int    `json:"end_line"`
	Description    string `json:"description"`
	SuggestedFix   string `json:"suggested_fix"`
	HowToCheck     string `json:"how_to_check"`
	ContainsSecret bool   `json:"contains_secret"`
	// DifferentFrom lists the IDs of findings on the same lines that the
	// model says are other problems, separated by commas.
	DifferentFrom string `json:"different_from"`
}

// ReportFindingTool records one problem. record keeps it and returns the
// text for the model, or an error saying what to correct.
func ReportFindingTool(record func(FindingInput) (string, error)) Tool {
	return Tool{
		Def: llm.Tool{
			Name: ReportFinding,
			Description: "Record one confirmed problem. Call it once per problem, as soon as you have confirmed it. " +
				"zenith copies the lines you point at as evidence and tells you when the problem is already known.",
			InputSchema: schema(map[string]any{
				"title":           str("The problem in one line (at most 120 characters), specific enough to tell it from others."),
				"category":        enum("Kind of problem.", protocol.Categories()),
				"severity":        enum("Impact in this project.", protocol.Severities()),
				"confidence":      enum("How sure you are that the problem is real.", protocol.Confidences()),
				"path":            str("File path relative to the workspace root."),
				"start_line":      num("First line that shows the problem, 1-based."),
				"end_line":        num("Last line that shows the problem (inclusive). Keep the range small, at most 40 lines."),
				"description":     str("What is wrong, when it happens and what it leads to. Never include a secret value."),
				"suggested_fix":   str("How to fix it."),
				"how_to_check":    str("How to confirm the problem, or that a fix works: a test to write, a command, or steps."),
				"contains_secret": flag("true if the lines contain a password, key, token or other secret; its value is then hidden."),
				"different_from":  str("Only after zenith said the lines overlap another finding and yours is a different problem: the IDs it gave, separated by commas."),
			}, "title", "category", "severity", "confidence", "path", "start_line", "end_line", "description", "suggested_fix", "how_to_check"),
		},
		ReadOnly: true,
		Run: func(_ context.Context, _ *Env, input json.RawMessage) (string, error) {
			var in FindingInput
			if err := decode(input, &in); err != nil {
				return "", err
			}
			return record(in)
		},
	}
}

// FinishScanInput is the finish_scan tool's input.
type FinishScanInput struct {
	Summary string `json:"summary"`
}

// FinishScanTool ends a scan. The harness reads the summary.
func FinishScanTool() Tool {
	return Tool{
		Def: llm.Tool{
			Name:        FinishScan,
			Description: "End the scan. Call this exactly once, after every confirmed problem was reported with report_finding.",
			InputSchema: schema(map[string]any{
				"summary": str("Short summary (Markdown): which parts and which kinds of problem you checked, and what you did not get to. Don't repeat the findings."),
			}, "summary"),
		},
		ReadOnly: true,
		Run: func(_ context.Context, _ *Env, input json.RawMessage) (string, error) {
			var in FinishScanInput
			if err := decode(input, &in); err != nil {
				return "", err
			}
			if strings.TrimSpace(in.Summary) == "" {
				return "", errors.New("summary is required")
			}
			return "Scan finished.", nil
		},
	}
}

// Scanning returns the tools for a scan: read-only exploration, plus
// report_finding and finish_scan. Nothing here can change the workspace.
func Scanning(record func(FindingInput) (string, error)) *Set {
	return NewSet(ReadFile(), ListFiles(), Grep(), ReportFindingTool(record), FinishScanTool())
}

func enum[T ~string](desc string, values []T) map[string]any {
	names := make([]string, len(values))
	for i, v := range values {
		names[i] = string(v)
	}
	return map[string]any{"type": "string", "description": desc, "enum": names}
}
