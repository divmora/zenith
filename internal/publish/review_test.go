package publish

import (
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/protocol"
)

func TestBodyShowsTheReview(t *testing.T) {
	res := &protocol.Result{Status: protocol.StatusDone, Task: "t", Model: "m",
		Usage: protocol.Usage{InputTokens: 100, Review: &protocol.Usage{InputTokens: 40}},
		Review: &protocol.Review{Status: protocol.ReviewCompleted, Model: "rev:m", Remarks: []protocol.ReviewRemark{
			{ID: "R1", Kind: protocol.RemarkBug, Severity: protocol.SeverityHigh, Title: "Fixed one", Detail: "d", Resolved: true},
			{ID: "R2", Kind: protocol.RemarkUnsupportedClaim, Severity: protocol.SeverityMedium, Title: "Open one", Detail: "ask @someone", Path: "a.go", Line: 3},
		}}}
	body := Body(res, "main", 60000)
	for _, want := range []string{"## Review by Zenith", "**Open one** (unsupported claim, medium) in `a.go:3`: ask ", "Resolved remarks (1)", "- Fixed one", "Tokens: 100 (review: 40)"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
	if strings.Contains(body, "ask @someone") {
		t.Error("a mention in a remark was not neutralised")
	}
	res.Review = &protocol.Review{Status: protocol.ReviewIncomplete, Error: "token limit"}
	if body := Body(res, "main", 60000); !strings.Contains(body, "was not completed: token limit") {
		t.Errorf("body:\n%s", body)
	}
	res.Review = nil
	if strings.Contains(Body(res, "main", 60000), "Review by Zenith") {
		t.Error("review section without a review")
	}
}
