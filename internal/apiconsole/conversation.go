package apiconsole

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
)

type conversationExample struct {
	ID    int64
	Label string
}

type seedReply struct {
	Text     string            `json:"text"`
	Draft    *buyrequest.Patch `json:"draft"`
	Snapshot bool              `json:"snapshot"`
}

type seedConversation struct {
	Label    string `json:"label"`
	Scene    string `json:"scene"`
	Owner    string `json:"owner"`
	Peer     string `json:"peer"`
	Messages []struct {
		conversation.SendInput
		From  string     `json:"from"`
		Reply *seedReply `json:"reply"`
	} `json:"messages"`
}

func (s seedConversation) create(ctx context.Context, chats *conversation.Service, requests *buyrequest.Service, users map[string]int64) (conversationExample, error) {
	actor := conversation.Actor{UserID: users[s.Owner]}
	if actor.UserID == 0 {
		return conversationExample{}, fmt.Errorf("unknown owner %q", s.Owner)
	}
	var detail conversation.Detail
	var err error
	if s.Scene == conversation.Discussion {
		detail, err = chats.CreateDiscussion(ctx, actor.UserID, users[s.Peer])
	} else {
		detail, _, err = chats.Create(ctx, actor, s.Scene)
	}
	if err != nil {
		return conversationExample{}, err
	}
	id := detail.Conversation.ID
	for _, m := range s.Messages {
		sender := actor
		if m.From != "" {
			sender.UserID = users[m.From]
		}
		sent, err := chats.Send(ctx, sender, id, m.SendInput)
		if err != nil {
			return conversationExample{}, err
		}
		if reply := m.Reply; reply != nil {
			_, err := chats.Reply(ctx, id, sent.Message.ID, func(ctx context.Context, tx *sql.Tx) (conversation.ReplyContent, error) {
				content := conversation.ReplyContent{Text: reply.Text}
				if reply.Draft != nil {
					draft, err := requests.UpdateConversationDraft(ctx, tx, id, *reply.Draft)
					if err != nil {
						return content, err
					}
					if reply.Snapshot {
						data, err := json.Marshal(draft)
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
	return conversationExample{ID: id, Label: s.Label}, nil
}
