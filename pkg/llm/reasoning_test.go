package llm

import (
	"reflect"
	"testing"
)

func TestDropBoundReasoning(t *testing.T) {
	call := []ToolCall{{ID: "1", Name: "grep", Signature: "gemini-call-sig"}}
	msgs := []Message{
		{Role: User, Text: "task"},
		{Role: Assistant, ToolCalls: call, Reasoning: []Reasoning{
			{Provider: "bedrock", Text: "signed", Signature: "s"},
			{Provider: "bedrock", Redacted: "AAAA"},
		}},
		{Role: Assistant, Text: "hi", Reasoning: []Reasoning{{Provider: "anthropic", Signature: "s"}}},
		{Role: Assistant, Reasoning: []Reasoning{{Provider: "anthropic", Redacted: "x"}}},
		{Role: Assistant, Text: "k", Reasoning: []Reasoning{{Provider: "bedrock", Text: "unsigned (Kimi)"}}},
		{Role: Assistant, Text: "g", Reasoning: []Reasoning{{Provider: "gemini", Text: "thought", Signature: "s"}}},
	}
	orig := append([]Message(nil), msgs...)
	DropBoundReasoning(msgs)
	want := []Message{
		{Role: User, Text: "task"},
		{Role: Assistant, ToolCalls: call},
		{Role: Assistant, Text: "hi"},
		{Role: Assistant, Text: droppedReasoning}, // never an empty turn
		orig[4],
		orig[5],
	}
	if !reflect.DeepEqual(msgs, want) {
		t.Errorf("got  %+v\nwant %+v", msgs, want)
	}
	if len(orig[1].Reasoning) != 2 || orig[1].Reasoning[0].Signature != "s" {
		t.Error("a copy of the history was changed")
	}
}
