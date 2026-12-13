package llm

import (
	"fmt"
	"strconv"
	"strings"
)

// Price is what a model charges per 1M tokens, in one currency. Prices
// vary by provider, region and contract and change often, so zenith ships
// none: callers supply their own.
type Price struct {
	Input       float64 `json:"input"`        // uncached prompt tokens
	CachedInput float64 `json:"cached_input"` // prompt tokens read from a cache
	CacheWrite  float64 `json:"cache_write"`  // prompt tokens written to a cache
	Output      float64 `json:"output"`
}

// ParsePrice parses "INPUT,OUTPUT" or "INPUT,CACHED_INPUT,CACHE_WRITE,OUTPUT"
// (per 1M tokens). With two values, cached reads and cache writes are
// charged at the input price.
func ParsePrice(s string) (Price, error) {
	parts := strings.Split(s, ",")
	if len(parts) != 2 && len(parts) != 4 {
		return Price{}, fmt.Errorf("price %q: want INPUT,OUTPUT or INPUT,CACHED_INPUT,CACHE_WRITE,OUTPUT per 1M tokens", s)
	}
	vals := make([]float64, len(parts))
	for i, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || v < 0 || v != v || v > 1e9 {
			return Price{}, fmt.Errorf("price %q: %q is not a non-negative number", s, strings.TrimSpace(p))
		}
		vals[i] = v
	}
	if len(vals) == 2 {
		return Price{Input: vals[0], CachedInput: vals[0], CacheWrite: vals[0], Output: vals[1]}, nil
	}
	return Price{Input: vals[0], CachedInput: vals[1], CacheWrite: vals[2], Output: vals[3]}, nil
}

// Cost is what u costs at this price. InputTokens includes cache reads
// and writes, which are charged at their own rates.
func (p Price) Cost(u Usage) float64 {
	uncached := max(u.InputTokens-u.CachedInputTokens-u.CacheWriteTokens, 0)
	return (float64(uncached)*p.Input + float64(u.CachedInputTokens)*p.CachedInput +
		float64(u.CacheWriteTokens)*p.CacheWrite + float64(u.OutputTokens)*p.Output) / 1e6
}
