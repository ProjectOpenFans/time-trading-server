package httpapi

import (
	"fmt"
	"strings"
	"testing"

	"time-trading-server/internal/conversation"
)

func TestConversationTitlesFromFirstUserMessage(t *testing.T) {
	prefix := strings.Repeat("展", 23) + "🎨"
	for _, tc := range []struct {
		scene, emptyTitle, firstText, wantTitle string
	}{
		{conversation.BuyRequest, "发布求购", "  " + prefix + "周末还有空吗？", prefix + "…"},
		{conversation.TimeListing, "上架我的时间", prefix, prefix},
	} {
		t.Run(tc.scene, func(t *testing.T) {
			h, _, _ := conversationRouter(t)
			owner, _ := profileAccount(t, h, "titles@example.test")
			detail, path := createOwnedConversation(t, h, tc.scene, owner)
			checkTitle := func(want string) {
				t.Helper()
				got := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", owner), 200)
				if got.Conversation.Title != want {
					t.Fatalf("detail title = %q, want %q", got.Conversation.Title, want)
				}
				page := chatJSON[struct{ Items []conversation.Summary }](t, chatRequest(h, "GET", chatsPath+"?scene="+tc.scene, "", owner), 200)
				if tc.scene == conversation.TimeListing {
					if len(page.Items) != 0 {
						t.Fatalf("seller title in history: %+v", page.Items)
					}
					return
				}
				if len(page.Items) != 1 || page.Items[0].ID != detail.Conversation.ID || page.Items[0].Title != want {
					t.Fatalf("history = %+v, want title %q", page.Items, want)
				}
			}
			if tc.scene == conversation.BuyRequest {
				chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions",
					`{"client_action_id":"details","action":"edit_draft","data":{"details":"周末看展"}}`, owner), 200)
			}
			checkTitle(tc.emptyTitle)

			first := fmt.Sprintf(`{"client_message_id":"first","text":%q}`, tc.firstText)
			sent := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", first, owner), 200)
			checkTitle(tc.wantTitle)
			chatJSON[conversation.SendResult](t, chatRequest(h, "POST", fmt.Sprintf("%s/messages/%d/retry", path, sent.Message.ID), "", owner), 200)
			chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, owner), 200)
			if tc.scene == conversation.BuyRequest {
				request := fmt.Sprintf("/%d", conversationDraft(t, detail).ID)
				readBuyRequest(t, callBuyRequest(h, "PATCH", request, contractBody("正式委托标题", futureWindow()), owner), 200)
				readBuyRequest(t, callBuyRequest(h, "POST", request+"/publish", "", owner), 200)
			}
			checkTitle(tc.wantTitle)
		})
	}
}
