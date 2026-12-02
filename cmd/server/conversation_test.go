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

func TestConsoleConversationDeletionSamples(t *testing.T) {
	withAPIConsoleSession(t, func(h http.Handler, _ *http.Cookie) {
		ctx := t.Context()
		const path = "/api/conversations"
		page := serverRequest(ctx, h, "GET", "/api-console", "", nil)
		html := page.Body.String()
		if !strings.Contains(html, `data-route="DELETE /api/conversations/:conversationId"`) {
			t.Fatal("missing delete operation")
		}
		login := serverRequest(ctx, h, "POST", "/api/auth/login", `{"email":"newcomer@example.test","password":"time-trading-demo"}`, nil)
		if login.Code != 200 || len(login.Result().Cookies()) != 1 {
			t.Fatal(login.Body)
		}
		owner := login.Result().Cookies()[0]
		list := serverRequest(ctx, h, "GET", path+"?scene=buy_request", "", owner)
		var history struct{ Items []conversation.Summary }
		if list.Code != 200 || json.Unmarshal(list.Body.Bytes(), &history) != nil {
			t.Fatal(list.Body)
		}
		var buyID int64
		for _, item := range history.Items {
			shortcut := fmt.Sprintf(`data-example-conversation="%d">新用户的求购会话 · 未发布草稿</button>`, item.ID)
			if strings.Contains(html, shortcut) && item.LastMessagePreview == "已记下主题。" {
				buyID = item.ID
				break
			}
		}
		if buyID == 0 || !strings.Contains(html, "data-new-seller") {
			t.Fatal("missing buyer history or new seller editor shortcut")
		}
		created := serverRequest(ctx, h, "POST", path, `{"scene":"time_listing"}`, owner)
		var seller conversation.Detail
		if created.Code != 201 || json.Unmarshal(created.Body.Bytes(), &seller) != nil || seller.Conversation.ID == 0 || len(seller.Messages.Items) != 0 {
			t.Fatal(created.Body)
		}
		activePage := serverRequest(ctx, h, "GET", "/api-console", "", nil)
		if activePage.Code != 200 || strings.Contains(activePage.Body.String(), fmt.Sprintf(`data-example-conversation="%d"`, seller.Conversation.ID)) {
			t.Fatal("active seller session has a history shortcut")
		}
		for _, id := range []int64{buyID, seller.Conversation.ID} {
			target := fmt.Sprintf("%s/%d", path, id)
			resp := serverRequest(ctx, h, "DELETE", target, "", owner)
			if resp.Code != 204 || resp.Body.Len() != 0 {
				t.Fatalf("delete sample: HTTP %d %s", resp.Code, resp.Body)
			}
			requireLLMError(t, serverRequest(ctx, h, "GET", target, "", owner), 404, "conversation_not_found")
			reloaded := serverRequest(ctx, h, "GET", "/api-console", "", nil)
			if reloaded.Code != 200 || strings.Contains(reloaded.Body.String(), fmt.Sprintf(`data-example-conversation="%d"`, id)) || !strings.Contains(reloaded.Body.String(), "data-new-seller") {
				t.Fatalf("incorrect shortcuts after deleting conversation %d", id)
			}
		}
	})
}
