package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/divmora/zenith/pkg/llm"
	"github.com/divmora/zenith/pkg/protocol"
)

// CommentInput says, in finish, how the agent handled one review comment.
type CommentInput struct {
	ID      string `json:"id"`
	Outcome string `json:"outcome"`
	Note    string `json:"note"`
}

var commentOutcomes = []protocol.CommentOutcome{protocol.CommentChanged, protocol.CommentNotChanged}

// FinishRevisionTool is finish for a run that was given review comments:
// it also asks how each one was handled. record keeps valid answers, or
// returns an error saying what to correct.
func FinishRevisionTool(record func(context.Context, []CommentInput) error) Tool {
	t := FinishTool()
	s := t.Def.InputSchema
	s["properties"].(map[string]any)["comments"] = map[string]any{
		"type":        "array",
		"description": "How you handled each review comment: exactly one entry per comment.",
		"items": schema(map[string]any{
			"id":      str("The review comment's id."),
			"outcome": enum("changed when you changed something because of the comment; not_changed when you did not.", commentOutcomes),
			"note":    str("One or two sentences for the comment's author: what you changed, or why you changed nothing."),
		}, "id", "outcome", "note"),
	}
	s["required"] = append(s["required"].([]string), "comments")
	finish := t.Run
	t.Def = llm.Tool{Name: t.Def.Name, Description: t.Def.Description + " Say for every review comment how you handled it.", InputSchema: s}
	t.Run = func(ctx context.Context, env *Env, input json.RawMessage) (string, error) {
		out, err := finish(ctx, env, input)
		if err != nil {
			return "", err
		}
		var in struct {
			Comments []CommentInput `json:"comments"`
		}
		if err := decode(input, &in); err != nil {
			return "", err
		}
		for i, c := range in.Comments {
			if !slices.Contains(commentOutcomes, protocol.CommentOutcome(c.Outcome)) {
				return "", fmt.Errorf("comments: entry %d has unknown outcome %q", i+1, c.Outcome)
			}
			if strings.TrimSpace(c.Note) == "" {
				return "", fmt.Errorf("comments: entry %d needs a note", i+1)
			}
		}
		if err := record(ctx, in.Comments); err != nil {
			return "", err
		}
		return out, nil
	}
	return t
}

// With returns a copy of the set in which t replaces the tool of the same
// name, or is added when there is none.
func (s *Set) With(t Tool) *Set {
	ts := slices.Clone(s.tools)
	if i := slices.IndexFunc(ts, func(o Tool) bool { return o.Def.Name == t.Def.Name }); i >= 0 {
		ts[i] = t
	} else {
		ts = append(ts, t)
	}
	return NewSet(ts...)
}
