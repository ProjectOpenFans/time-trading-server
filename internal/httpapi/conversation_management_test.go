package httpapi

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
)

func createOwnedConversation(t *testing.T, h http.Handler, scene string, owner *http.Cookie) (conversation.Detail, string) {
	t.Helper()
	d := chatJSON[conversation.Detail](t, chatRequest(h, "POST", chatsPath, fmt.Sprintf(`{"scene":%q}`, scene), owner), 201)
	return d, fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
}

func deleteConversation(t *testing.T, h http.Handler, path string, owner *http.Cookie) {
	t.Helper()
	r := chatRequest(h, "DELETE", path, "", owner)
	if r.Code != http.StatusNoContent || r.Body.Len() != 0 || r.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("delete %s: HTTP %d %s", path, r.Code, r.Body)
	}
}

func TestBuyAndSellConversationHistoryResume(t *testing.T) {
	h, _, _ := conversationRouter(t)
	owner, _ := profileAccount(t, h, "history-owner@example.test")
	type historyPage struct {
		Items []conversation.Summary
		Next  *string `json:"next_cursor"`
	}
	for _, scene := range []string{conversation.BuyRequest, conversation.TimeListing} {
		t.Run(scene, func(t *testing.T) {
			first, path := createOwnedConversation(t, h, scene, owner)
			sent := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, owner), 200)
			second, _ := createOwnedConversation(t, h, scene, owner)
			query := chatsPath + "?scene=" + scene + "&limit=1"
			latest := chatJSON[historyPage](t, chatRequest(h, "GET", query, "", owner), 200)
			if len(latest.Items) != 1 || latest.Items[0].ID != second.Conversation.ID || latest.Items[0].LastMessagePreview != "" || latest.Next == nil {
				t.Fatalf("latest: %+v", latest)
			}
			older := chatJSON[historyPage](t, chatRequest(h, "GET", query+"&cursor="+url.QueryEscape(*latest.Next), "", owner), 200)
			if len(older.Items) != 1 || older.Items[0].ID != first.Conversation.ID || older.Items[0].LastMessagePreview != sent.Message.Text || older.Next != nil {
				t.Fatalf("older: %+v", older)
			}
			reopened := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", owner), 200)
			if reopened.SelfParticipantID != first.SelfParticipantID || len(reopened.Messages.Items) != 1 || reopened.Messages.Items[0].ID != sent.Message.ID {
				t.Fatalf("reopened: %+v", reopened)
			}
			continued := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", `{"client_message_id":"local-2","text":"那就周六。"}`, owner), 200)
			messages := chatJSON[conversation.MessagePage](t, chatRequest(h, "GET", path+"/messages", "", owner), 200)
			if len(messages.Items) != 2 || messages.Items[0].ID != sent.Message.ID || messages.Items[1].ID != continued.Message.ID {
				t.Fatalf("continued: %+v", messages)
			}
			latest = chatJSON[historyPage](t, chatRequest(h, "GET", query, "", owner), 200)
			if len(latest.Items) != 1 || latest.Items[0].ID != first.Conversation.ID || latest.Items[0].LastMessagePreview != continued.Message.Text {
				t.Fatalf("history after resuming: %+v", latest)
			}
		})
	}
}

