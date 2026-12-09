package apiconsole

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
	"time-trading-server/internal/llm"
)

type conversationExample struct {
	ID    int64
	Label string
}

type seedModel struct {
	output  json.RawMessage
	command string
	ack     string
}

func (m seedModel) Complete(_ context.Context, req llm.Request) (llm.Result, error) {
	if m.command != "" && len(req.Tools) > 0 {
		var last struct{ Role string }
		if err := json.Unmarshal(req.Messages[len(req.Messages)-1], &last); err != nil {
			return llm.Result{}, err
		}
		if last.Role != "tool" {
			call := llm.ToolCall{ID: "seed-command", Type: "function"}
			call.Function.Name, call.Function.Arguments = m.command, "{}"
			raw, err := json.Marshal(map[string]any{"role": "assistant", "tool_calls": []llm.ToolCall{call}})
			return llm.Result{Choices: []llm.Choice{{Message: raw, FinishReason: llm.FinishToolCalls}}}, err
		}
	}
	output := m.output
	if len(req.Tools) == 0 && m.ack != "" {
		raw, err := json.Marshal(map[string]string{"reply": m.ack})
		if err != nil {
			return llm.Result{}, err
		}
		output = raw
	}
	raw, err := json.Marshal(map[string]string{"role": "assistant", "content": string(output)})
	return llm.Result{Choices: []llm.Choice{{Message: raw, FinishReason: llm.FinishStop}}}, err
}

type seedReply struct {
	Command         string          `json:"command"`
	Acknowledgement string          `json:"acknowledgement"`
	Editor          json.RawMessage `json:"editor"`
	Slot            *seedSlot       `json:"slot"`

	Text     string            `json:"text"`
	Draft    *buyrequest.Patch `json:"draft"`
	Snapshot bool              `json:"snapshot"`
}

type seedConversation struct {
	Slot     *seedSlot                  `json:"slot"`
	Label    string                     `json:"label"`
	Scene    string                     `json:"scene"`
	Owner    string                     `json:"owner"`
	Booking  string                     `json:"booking"`
	Target   string                     `json:"target"`
	Actions  []conversation.ActionInput `json:"actions"`
	Messages []struct {
		conversation.SendInput
		From  string     `json:"from"`
		Reply *seedReply `json:"reply"`
	} `json:"messages"`
}

func (s seedConversation) create(ctx context.Context, chats *conversation.Service, requests *buyrequest.Service, users map[string]int64, bookings map[string]booking.Booking, catalog *agent.Catalog, now time.Time) (conversationExample, error) {
	actor := conversation.Actor{UserID: users[s.Owner]}
	if actor.UserID == 0 {
		return conversationExample{}, fmt.Errorf("unknown owner %q", s.Owner)
	}
	var detail conversation.Detail
	var err error
	if s.Scene == conversation.Discussion || s.Scene == conversation.Negotiation {
		b, ok := bookings[s.Booking]
		if !ok || (actor.UserID != b.BuyerID && actor.UserID != b.SellerID) {
			return conversationExample{}, fmt.Errorf("invalid booking %q for %s", s.Booking, s.Owner)
		}
		room := b.Detail(actor.UserID).NegotiationConversationID
		if s.Scene == conversation.Discussion {
			if b.ChatConversationID == nil {
				return conversationExample{}, fmt.Errorf("booking %q has no discussion", s.Booking)
			}
			room = *b.ChatConversationID
		}
		detail, err = chats.Get(ctx, actor, room)
	} else {
		detail, _, err = chats.Create(ctx, actor, s.Scene)
	}
	if err != nil {
		return conversationExample{}, err
	}
	id := detail.Conversation.ID
	if s.Target != "" {
		target := users[s.Target]
		if target == 0 {
			return conversationExample{}, fmt.Errorf("unknown target %q", s.Target)
		}
		data, err := json.Marshal(map[string]int64{"target_user_id": target})
		if err != nil {
			return conversationExample{}, err
		}
		if _, err := chats.Act(ctx, actor, id, conversation.ActionInput{ClientActionID: "select-target", Action: "edit_draft", Data: data}); err != nil {
			return conversationExample{}, err
		}
	}
	for _, m := range s.Messages {
		sender := actor
		if m.From != "" {
			sender.UserID = users[m.From]
		}
		if m.Reply != nil && m.Reply.Editor != nil {
			output := m.Reply.Editor
			if m.Reply.Slot != nil {
				slot := m.Reply.Slot.relativeTo(now)
				output = bytes.ReplaceAll(output, []byte("{slot.start_at}"), []byte(slot.StartAt.Format(time.RFC3339)))
				output = bytes.ReplaceAll(output, []byte("{slot.end_at}"), []byte(slot.EndAt.Format(time.RFC3339)))
			}
			turn := *chats
			turn.UseAgents(agent.NewRuntime(catalog, seedModel{output: output, command: m.Reply.Command, ack: m.Reply.Acknowledgement}))
			sent, err := turn.Send(ctx, sender, id, m.SendInput)
			if err != nil {
				return conversationExample{}, err
			}
			if sent.Reply == nil {
				return conversationExample{}, fmt.Errorf("missing editor reply to %s", m.ClientMessageID)
			}
			continue
		}
		sent, err := chats.Send(ctx, sender, id, m.SendInput)
		if err != nil {
			return conversationExample{}, err
		}
		if reply := m.Reply; reply != nil {
			_, err := chats.Reply(ctx, id, sent.Message.ID, func(ctx context.Context, tx *sql.Tx) (conversation.ReplyContent, error) {
				content := conversation.ReplyContent{Text: reply.Text}
				if reply.Draft != nil {
					draft, err := buyrequest.ConversationDraft(ctx, tx, id, actor.UserID, "")
					if err != nil {
						return content, err
					}
					edited, err := requests.EditConversation(ctx, tx, id, draft, buyrequest.EditorChanges{Draft: *reply.Draft})
					if err != nil {
						return content, err
					}
					content.StateUpdate = edited.Update
					if reply.Snapshot {
						data, err := json.Marshal(edited.BuyRequest)
						if err != nil {
							return content, err
						}
						content.Cards = []conversation.Card{{Type: conversation.BuyRequest, Data: data}}
					}
				}
				return content, nil
			})
			if err != nil {
				return conversationExample{}, err
			}
		}
	}
	for _, in := range s.Actions {
		if s.Slot != nil {
			slot := s.Slot.relativeTo(now)
			in.Data = bytes.ReplaceAll(in.Data, []byte("{slot.start_at}"), []byte(slot.StartAt.Format(time.RFC3339)))
			in.Data = bytes.ReplaceAll(in.Data, []byte("{slot.end_at}"), []byte(slot.EndAt.Format(time.RFC3339)))
		}
		if bytes.Contains(in.Data, []byte("{panel.version}")) {
			current, err := chats.Get(ctx, actor, id)
			if err != nil {
				return conversationExample{}, err
			}
			if len(current.PinnedCards) != 1 || current.PinnedCards[0].Version == "" {
				return conversationExample{}, fmt.Errorf("missing editor version for %s", in.Action)
			}
			in.Data = bytes.ReplaceAll(in.Data, []byte("{panel.version}"), []byte(current.PinnedCards[0].Version))
		}
		if _, err := chats.Act(ctx, actor, id, in); err != nil {
			return conversationExample{}, err
		}
	}
	return conversationExample{ID: id, Label: s.Label}, nil
}
