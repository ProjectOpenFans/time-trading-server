package httpapi

import (
	"fmt"
	"testing"

	"time-trading-server/internal/conversation"
)

func TestBuyConversationTargetAvatar(t *testing.T) {
	h, _, _ := conversationRouter(t)
	owner, _ := profileAccount(t, h, "avatar-buyer@example.test")
	target, targetID := profileAccountWithHandle(t, h, "avatar-target@example.test", "MING")
	detail, path := createOwnedConversation(t, h, conversation.BuyRequest, owner)
	order := fmt.Sprintf("/%d", conversationDraft(t, detail).ID)
	directed := fmt.Sprintf(`{"target_user_id":%d,"title":"聊聊摄影"}`, targetID)

	checkAvatar := func(want string) {
		t.Helper()
		page := chatJSON[struct{ Items []map[string]any }](t, chatRequest(h, "GET", chatsPath+"?scene=buy_request", "", owner), 200)
		if len(page.Items) != 1 {
			t.Fatalf("history = %+v", page.Items)
		}
		reopened := chatJSON[struct{ Conversation map[string]any }](t, chatRequest(h, "GET", path, "", owner), 200)
		for source, summary := range map[string]map[string]any{"list": page.Items[0], "detail": reopened.Conversation} {
			avatar, present := summary["target_avatar"]
			if present != (want != "") || present && avatar != want {
				t.Errorf("%s target_avatar = %v (present=%t), want %q", source, avatar, present, want)
			}
		}
	}

	checkAvatar("")
	readBuyRequest(t, callBuyRequest(h, "PATCH", order, directed, owner), 200)
	checkAvatar("https://example.com/a.png")
	updated := expectProfile(t, profileRequest(h, "PUT", ownProfilePath, secondProfileBody, target, ""), 200)
	checkAvatar(updated.Avatar)
	readBuyRequest(t, callBuyRequest(h, "PATCH", order, `{"target_user_id":null}`, owner), 200)
	checkAvatar("")

	readBuyRequest(t, callBuyRequest(h, "PATCH", order, directed, owner), 200)
	readBuyRequest(t, callBuyRequest(h, "POST", order+"/publish", "", owner), 200)
	checkAvatar(updated.Avatar)
	if deleted := callBuyRequest(h, "DELETE", order, "", owner); deleted.Code != 204 {
		t.Fatal(deleted.Body)
	}
	checkAvatar("")
}
