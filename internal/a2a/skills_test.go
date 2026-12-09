package a2a

import (
	"context"
	"encoding/json"
	"testing"

	"time-trading-server/internal/llm"
)

func TestNegotiationSkillsStayInTheirBrokersTurn(t *testing.T) {
	skills := []string{"a2a-interest-discovery", "a2a-term-reframing", "a2a-path-reset"}
	var start string
	var calls int
	f := newFixture(t, "", "", model(func(_ context.Context, req llm.Request) (llm.Result, error) {
		calls++
		switch calls {
		case 1:
			turn := input(t, req)
			start = turn.Brief.Slots[0].StartAt
			var reads []llm.ToolCall
			for _, name := range skills {
				call := llm.ToolCall{ID: name, Type: "function"}
				call.Function.Name = "read_skill"
				call.Function.Arguments = string(mustJSON(t, map[string]string{"id": name}))
				reads = append(reads, call)
			}
			msg := mustJSON(t, map[string]any{"role": "assistant", "tool_calls": reads})
			return llm.Result{Choices: []llm.Choice{{Message: msg, FinishReason: llm.FinishToolCalls}}}, nil
		case 2:
			for i, name := range skills {
				var msg struct {
					Role, Content string
				}
				var body struct {
					SkillID         string `json:"skill_id"`
					Status, Content string
				}
				if err := json.Unmarshal(req.Messages[len(req.Messages)-len(skills)+i], &msg); err != nil ||
					msg.Role != "tool" || json.Unmarshal([]byte(msg.Content), &body) != nil ||
					body.SkillID != name || body.Status != "loaded" || body.Content == "" {
					t.Fatalf("missing skill body for %s", name)
				}
			}
			return answer(propose(start))
		default:
			turn := input(t, req)
			if turn.Side != Seller || turn.Turn.Number != 1 || turn.Turn.CounterpartyTurnsLeft != DefaultTurnsPerSide-1 {
				t.Fatal(turn)
			}
			for _, raw := range req.Messages {
				var msg struct{ Role string }
				if err := json.Unmarshal(raw, &msg); err != nil || msg.Role == "tool" {
					t.Fatal("other broker received a skill read", err)
				}
			}
			return answer(accept())
		}
	}))
	f.publish()
	f.run()
	if calls != 3 || f.number("SELECT count(*) FROM booking_broker_messages WHERE round_no=1") != 2 {
		t.Fatal("skill reads changed the negotiation or transcript")
	}
}
