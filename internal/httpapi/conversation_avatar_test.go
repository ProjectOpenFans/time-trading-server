package httpapi

import (
	"fmt"
	"testing"

	"time-trading-server/internal/conversation"
	"time-trading-server/internal/testfixture"
)

func TestBuyConversationTargetAvatar(t *testing.T) {
	h, _, db := conversationRouter(t)
	owner, _ := profileAccount(t, h, "avatar-buyer@example.test")
	target, targetID := profileAccountWithHandle(t, h, "avatar-target@example.test", "MING")
	listing := sampleListingRequest()
	createTestListing(t, h, target, listing)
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
	checkAvatar("/api/files/default-avatar")
	if err := testfixture.ReadyFile(t.Context(), db, targetID, "avatar", "updated-avatar"); err != nil {
		t.Fatal(err)
	}
	updated := expectProfile(t, profileRequest(h, "PUT", ownProfilePath, `{"handle":"MING","nickname":"小红","city":"北京","gender":"female","avatar_file_id":"updated-avatar"}`, target, ""), 200)
	checkAvatar(updated.Avatar)
	readBuyRequest(t, callBuyRequest(h, "PATCH", order, `{"target_user_id":null}`, owner), 200)
	checkAvatar("")

	readBuyRequest(t, callBuyRequest(h, "PATCH", order, contractBody("聊聊摄影", listing.Availabilities[0].Slot), owner), 200)
	readBuyRequest(t, callBuyRequest(h, "PATCH", order, fmt.Sprintf(`{"target_user_id":%d,"duration_minutes":60}`, targetID), owner), 200)
	readBuyRequest(t, callBuyRequest(h, "POST", order+"/publish", "", owner), 200)
	checkAvatar(updated.Avatar)
	expectAuthError(t, callBuyRequest(h, "DELETE", order, "", owner), 409, "buy_request_published")
	checkAvatar(updated.Avatar)
}
