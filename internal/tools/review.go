package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// SubmitReview is the name of the tool that ends a review.
const SubmitReview = "submit_review"

// Answers for ReviewInput.PerformanceClaim.
const (
	ClaimNone        = "none"
	ClaimMeasured    = "measured"
	ClaimNotMeasured = "not_measured"
)

var performanceClaims = []string{ClaimNone, ClaimMeasured, ClaimNotMeasured}

// Answers for ReviewInput.TradeOff.
const (
	TradeOffNone        = "none"
	TradeOffReported    = "reported"
	TradeOffNotReported = "not_reported"
)

var tradeOffs = []string{TradeOffNone, TradeOffReported, TradeOffNotReported}

const (
	maxRemarks     = 20
	maxRemarkTitle = 200
)

// ReviewInput is the submit_review tool's input.
type ReviewInput struct {
	Remarks          []RemarkInput `json:"remarks"`
	Resolved         []string      `json:"resolved"`
	PerformanceClaim string        `json:"performance_claim"`
	TradeOff         string        `json:"trade_off"`
}

// RemarkInput is one remark of a review.
type RemarkInput struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
}

// SubmitReviewTool ends a review. record keeps a valid review, or returns
// an error saying what to correct.
func SubmitReviewTool(record func(ReviewInput) error) Tool {
	remark := schema(map[string]any{
		"kind": enum("bug; behaviour_change (something the task did not ask for, or a debatable reading of it that alters existing behaviour); unsupported_claim (the summary says what the run doesn't show); "+
			"check_gap (checks skipped or not covering the change); or other (such as a cost that the summary leaves out).", protocol.RemarkKinds()),
		"severity": enum("Real impact. Everything above low sends the change back to the agent, so use low for what the agent can't or needn't fix.", protocol.Severities()),
		"title":    str(fmt.Sprintf("The problem in one line (at most %d characters).", maxRemarkTitle)),
		"detail":   str("What is wrong, when it matters, and what would settle it. For a claim, quote it."),
		"path":     str("File the remark is about, relative to the workspace root. Leave out when it isn't about a place in the code."),
		"line":     num("Line in that file, as it is now, 1-based."),
	}, "kind", "severity", "title", "detail")
	return Tool{
		Def: llm.Tool{
			Name:        SubmitReview,
			Description: "Submit your review and end it. Call this exactly once. An empty list of remarks means the change is fine.",
			InputSchema: schema(map[string]any{
				"remarks":  map[string]any{"type": "array", "description": fmt.Sprintf("New remarks, most important first (at most %d).", maxRemarks), "items": remark},
				"resolved": map[string]any{"type": "array", "description": "IDs of earlier remarks that are settled now, such as R1.", "items": map[string]any{"type": "string"}},
				"performance_claim": enum("Does the summary or commit subject claim better performance (speed, memory, cost)? none; measured, when a command or check in this run measured it; "+
					"not_measured otherwise, which needs a remark of kind unsupported_claim.", performanceClaims),
				"trade_off": enum("Does the output of the commands and checks show that the change makes something notably worse (memory, speed on other inputs, size)? none; reported, when the summary says so; "+
					"not_reported otherwise, which needs a remark of kind other with the numbers.", tradeOffs),
			}, "remarks", "performance_claim", "trade_off"),
		},
		ReadOnly: true,
		Run: func(_ context.Context, _ *Env, input json.RawMessage) (string, error) {
			var in ReviewInput
			if err := decode(input, &in); err != nil {
				return "", err
			}
			if err := in.validate(); err != nil {
				return "", err
			}
			if err := record(in); err != nil {
				return "", err
			}
			return "Review submitted.", nil
		},
	}
}

func (in ReviewInput) validate() error {
	if !slices.Contains(performanceClaims, in.PerformanceClaim) {
		return fmt.Errorf("performance_claim must be one of %s", strings.Join(performanceClaims, ", "))
	}
	if !slices.Contains(tradeOffs, in.TradeOff) {
		return fmt.Errorf("trade_off must be one of %s", strings.Join(tradeOffs, ", "))
	}
	if len(in.Remarks) > maxRemarks {
		return fmt.Errorf("%d remarks are too many; keep the %d most important", len(in.Remarks), maxRemarks)
	}
	for i, m := range in.Remarks {
		var problem string
		switch {
		case !slices.Contains(protocol.RemarkKinds(), protocol.RemarkKind(m.Kind)):
			problem = fmt.Sprintf("unknown kind %q", m.Kind)
		case !slices.Contains(protocol.Severities(), protocol.Severity(m.Severity)):
			problem = fmt.Sprintf("unknown severity %q", m.Severity)
		case strings.TrimSpace(m.Title) == "" || strings.TrimSpace(m.Detail) == "":
			problem = "title and detail are required"
		case strings.ContainsAny(strings.TrimSpace(m.Title), "\r\n") || utf8.RuneCountInString(m.Title) > maxRemarkTitle:
			problem = fmt.Sprintf("the title must be one line of at most %d characters", maxRemarkTitle)
		case m.Line < 0:
			problem = "line must not be negative"
		}
		if problem != "" {
			return fmt.Errorf("remark %d: %s", i+1, problem)
		}
	}
	return nil
}

// Reviewing returns the tools for a review: read-only exploration plus
// submit_review. Nothing here can change the workspace.
func Reviewing(record func(ReviewInput) error) *Set {
	return NewSet(ReadFile(), ListFiles(), Grep(), SubmitReviewTool(record))
}
