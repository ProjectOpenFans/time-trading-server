package httpapi

import (
	"fmt"
	"testing"

	"time-trading-server/internal/conversation"
)

func TestEditorVersionAndRetryHTTPConflicts(t *testing.T) {
	h, _, _ := conversationRouter(t)
	user, _ := profileAccount(t, h, "version-http@example.test")
	d := chatJSON[conversation.Detail](t, chatRequest(h, "POST", chatsPath, `{"scene":"buy_request"}`, user), 201)
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	pending := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, user), 200)
	chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"title","action":"edit_draft","data":{"title":"新标题"}}`, user), 200)
	expected := fmt.Sprintf(`{"client_action_id":"publish","action":"publish_buy_request","data":{"expected_version":%q}}`, d.PinnedCards[0].Version)
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", expected, user), 409, "editor_version_conflict")
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"publish","action":"publish_buy_request","data":{}}`, user), 400, "invalid_request")
	retry := fmt.Sprintf("%s/messages/%d/retry", path, pending.Message.ID)
	expectAuthError(t, chatRequest(h, "POST", retry, "", user), 409, "message_retry_superseded")
}
