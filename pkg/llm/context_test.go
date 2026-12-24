package llm

import "testing"

func TestContextWindow(t *testing.T) {
	for spec, want := range map[string]int{
		"anthropic:claude-opus-5-6":                            1_000_000,
		"anthropic:claude-opus-4-5-20251101":                   200_000,
		"anthropic:claude-sonnet-4-20250514":                   200_000,
		"anthropic:claude-haiku-4-5":                           200_000,
		"anthropic:claude-haiku-5-5":                           1_000_000,
		"bedrock:global.anthropic.claude-sonnet-5-6":           1_000_000,
		"bedrock:us.anthropic.claude-opus-4-6-v1":              1_000_000,
		"bedrock:eu.anthropic.claude-sonnet-4-5-20250929-v1:0": 200_000,
		"bedrock:qwen.qwen3-coder-next":                        256_000,
		"bedrock:qwen.qwen3-32b-v1:0":                          32_768,
		"bedrock:us.moonshotai.kimi-k3.1":                      868_928,
		"bedrock:zai.glm-5":                                    200_000,
		"bedrock:zai.glm-5.4":                                  872_000,
		"bedrock:deepseek.v3.2":                                156_000,
		"bedrock:openai.gpt-oss-120b-1:0":                      128_000,
		"bedrock:amazon.nova-pro-v1:0":                         300_000,
		"openrouter:anthropic/claude-opus-4.6":                 1_000_000,
		"litellm:bedrock/us.anthropic.claude-opus-5":           1_000_000,
		"openai:gpt-5-2025-08-07":                              272_000,
		"openai:gpt-5.2-codex":                                 272_000,
		"openai:gpt-5.4":                                       922_000,
		"openai:gpt-5.4-mini":                                  272_000,
		"openai:gpt-6.2-sol":                                   922_000,
		"openai:gpt-4.1-mini":                                  1_047_576,
		"azure:gpt-4.1":                                        128_000,
		"gemini:gemini-3.5-flash":                              1_048_576,
		"xai:grok-4.7-latest":                                  500_000,
		"together:moonshotai/Kimi-K2.7-Code":                   262_144,
		"bedrock:arn:aws:bedrock:us-east-1:1:inference-profile/us.anthropic.claude-opus-5": 1_000_000,

		// Unknown, or the name doesn't settle it.
		"anthropic:claude-next":           0,
		"openai:gpt-50":                   0,
		"ollama:qwen3-coder:30b":          0,
		"openai-compatible:claude-opus-5": 0,
		"openrouter:qwen/qwen3-coder":     0,
		"groq:openai/gpt-oss-120b":        0,
		"bedrock:arn:aws:bedrock:us-east-1:1:application-inference-profile/abc": 0,
	} {
		cfg, err := ParseSpec(spec)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := ContextWindow(cfg)
		if got != want || ok != (want > 0) {
			t.Errorf("%s: %d, %v; want %d", spec, got, ok, want)
		}
	}
}
