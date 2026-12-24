package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

func TestProgressReasoningKeepsChunkSpaces(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   string
	}{
		{"leading spaces", []string{"I need", " to find", " the path"}, "  (thinking) I need to find the path"},
		{"trailing spaces", []string{"I need ", "to find ", "the path"}, "  (thinking) I need to find the path"},
		{"newlines and runs across chunks", []string{"\n  First line.\n", "\n  Second", "  line.  "}, "  (thinking) First line. Second line."},
		{"word split across chunks", []string{"slow", "est path"}, "  (thinking) slowest path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			p := &progress{w: &buf}
			for _, c := range tt.chunks {
				p.delta(llm.Event{Type: llm.EventReasoning, Text: c})
			}
			if got := buf.String(); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestProgressReasoningResetsPerBlock(t *testing.T) {
	var buf bytes.Buffer
	p := &progress{w: &buf}
	p.delta(llm.Event{Type: llm.EventReasoning, Text: "thinking "})
	p.delta(llm.Event{Type: llm.EventText, Text: "answer\n"})
	p.delta(llm.Event{Type: llm.EventReasoning, Text: " again"})
	want := "  (thinking) thinking\nanswer\n  (thinking) again"
	if got := buf.String(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestProgressShowsContextWindow(t *testing.T) {
	for source, want := range map[protocol.ContextSource]string{
		protocol.ContextFlag:     "context   200000 tokens (from --context-tokens)",
		protocol.ContextTable:    "context   200000 tokens (known for this model)",
		protocol.ContextFallback: "context   200000 tokens (default for unknown models; set --context-tokens if it has more)",
	} {
		var buf bytes.Buffer
		p := &progress{w: &buf}
		p.event(protocol.Event{Type: protocol.EventTaskStarted, Task: &protocol.TaskInfo{ContextTokens: 200_000, ContextSource: source}})
		if !strings.Contains(buf.String(), want) {
			t.Errorf("%s: %s", source, buf.String())
		}
	}
}
