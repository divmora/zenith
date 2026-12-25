package llm

import "slices"

// droppedReasoning is the text of a reply that held nothing but reasoning,
// once that is dropped: providers reject empty turns.
const droppedReasoning = "(no visible reply)"

// bound reports whether the reasoning is only valid in the conversation that
// produced it: Claude's (from Anthropic or Bedrock) is signed or encrypted.
// Other models' reasoning is unsigned, and Gemini's thought signatures have to
// be sent back.
func (r Reasoning) bound() bool {
	return (r.Provider == anthropicProvider || r.Provider == bedrockProvider) && (r.Signature != "" || r.Redacted != "")
}

// DropBoundReasoning removes the reasoning in msgs that is tied to the exact
// conversation before it. Claude signs its reasoning together with the system
// prompt, the tools and all earlier messages, and rejects the request when any
// of them changed. Call it after such a change, with the messages that follow
// the changed part (all of them when the system prompt or tools changed).
//
// The messages are updated in place, but not the Reasoning slices they share
// with copies of the history.
func DropBoundReasoning(msgs []Message) {
	for i := range msgs {
		m := &msgs[i]
		if !slices.ContainsFunc(m.Reasoning, Reasoning.bound) {
			continue
		}
		var keep []Reasoning
		for _, r := range m.Reasoning {
			if !r.bound() {
				keep = append(keep, r)
			}
		}
		m.Reasoning = keep
		if m.Text == "" && len(m.ToolCalls) == 0 {
			m.Text = droppedReasoning
		}
	}
}