func TestDeleteGuestBuyConversation(t *testing.T) {
	h, service, db := conversationRouter(t)
	d, guest := newGuestConversation(t, h)
	_, otherGuest := newGuestConversation(t, h)
	account, _ := profileAccount(t, h, "unrelated-owner@example.test")
	id := d.Conversation.ID
	path := fmt.Sprintf("%s/%d", chatsPath, id)
	draftPath := fmt.Sprintf("/%d", conversationDraft(t, d).ID)
	expectAuthError(t, chatRequest(h, "DELETE", chatsPath+"/0", "", guest), 400, "invalid_request")
	expectAuthError(t, chatRequest(h, "DELETE", path+"?unexpected=1", "", guest), 400, "invalid_request")
	expectAuthError(t, chatRequest(h, "DELETE", path, ""), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "DELETE", path, "", otherGuest), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "DELETE", path, "", account, guest), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "DELETE", path, "", &http.Cookie{Name: sessionCookie, Value: "expired"}, guest), 401, "unauthorized")

	sent := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, guest), 200)
	_, err := service.Reply(t.Context(), id, sent.Message.ID, func(context.Context, *sql.Tx) (conversation.ReplyContent, error) {
		return conversation.ReplyContent{Text: "可以。"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	deleteConversation(t, h, path, guest)
	for _, target := range []string{path, path + "/messages"} {
		expectAuthError(t, chatRequest(h, "GET", target, "", guest), 404, "conversation_not_found")
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", testMessage, guest), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "DELETE", path, "", guest), 404, "conversation_not_found")
	expectAuthError(t, callBuyRequest(h, "GET", draftPath, "", guest), 404, "buy_request_not_found")
	page := chatJSON[struct{ Items []conversation.Summary }](t, chatRequest(h, "GET", chatsPath, "", guest), 200)
	if len(page.Items) != 0 {
		t.Fatal(page)
	}
	var rows int
	err = db.QueryRow(`SELECT (SELECT count(*) FROM conversation_messages WHERE conversation_id = ?1)
		+ (SELECT count(*) FROM conversation_participants WHERE conversation_id = ?1)
		+ (SELECT count(*) FROM buy_request_conversations WHERE conversation_id = ?1)`, id).Scan(&rows)
	if err != nil || rows != 0 {
		t.Fatalf("related rows after deletion: %d, %v", rows, err)
	}
}

func TestDeleteConversationKeepsPublishedBuyRequest(t *testing.T) {
	h, _, _ := conversationRouter(t)
	owner, _ := profileAccount(t, h, "published-owner@example.test")
	d, path := createOwnedConversation(t, h, conversation.BuyRequest, owner)
	draft := conversationDraft(t, d)
	draftPath := fmt.Sprintf("/%d", draft.ID)
	readBuyRequest(t, callBuyRequest(h, "PATCH", draftPath, `{"title":"设计方案点评"}`, owner), 200)
	readBuyRequest(t, callBuyRequest(h, "POST", draftPath+"/publish", "", owner), 200)
	deleteConversation(t, h, path, owner)
	expectAuthError(t, chatRequest(h, "GET", path, "", owner), 404, "conversation_not_found")
	published := readBuyRequest(t, callBuyRequest(h, "GET", draftPath, "", owner), 200)
	if published.ID != draft.ID || published.Status != buyrequest.Published || published.Title != "设计方案点评" {
		t.Fatal(published)
	}
}

func TestDeleteSellConversationDropsPreviewAndKeepsListing(t *testing.T) {
	h, _, db := conversationRouter(t)
	owner, _ := profileAccount(t, h, "listing-owner@example.test")
	other, _ := profileAccount(t, h, "other-listing-owner@example.test")
	before := createTestListing(t, h, owner, sampleListingRequest())
	d, path := createOwnedConversation(t, h, conversation.TimeListing, owner)
	actions := path + "/actions"
	preview := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", actions, `{"client_action_id":"saved","action":"edit_seller_preview","data":{"tag_changes":{"add":["网球"]}}}`, owner), 200)
	if len(preview.PinnedCards) != 1 || preview.PinnedCards[0].Version == "" {
		t.Fatal(preview)
	}
	input := fmt.Sprintf(`{"client_action_id":"save","action":"save_seller_profile","data":{"expected_version":%q}}`, preview.PinnedCards[0].Version)
	chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", actions, input, owner), 200)
	chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", actions, `{"client_action_id":"pending","action":"edit_seller_preview","data":{"tag_changes":{"add":["跑步"]}}}`, owner), 200)

	expectAuthError(t, chatRequest(h, "DELETE", path, "", other), 404, "conversation_not_found")
	deleteConversation(t, h, path, owner)
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM seller_profile_previews WHERE conversation_id = ?", d.Conversation.ID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("seller preview rows after deletion: %d, %v", rows, err)
	}
	after := expectListing(t, chatRequest(h, "GET", listingPath, "", owner), 200)
	if !slices.Equal(after.Tags, append(slices.Clone(before.Tags), "网球")) || *after.ExpectedHourlyRateCents != *before.ExpectedHourlyRateCents {
		t.Fatal(after)
	}
	expectListingRows(t, db, [3]int{1, len(after.Tags), 1})
}

func TestDeleteConversationLeavesDiscussionAccessible(t *testing.T) {
	h, service, _ := conversationRouter(t)
	first, firstID := profileAccount(t, h, "discussion-first@example.test")
	second, secondID := profileAccount(t, h, "discussion-second@example.test")
	d, err := service.CreateDiscussion(t.Context(), firstID, secondID)
	if err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	for _, member := range []*http.Cookie{first, second} {
		expectAuthError(t, chatRequest(h, "DELETE", path, "", member), 404, "conversation_not_found")
	}
	for _, member := range []*http.Cookie{first, second} {
		chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", member), 200)
	}
}

func TestDeleteConversationRollsBackDraftOnFailure(t *testing.T) {
	h, _, db := conversationRouter(t)
	d, guest := newGuestConversation(t, h)
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	draftPath := fmt.Sprintf("/%d", conversationDraft(t, d).ID)
	readBuyRequest(t, callBuyRequest(h, "PATCH", draftPath, `{"title":"设计方案点评"}`, guest), 200)
	if _, err := db.Exec(`CREATE TRIGGER fail_conversation_delete BEFORE DELETE ON conversations
		BEGIN SELECT RAISE(ABORT, 'test delete failure'); END`); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, chatRequest(h, "DELETE", path, "", guest), 500, "internal_error")
	reopened := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", guest), 200)
	if draft := conversationDraft(t, reopened); draft.Title != "设计方案点评" {
		t.Fatal(draft)
	}
	if _, err := db.Exec("DROP TRIGGER fail_conversation_delete"); err != nil {
		t.Fatal(err)
	}
	deleteConversation(t, h, path, guest)
	expectAuthError(t, callBuyRequest(h, "GET", draftPath, "", guest), 404, "buy_request_not_found")
}
