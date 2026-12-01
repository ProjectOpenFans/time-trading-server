package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
)

func TestConsoleConversationSamples(t *testing.T) {
	withAPIConsoleSession(t, func(h http.Handler, buyer *http.Cookie) {
		ctx := t.Context()
		page := serverRequest(ctx, h, "GET", "/api-console", "", nil)
		for _, route := range []string{"POST /api/conversations", "GET /api/conversations", "GET /api/conversations/:conversationId",
			"GET /api/conversations/:conversationId/messages", "POST /api/conversations/:conversationId/messages"} {
			if !strings.Contains(page.Body.String(), `data-route="`+route+`"`) {
				t.Error(route)
			}
		}
		script := serverRequest(ctx, h, "GET", "/api-console/conversation.js", "", nil)
		if script.Code != 200 || !strings.Contains(script.Header().Get("Content-Type"), "javascript") {
			t.Fatal("missing conversation console script")
		}
		login := serverRequest(ctx, h, "POST", "/api/auth/login", `{"email":"design-seller@example.test","password":"time-trading-demo"}`, nil)
		if login.Code != 200 {
			t.Fatal(login.Body)
		}
		designer := login.Result().Cookies()[0]
		r := serverRequest(ctx, h, "GET", "/api/conversations?scene=buy_request", "", designer)
		var list struct{ Items []conversation.Summary }
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
			t.Fatal(r.Body)
		}
		id := list.Items[0].ID
		path := fmt.Sprintf("/api/conversations/%d", id)
		if !strings.Contains(page.Body.String(), fmt.Sprintf(`data-example-conversation="%d"`, id)) {
			t.Fatal("missing conversation shortcut")
		}
		requireLLMError(t, serverRequest(ctx, h, "GET", path, "", buyer), 404, "conversation_not_found")
		r = serverRequest(ctx, h, "GET", path, "", designer)
		var detail conversation.Detail
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &detail) != nil || len(detail.PinnedCards) != 1 || len(detail.Messages.Items) != 5 {
			t.Fatal(r.Body)
		}
		cards := detail.Messages.Items[1].Cards
		if len(cards) != 1 || len(detail.Messages.Items[3].Cards) != 0 {
			t.Fatal(detail.Messages)
		}
		for _, item := range []struct {
			card  conversation.Card
			cents int64
		}{{cards[0], 20000}, {detail.PinnedCards[0], 30000}} {
			var draft buyrequest.BuyRequest
			if err := json.Unmarshal(item.card.Data, &draft); err != nil || draft.ExpectedTotalPriceCents == nil || *draft.ExpectedTotalPriceCents != item.cents {
				t.Fatal(draft, err)
			}
		}
		for _, i := range []int{0, 4} {
			m := detail.Messages.Items[i]
			input, err := json.Marshal(conversation.SendInput{ClientMessageID: m.ClientMessageID, Text: m.Text})
			if err != nil {
				t.Fatal(err)
			}
			r = serverRequest(ctx, h, "POST", path+"/messages", string(input), designer)
			var result conversation.SendResult
			if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &result) != nil || result.Message.ID != m.ID || (result.Reply != nil) != (i == 0) {
				t.Fatal(r.Body)
			}
		}
	})
}
