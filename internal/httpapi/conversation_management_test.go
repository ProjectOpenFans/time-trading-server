package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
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

func TestBuyHistoryResumesWhileSellerSessionsStayOffTheList(t *testing.T) {
	h, _, _ := conversationRouter(t)
	owner, _ := profileAccount(t, h, "history-owner@example.test")
	type historyPage struct {
		Items []conversation.Summary
		Next  *string `json:"next_cursor"`
	}
	first, path := createOwnedConversation(t, h, conversation.BuyRequest, owner)
	sent := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, owner), 200)
	second, _ := createOwnedConversation(t, h, conversation.BuyRequest, owner)
	_, sellerPath := createOwnedConversation(t, h, conversation.TimeListing, owner)
	sellerMessage := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", sellerPath+"/messages", testMessage, owner), 200)
	for _, query := range []string{chatsPath + "?limit=1", chatsPath + "?scene=buy_request&limit=1"} {
		latest := chatJSON[historyPage](t, chatRequest(h, "GET", query, "", owner), 200)
		if len(latest.Items) != 1 || latest.Items[0].ID != second.Conversation.ID || latest.Items[0].LastMessagePreview != "" || latest.Next == nil {
			t.Fatalf("latest: %+v", latest)
		}
		older := chatJSON[historyPage](t, chatRequest(h, "GET", query+"&cursor="+url.QueryEscape(*latest.Next), "", owner), 200)
		if len(older.Items) != 1 || older.Items[0].ID != first.Conversation.ID || older.Items[0].LastMessagePreview != sent.Message.Text || older.Next != nil {
			t.Fatalf("older: %+v", older)
		}
	}
	sellerHistory := chatJSON[historyPage](t, chatRequest(h, "GET", chatsPath+"?scene=time_listing&limit=1", "", owner), 200)
	if sellerHistory.Items == nil || len(sellerHistory.Items) != 0 || sellerHistory.Next != nil {
		t.Fatalf("seller history: %+v", sellerHistory)
	}
	active := chatJSON[conversation.Detail](t, chatRequest(h, "GET", sellerPath, "", owner), 200)
	if len(active.Messages.Items) != 1 || active.Messages.Items[0].ID != sellerMessage.Message.ID {
		t.Fatalf("active seller session: %+v", active)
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
	latest := chatJSON[historyPage](t, chatRequest(h, "GET", chatsPath+"?scene=buy_request&limit=1", "", owner), 200)
	if len(latest.Items) != 1 || latest.Items[0].ID != first.Conversation.ID || latest.Items[0].LastMessagePreview != continued.Message.Text {
		t.Fatalf("history after resuming: %+v", latest)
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
	for _, via := range []string{"conversation", "buy_request"} {
		t.Run(via, func(t *testing.T) {
			h, chats, db := conversationRouter(t)
			owner, userID := profileAccount(t, h, "published-owner@example.test")
			d, path := createOwnedConversation(t, h, conversation.BuyRequest, owner)
			id := conversationDraft(t, d).ID
			orderPath := fmt.Sprintf("/%d", id)
			pending := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, owner), 200)
			readBuyRequest(t, callBuyRequest(h, "PATCH", orderPath, `{"title":"设计方案点评","details":"讨论作品","meeting_mode":"online"}`, owner), 200)
			chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"price","action":"confirm_pricing","data":{"hourly_rate_cents":20000,"duration_minutes":60,"expected_total_price_cents":null}}`, owner), 200)
			start := time.Now().UTC().Truncate(time.Minute).Add(24 * time.Hour)
			slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}
			timeAction := fmt.Sprintf(`{"client_action_id":"time","action":"confirm_time","data":{"time_windows":[%s]}}`, listingJSON(t, slot))
			panel := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", timeAction, owner), 200)
			if via == "conversation" {
				action := fmt.Sprintf(`{"client_action_id":"publish","action":"publish_buy_request","data":{"expected_version":%q}}`, panel.PinnedCards[0].Version)
				chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", action, owner), 200)
			} else {
				readBuyRequest(t, callBuyRequest(h, "POST", orderPath+"/publish", "", owner), 200)
			}
			closed := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", owner), 200)
			history := chatJSON[struct{ Items []conversation.Summary }](t, chatRequest(h, "GET", chatsPath+"?scene=buy_request", "", owner), 200)
			if !closed.Conversation.ReadOnly || len(history.Items) != 1 || !history.Items[0].ReadOnly {
				t.Fatal(closed.Conversation, history)
			}
			_, err := chats.Reply(t.Context(), d.Conversation.ID, pending.Message.ID, func(context.Context, *sql.Tx) (conversation.ReplyContent, error) {
				t.Fatal("reply ran after publication")
				return conversation.ReplyContent{}, nil
			})
			if !errors.Is(err, conversation.ErrReadOnly) {
				t.Fatal(err)
			}
			before := conversationDraft(t, closed)
			want := &buyrequest.PublishedTerms{HourlyRateCents: new(int64(20000)), PricingBasis: []string{buyrequest.Rate, buyrequest.Duration}, RateSource: "buyer", PricingConfirmed: true, TimeConfirmed: true}
			if before.Status != buyrequest.Published || before.Title != "设计方案点评" || before.ExpectedTotalPriceCents == nil || *before.ExpectedTotalPriceCents != 20000 ||
				before.DurationMinutes == nil || *before.DurationMinutes != 60 || !slices.Equal(before.TimeWindows, []calendar.Slot{slot}) || !reflect.DeepEqual(before.PublishedTerms, want) {
				t.Fatal(before)
			}
			deleteConversation(t, h, path, owner)
			expectAuthError(t, chatRequest(h, "GET", path, "", owner), 404, "conversation_not_found")
			after := readBuyRequest(t, callBuyRequest(h, "GET", orderPath, "", owner), 200)
			list := readBuyRequestList(t, callBuyRequest(h, "GET", "?status=published", "", owner))
			broker, err := buyrequest.NewService(db, calendar.NewService(db)).PublishedForBroker(t.Context(), userID, id)
			if err != nil || len(list.Items) != 1 || !reflect.DeepEqual(list.Items[0], before) || !reflect.DeepEqual(after, before) || !reflect.DeepEqual(broker, before) {
				t.Fatal(after, list, broker, err)
			}
		})
	}
}

func TestDeleteDraftViaBuyRequestRemovesConversationAtomically(t *testing.T) {
	h, _, db := conversationRouter(t)
	d, guest := newGuestConversation(t, h)
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	order := fmt.Sprintf("/%d", conversationDraft(t, d).ID)
	chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, guest), 200)
	expectAuthError(t, callBuyRequest(h, "DELETE", order, ""), 404, "buy_request_not_found")
	other, _ := profileAccount(t, h, "other-draft-owner@example.test")
	expectAuthError(t, callBuyRequest(h, "DELETE", order, "", other, guest), 404, "buy_request_not_found")
	if _, err := db.Exec(`CREATE TRIGGER reject_order_delete BEFORE DELETE ON buy_requests BEGIN SELECT RAISE(ABORT, 'test failure'); END`); err != nil {
		t.Fatal(err)
	}
	expectAuthError(t, callBuyRequest(h, "DELETE", order, "", guest), 500, "internal_error")
	still := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", guest), 200)
	if len(still.Messages.Items) != 1 || conversationDraft(t, still).ID != conversationDraft(t, d).ID {
		t.Fatal(still)
	}
	if _, err := db.Exec("DROP TRIGGER reject_order_delete"); err != nil {
		t.Fatal(err)
	}
	if got := callBuyRequest(h, "DELETE", order, "", guest); got.Code != 204 {
		t.Fatal(got.Body)
	}
	expectAuthError(t, chatRequest(h, "GET", path, "", guest), 404, "conversation_not_found")
	expectAuthError(t, callBuyRequest(h, "GET", order, "", guest), 404, "buy_request_not_found")
	history := chatJSON[struct{ Items []conversation.Summary }](t, chatRequest(h, "GET", chatsPath, "", guest), 200)
	if len(history.Items) != 0 {
		t.Fatal(history)
	}
}

func TestDirectedBuyRequestRequiresListedSeller(t *testing.T) {
	h, _, _ := conversationRouter(t)
	owner, _ := profileAccount(t, h, "directed-buyer@example.test")
	target, seller := profileAccount(t, h, "unlisted-target@example.test")
	d, path := createOwnedConversation(t, h, conversation.BuyRequest, owner)
	order := fmt.Sprintf("/%d", conversationDraft(t, d).ID)
	listing := sampleListingRequest()
	slot := listing.Availabilities[0].Slot
	readBuyRequest(t, callBuyRequest(h, "PATCH", order, contractBody("摄影交流", slot), owner), 200)
	selection := fmt.Sprintf(`{"target_user_id":%d,"duration_minutes":5}`, seller)
	expectAuthError(t, callBuyRequest(h, "POST", "", selection, owner), 400, "buy_request_invalid_target_user_id")
	expectAuthError(t, callBuyRequest(h, "PATCH", order, selection, owner), 400, "buy_request_invalid_target_user_id")
	if draft := readBuyRequest(t, callBuyRequest(h, "GET", order, "", owner), 200); draft.TargetUserID != nil {
		t.Fatal(draft)
	}
	createTestListing(t, h, target, listing)
	draft := readBuyRequest(t, callBuyRequest(h, "PATCH", order, selection, owner), 200)
	if draft.TargetUserID == nil || *draft.TargetUserID != seller {
		t.Fatal(draft)
	}
	published := readBuyRequest(t, callBuyRequest(h, "POST", order+"/publish", "", owner), 200)
	reopened := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", owner), 200)
	if got := conversationDraft(t, reopened); !reflect.DeepEqual(got, published) {
		t.Fatal(got)
	}
	expectAuthError(t, callBuyRequest(h, "DELETE", order, "", owner), 409, "buy_request_published")
	history := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", owner), 200)
	if !history.Conversation.ReadOnly || len(history.PinnedCards) != 1 {
		t.Fatal(history)
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", testMessage, owner), 409, "conversation_read_only")
}

func TestDeleteSellConversationDropsPreviewAndKeepsListing(t *testing.T) {
	h, _, db := conversationRouter(t)
	owner, _ := profileAccount(t, h, "listing-owner@example.test")
	other, _ := profileAccount(t, h, "other-listing-owner@example.test")
	before := createTestListing(t, h, owner, sampleListingRequest())
	saved, savedPath := createOwnedConversation(t, h, conversation.TimeListing, owner)
	preview := chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", savedPath+"/actions", `{"client_action_id":"saved","action":"edit_seller_preview","data":{"tag_changes":{"add":["网球"]}}}`, owner), 200)
	if len(preview.PinnedCards) != 1 || preview.PinnedCards[0].Version != "" {
		t.Fatal(preview)
	}
	chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", savedPath+"/actions", `{"client_action_id":"save","action":"save_seller_profile","data":{}}`, owner), 200)
	expectAuthError(t, chatRequest(h, "GET", savedPath, "", owner), 404, "conversation_not_found")

	d, path := createOwnedConversation(t, h, conversation.TimeListing, owner)
	chatJSON[conversation.ActionResult](t, chatRequest(h, "POST", path+"/actions", `{"client_action_id":"pending","action":"edit_seller_preview","data":{"tag_changes":{"add":["跑步"]}}}`, owner), 200)
	expectAuthError(t, chatRequest(h, "DELETE", path, "", other), 404, "conversation_not_found")
	deleteConversation(t, h, path, owner)
	expectAuthError(t, chatRequest(h, "GET", path+"/messages", "", owner), 404, "conversation_not_found")
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM seller_profile_previews WHERE conversation_id IN (?, ?)", saved.Conversation.ID, d.Conversation.ID).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("seller preview rows after deletion: %d, %v", rows, err)
	}
	after := expectListing(t, chatRequest(h, "GET", listingPath, "", owner), 200)
	if !slices.Equal(after.Tags, append(slices.Clone(before.Tags), "网球")) || *after.ExpectedHourlyRateCents != *before.ExpectedHourlyRateCents {
		t.Fatal(after)
	}
	expectListingRows(t, db, [3]int{1, len(after.Tags), 1})
}

func TestDeleteConversationLeavesDiscussionAccessible(t *testing.T) {
	h, db := bookingConsoleRouter(t)
	first, _ := profileAccount(t, h, "discussion-first@example.test")
	second, secondID := profileAccount(t, h, "discussion-second@example.test")
	d := paidDiscussion(t, h, db, first, second, secondID)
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
	readBuyRequest(t, callBuyRequest(h, "PATCH", draftPath, `{"title":"设计方案点评","details":"讨论作品","meeting_mode":"online"}`, guest), 200)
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
