package llm

import (
	"math"
	"testing"
)

func TestParsePrice(t *testing.T) {
	p, err := ParsePrice("3, 0.3,3.75,15")
	if err != nil || p != (Price{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15}) {
		t.Errorf("four values: %+v %v", p, err)
	}
	p, err = ParsePrice("1,2")
	if err != nil || p != (Price{Input: 1, CachedInput: 1, CacheWrite: 1, Output: 2}) {
		t.Errorf("two values: %+v %v", p, err)
	}
	for _, bad := range []string{"", "1", "1,2,3", "a,b", "-1,2", "NaN,1"} {
		if _, err := ParsePrice(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestPriceCost(t *testing.T) {
	p := Price{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15}
	// 1M prompt tokens: 600k cached, 100k written, 300k uncached; 100k output.
	got := p.Cost(Usage{InputTokens: 1_000_000, CachedInputTokens: 600_000, CacheWriteTokens: 100_000, OutputTokens: 100_000})
	want := 0.3*3 + 0.6*0.3 + 0.1*3.75 + 0.1*15
	if math.Abs(got-want) > 1e-9 {
		t.Errorf("cost = %v, want %v", got, want)
	}
}

func TestRetrySetsClient(t *testing.T) {
	req := &Request{Messages: []Message{{Role: User, Text: "hi"}}}
	a := WithRetry(&flaky{n: 9, err: &APIError{Provider: "x", StatusCode: 400}}, 0, quiet)
	b := WithRetry(&flaky{}, 0, quiet)
	resp, err := (&fallback{clients: []Client{a, b}, logger: quiet}).Chat(t.Context(), req, nil)
	if err != nil || resp.Client != "flaky" {
		t.Errorf("client = %q, err = %v", resp.Client, err)
	}
}
