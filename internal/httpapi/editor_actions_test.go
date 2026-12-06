package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/conversation"
)

func TestConversationActionHTTPMembershipFieldsAndClaim(t *testing.T) {
	h, _, _ := conversationRouter(t)
	d, guest := newGuestConversation(t, h)
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	publish := `{"client_action_id":"publish","action":"publish_buy_request","data":{}}`
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", publish, guest), 401, "unauthorized")
	outsider, _ := profileAccount(t, h, "other-http@example.test")
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", publish, outsider), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"x","action":"edit_draft","data":{"title":"X","status":"published"}}`, guest), 400, "invalid_request")
	edit := fmt.Sprintf(`{"client_action_id":"draft","action":"edit_draft","data":{"title":"周末交流","details":"交流周末安排","expected_total_price_cents":20000,"meeting_mode":"offline","time_windows":[%s]}}`, listingJSON(t, futureWindow()))
	first := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", edit, guest), 200)
	again := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", edit, guest), 200)
	if first.Message.ID != again.Message.ID || again.Message.SenderParticipantID != d.SelfParticipantID {
		t.Fatal(again)
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"draft","action":"edit_draft","data":{"title":"冲突"}}`, guest), 409, "action_id_conflict")
	acct := chatRequest(h, "POST", "/api/auth/register", registrationBody("editor-http@example.test", "EDITOR"), guest)
	if acct.Code != 201 {
		t.Fatal(acct.Body)
	}
	cookie := acct.Result().Cookies()[0]
	publishAt := func(cards []conversation.Card) string {
		return fmt.Sprintf(`{"client_action_id":"publish","action":"publish_buy_request","data":{"expected_version":%q}}`, cards[0].Version)
	}
	claimed := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", cookie), 200)
	field := chatJSON[map[string]string](t, chatRequest(h, "POST", path+"/actions", publishAt(claimed.PinnedCards), cookie), 400)
	if field["code"] != "buy_request_invalid_location" || field["field"] != "location" {
		t.Fatal(field)
	}
	location := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"location","action":"edit_draft","data":{"location":"杭州"}}`, cookie), 200)
	text := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, cookie), 200)
	retryPath := fmt.Sprintf("%s/messages/%d/retry", path, text.Message.ID)
	got := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", retryPath, "", cookie), 200)
	if got.Message.ID != text.Message.ID {
		t.Fatal(got)
	}
	published := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", publishAt(location.PinnedCards), cookie), 200)
	if conversationDraft(t, conversation.Detail{PinnedCards: published.PinnedCards}).ID != conversationDraft(t, d).ID {
		t.Fatal(published)
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", `{"client_message_id":"new","text":"再聊聊"}`, cookie), 409, "conversation_read_only")
	expectAuthError(t, chatRequest(h, "POST", retryPath, "", cookie), 409, "conversation_read_only")
	expectAuthError(t, chatRequest(h, "POST", retryPath, "", outsider), 404, "conversation_not_found")
}

func TestSellerActionHTTPUsesLoggedInOwner(t *testing.T) {
	h, _, _ := conversationRouter(t)
	create := func(cookies ...*http.Cookie) (string, *httptest.ResponseRecorder) {
		response := chatRequest(h, "POST", chatsPath, `{"scene":"time_listing"}`, cookies...)
		d := chatJSON[conversation.Detail](t, response, 201)
		return fmt.Sprintf("%s/%d/actions", chatsPath, d.Conversation.ID), response
	}
	guestPath, guestResponse := create()
	input := `{"client_action_id":"preview","action":"edit_seller_preview","data":{"tag_changes":{"add":["网球"]}}}`
	expectAuthError(t, chatRequest(h, "POST", guestPath, input, guestResponse.Result().Cookies()[0]), 401, "unauthorized")
	owner, _ := profileAccountWithHandle(t, h, "seller-owned@example.test", "OWNER")
	path, _ := create(owner)
	expectAuthError(t, chatRequest(h, "POST", path, input, owner), 409, "listing_required")
	enableTestCalendar(t, h, owner)
	outsider, _ := profileAccount(t, h, "seller-outsider@example.test")
	expectAuthError(t, chatRequest(h, "POST", path, input, outsider), 404, "conversation_not_found")
	enableTestCalendar(t, h, outsider)
	av := chatJSON[struct{ Availability calendar.Availability }](t, chatRequest(h, "POST", "/api/calendar/availabilities", `{"start_at":"2028-01-05T05:00:00+08:00","end_at":"2028-01-05T07:00:00+08:00"}`, outsider), 201)
	payload := fmt.Sprintf(`{"client_action_id":"other-record","action":"edit_seller_preview","data":{"availability_changes":[{"op":"remove","id":%d}]}}`, av.Availability.ID)
	detail := chatJSON[map[string]string](t, chatRequest(h, "POST", path, payload, owner), 404)
	if detail["code"] != "availability_not_found" || detail["field"] != "availability_changes" {
		t.Fatal(detail)
	}
	res := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path, input, owner), 200)
	if len(res.PinnedCards) != 1 || res.PinnedCards[0].Type != "seller_profile" {
		t.Fatal(res)
	}
}
