package llm

import "strings"

// contextRow is the largest prompt, in tokens, of a model family.
type contextRow struct {
	prefix string // of the normalised model ID, up to a non-alphanumeric or its end
	tokens int
}

// hostedContext lists closed models, whose limit is the same wherever they
// are served. The longest matching prefix wins, so a new minor version gets
// its family's value; keep the family rows at the smallest one.
//
// Where a provider caps the prompt below the advertised window (GPT-5: 272k
// of 400k), the cap is what matters here. Sources (December 2026): Anthropic's
// models overview, OpenAI's model pages, and LiteLLM's model catalogue.
var hostedContext = []contextRow{
	{"claude-3", 200_000},
	{"claude-opus-4", 200_000},
	{"claude-opus-4-6", 1_000_000},
	{"claude-opus-4-7", 1_000_000},
	{"claude-opus-4-8", 1_000_000},
	{"claude-opus-5", 1_000_000},
	{"claude-sonnet-4", 200_000},
	{"claude-sonnet-4-6", 1_000_000},
	{"claude-sonnet-5", 1_000_000},
	{"claude-haiku-4-5", 200_000},
	{"claude-haiku-5", 1_000_000},
	{"claude-fable-5", 1_000_000},
	{"claude-mythos-5", 1_000_000},

	{"gpt-4o", 128_000},
	{"gpt-4-1", 1_047_576},
	{"gpt-5", 272_000},
	{"gpt-5-chat", 128_000},
	{"gpt-5-1-chat", 128_000},
	{"gpt-5-2-chat", 128_000},
	{"gpt-5-3-chat", 128_000},
	{"gpt-5-4", 922_000},
	{"gpt-5-4-mini", 272_000},
	{"gpt-5-4-nano", 272_000},
	{"gpt-5-5", 922_000},
	{"gpt-5-6", 922_000},
	{"gpt-5-6-cyber", 272_000},
	{"gpt-6", 922_000},
	{"o1", 200_000},
	{"o1-mini", 128_000},
	{"o3", 200_000},
	{"o4-mini", 200_000},

	{"gemini-2-5", 1_048_576},
	{"gemini-2-5-computer-use", 128_000},
	{"gemini-3", 1_048_576},
	{"gemini-4", 1_048_576},

	{"grok-4-20", 1_000_000},
	{"grok-4-3", 1_000_000},
	{"grok-4-5", 500_000},
	{"grok-4-6", 500_000},
	{"grok-4-7", 500_000},
	{"grok-code-fast", 256_000},

	{"nova-micro", 128_000},
	{"nova-lite", 300_000},
	{"nova-pro", 300_000},
	{"nova-premier", 1_000_000},
	{"nova-2", 1_000_000},
}

// providerContext lists models whose limit depends on who serves them
// (mostly open weights). Its rows win over equal ones in hostedContext.
var providerContext = map[string][]contextRow{
	"azure": {
		{"gpt-4-1", 128_000}, // 1M only on some deployment types
	},
	"bedrock": {
		{"qwen3-32b", 32_768},
		{"qwen3-235b", 256_000},
		{"qwen3-coder", 256_000},
		{"qwen3-next", 256_000},
		{"qwen3-vl", 256_000},
		{"kimi-k2", 256_000},
		{"kimi-k3", 868_928},
		{"glm-4-7", 200_000},
		{"glm-5", 200_000},
		{"glm-5-3", 1_000_000},
		{"glm-5-4", 872_000},
		{"minimax-m2", 196_000},
		{"deepseek-v3-2", 156_000},
		{"v3-2", 156_000}, // deepseek.v3.2
		{"gpt-oss", 128_000},
		{"devstral-2", 256_000},
		{"mistral-large-3", 256_000},
	},
	"deepseek": {
		{"deepseek-v4", 1_000_000},
		{"deepseek-flash", 1_000_000},
	},
	"mistral": {
		{"mistral-large-2512", 262_144},
		{"mistral-large-3", 262_144},
		{"mistral-large-4", 1_048_576},
		{"mistral-large-latest", 1_048_576},
		{"mistral-medium", 262_144},
		{"magistral", 262_144},
		{"devstral", 256_000},
		{"codestral", 128_000},
	},
	"together": {
		{"kimi-k2", 262_144},
		{"kimi-k3", 1_048_576},
		{"glm-4-7", 202_752},
		{"glm-5", 202_752},
		{"glm-5-2", 1_048_575},
		{"glm-5-3", 1_048_575},
		{"qwen3-coder", 262_144},
		{"qwen3-next", 262_144},
		{"qwen3-5", 262_144},
		{"qwen3-6-plus", 1_000_000},
		{"qwen3-7", 1_000_000},
		{"qwen3-8", 1_000_000},
		{"minimax-m2", 196_608},
		{"minimax-m3", 524_288},
		{"deepseek-v4", 1_000_000},
	},
}

// ContextWindow returns the largest prompt, in tokens, a model is known to
// take. ok is false for models it doesn't know, and for providers where the
// name says nothing about the limit: a local server's is whatever it was
// started with.
func ContextWindow(cfg ModelConfig) (tokens int, ok bool) {
	provider := strings.ToLower(cfg.Provider)
	if provider == "ollama" || provider == "openai-compatible" {
		return 0, false
	}
	id := strings.ToLower(cfg.Model)
	id = id[strings.LastIndexByte(id, '/')+1:] // openrouter and together org names, ARNs
	best := 0
	for {
		// Versions are written both ways: claude-opus-4.6, claude-opus-4-6.
		norm := strings.ReplaceAll(id, ".", "-")
		for _, rows := range [][]contextRow{providerContext[provider], hostedContext} {
			for _, row := range rows {
				if len(row.prefix) > best && hasIDPrefix(norm, row.prefix) {
					best, tokens = len(row.prefix), row.tokens
				}
			}
		}
		if best > 0 {
			return tokens, true
		}
		// Bedrock: drop the region and vendor (us.anthropic.claude-...).
		var more bool
		if _, id, more = strings.Cut(id, "."); !more {
			return 0, false
		}
	}
}

// hasIDPrefix reports whether id starts with prefix and the prefix ends a
// part of it, so gpt-5-2 matches gpt-5-2-codex but not gpt-5-2025-08-07.
func hasIDPrefix(id, prefix string) bool {
	rest, ok := strings.CutPrefix(id, prefix)
	if !ok || rest == "" {
		return ok
	}
	c := rest[0]
	return (c < 'a' || c > 'z') && (c < '0' || c > '9')
}
