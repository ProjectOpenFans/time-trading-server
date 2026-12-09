package httpapi

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/conversation"
)

const chatsPath = "/api/conversations"
const testMessage = `{"client_message_id":"local-1","text":"约周末吗？"}`

func conversationRouter(t *testing.T) (http.Handler, *conversation.Service, *sql.DB) {
	t.Helper()
	h, db := authRouter(t, false)
	service := conversation.NewService(db)
	return h, service, db
}

func chatRequest(h http.Handler, method, path, body string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for _, c := range cookies {
		req.AddCookie(c)
	}
	response := httptest.NewRecorder()
	h.ServeHTTP(response, req)
	return response
}

func chatJSON[T any](t *testing.T, r *httptest.ResponseRecorder, want int) T {
	t.Helper()
	var result T
	if r.Code != want || json.Unmarshal(r.Body.Bytes(), &result) != nil {
		t.Fatalf("HTTP %d: %s", r.Code, r.Body)
	}
	return result
}

func newGuestConversation(t *testing.T, h http.Handler) (conversation.Detail, *http.Cookie) {
	t.Helper()
	r := chatRequest(h, "POST", chatsPath, `{"scene":"buy_request"}`)
	d := chatJSON[conversation.Detail](t, r, 201)
	cookies := r.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly || cookies[0].Path != "/api" || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("guest cookie: %+v", cookies)
	}
	return d, cookies[0]
}

func conversationDraft(t *testing.T, d conversation.Detail) buyrequest.BuyRequest {
	t.Helper()
	var draft buyrequest.BuyRequest
	if len(d.PinnedCards) != 1 || json.Unmarshal(d.PinnedCards[0].Data, &draft) != nil || draft.ID == 0 {
		t.Fatalf("missing draft: %+v", d)
	}
	return draft
}

func TestGuestConversationClaimAndDeviceIsolation(t *testing.T) {
	h, _, _ := conversationRouter(t)
	d, guest := newGuestConversation(t, h)
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	draftPath := fmt.Sprintf("/%d", conversationDraft(t, d).ID)
	r := chatRequest(h, "POST", chatsPath, `{"scene":"time_listing"}`, guest)
	listing := chatJSON[conversation.Detail](t, r, 201)
	if len(r.Result().Cookies()) != 0 || len(listing.PinnedCards) != 0 {
		t.Fatal(r.Body)
	}
	sent := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, guest), 200)
	if sent.Reply != nil {
		t.Fatal(sent)
	}
	readBuyRequest(t, callBuyRequest(h, "PATCH", draftPath, `{"private_notes":"仅买家可看","expected_total_price_cents":30000}`, guest), 200)
	standalone := callBuyRequest(h, "POST", "", "{}", guest)
	separate := readBuyRequest(t, standalone, 201)
	legacyGuest := standalone.Result().Cookies()[0]
	separatePath := fmt.Sprintf("/%d", separate.ID)
	other, otherGuest := newGuestConversation(t, h)
	otherPath := fmt.Sprintf("%s/%d", chatsPath, other.Conversation.ID)
	expectAuthError(t, chatRequest(h, "GET", path, "", otherGuest), 404, "conversation_not_found")
	expectAuthError(t, callBuyRequest(h, "GET", draftPath, "", otherGuest), 404, "buy_request_not_found")

	registered := chatRequest(h, "POST", "/api/auth/register", signUpBody, guest, legacyGuest)
	account := chatJSON[struct{ User auth.User }](t, registered, 201)
	cookies := registered.Result().Cookies()
	if len(cookies) != 2 || cookies[0].Name != sessionCookie || cookies[1].Name != guest.Name || cookies[1].MaxAge >= 0 {
		t.Fatal(cookies)
	}
	onSecondDevice := expectCookie(t, chatRequest(h, "POST", "/api/auth/login", signInBody), 200, 2592000, false)
	recovered := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", onSecondDevice), 200)
	draft := conversationDraft(t, recovered)
	if recovered.SelfParticipantID != d.SelfParticipantID || recovered.Participants[0].Kind != "user" || len(recovered.Messages.Items) != 1 ||
		recovered.Messages.Items[0].SenderParticipantID != d.SelfParticipantID || recovered.Messages.Items[0].ID != sent.Message.ID ||
		draft.BuyerID == nil || *draft.BuyerID != account.User.ID || draft.PrivateNotes != "仅买家可看" {
		t.Fatal(recovered, draft)
	}
	chatJSON[conversation.Detail](t, chatRequest(h, "GET", fmt.Sprintf("%s/%d", chatsPath, listing.Conversation.ID), "", onSecondDevice), 200)
	readBuyRequest(t, callBuyRequest(h, "GET", draftPath, "", onSecondDevice), 200)
	expectAuthError(t, callBuyRequest(h, "GET", separatePath, "", onSecondDevice), 404, "buy_request_not_found")
	readBuyRequest(t, callBuyRequest(h, "GET", separatePath, "", legacyGuest), 200)
	expectAuthError(t, chatRequest(h, "GET", path, "", guest), 404, "conversation_not_found")
	expectAuthError(t, callBuyRequest(h, "GET", draftPath, "", guest), 404, "buy_request_not_found")
	expectAuthError(t, chatRequest(h, "GET", otherPath, "", onSecondDevice), 404, "conversation_not_found")
	chatJSON[conversation.Detail](t, chatRequest(h, "GET", otherPath, "", otherGuest), 200)

	secondAccount, _ := profileAccount(t, h, "other@example.test")
	expectAuthError(t, chatRequest(h, "GET", path, "", secondAccount, guest), 404, "conversation_not_found")
	login := chatRequest(h, "POST", "/api/auth/login", signInBody, otherGuest)
	if login.Code != 200 {
		t.Fatal(login.Body)
	}
	chatJSON[conversation.Detail](t, chatRequest(h, "GET", otherPath, "", onSecondDevice), 200)
	expectAuthError(t, chatRequest(h, "GET", otherPath, "", otherGuest), 404, "conversation_not_found")
}

func TestGuestClaimFailureRollsBackAuthenticationAndDraft(t *testing.T) {
	for _, endpoint := range []string{"register", "login"} {
		t.Run(endpoint, func(t *testing.T) {
			h, _, db := conversationRouter(t)
			users, sessions := 0, 0
			body := signUpBody
			if endpoint == "login" {
				expectCookie(t, chatRequest(h, "POST", "/api/auth/register", signUpBody), 201, 2592000, false)
				users, sessions = 1, 1
				body = signInBody
			}
			d, guest := newGuestConversation(t, h)
			_, err := db.Exec(`CREATE TRIGGER fail_claim BEFORE UPDATE OF kind ON conversation_participants
				BEGIN SELECT RAISE(ABORT,'test claim failure'); END`)
			if err != nil {
				t.Fatal(err)
			}
			expectAuthError(t, chatRequest(h, "POST", "/api/auth/"+endpoint, body, guest), 500, "internal_error")
			expectRowCounts(t, db, users, sessions)
			path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
			after := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", guest), 200)
			if after.Participants[0].Kind != "guest" || conversationDraft(t, after).BuyerID != nil {
				t.Fatal(after)
			}
			if _, err := db.Exec("DROP TRIGGER fail_claim"); err != nil {
				t.Fatal(err)
			}
			retry := chatRequest(h, "POST", "/api/auth/"+endpoint, body, guest)
			if retry.Code != 200 && retry.Code != 201 {
				t.Fatal(retry.Body)
			}
			expectAuthError(t, chatRequest(h, "GET", path, "", guest), 404, "conversation_not_found")
		})
	}
}

func negotiateTestBooking(t *testing.T, h http.Handler, db *sql.DB, buyer, seller *http.Cookie, sellerID int64) httpBooking {
	t.Helper()
	enableTestCalendar(t, h, seller)
	slot := futureWindow()
	expectAvailability(t, profileRequest(h, "POST", availabilityPath, availabilityBody(slot), seller, ""), 201, slot)
	return expectHTTPBooking(t, recordedBooking(t, h, db, bookingBody(t, h, buyer, sellerID, slot), buyer), 200, booking.Negotiating)
}

func finalizeTestBooking(t *testing.T, h http.Handler, buyer, seller *http.Cookie, b httpBooking) httpBooking {
	t.Helper()
	b = signFirst(t, h, seller, b)
	return expectHTTPBooking(t, profileRequest(h, "POST", fmt.Sprintf("%s/%d/contract-versions/1/accept", bookingsPath, b.ID), versionBody(b.Version), buyer, ""), 200, booking.AwaitingPayment)
}

func paidDiscussion(t *testing.T, h http.Handler, db *sql.DB, buyer, seller *http.Cookie, sellerID int64) conversation.Detail {
	t.Helper()
	held := finalizeTestBooking(t, h, buyer, seller, negotiateTestBooking(t, h, db, buyer, seller, sellerID))
	paid := simulateBookingPayment(t, h, buyer, held)
	return chatJSON[conversation.Detail](t, chatRequest(h, "GET", fmt.Sprintf("%s/%d", chatsPath, *paid.ChatConversationID), "", buyer), 200)
}

func TestDiscussionHTTPMembershipAndMessageContract(t *testing.T) {
	h, db := bookingConsoleRouter(t)
	a, _ := profileAccount(t, h, "first@example.test")
	b, second := profileAccount(t, h, "second@example.test")
	outside, _ := profileAccount(t, h, "outside@example.test")
	d := paidDiscussion(t, h, db, a, b, second)
	path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
	expectAuthError(t, chatRequest(h, "POST", chatsPath, `{"scene":"discussion"}`, a), 400, "invalid_request")
	expectAuthError(t, chatRequest(h, "POST", chatsPath, `{"scene":"time_listing","participants":[1,2]}`, a), 400, "invalid_request")
	for _, target := range []string{path, path + "/messages"} {
		expectAuthError(t, chatRequest(h, "GET", target, "", outside), 404, "conversation_not_found")
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", testMessage, outside), 404, "conversation_not_found")
	expectAuthError(t, chatRequest(h, "GET", path, "", &http.Cookie{Name: sessionCookie, Value: "expired"}), 401, "unauthorized")
	for _, body := range []string{
		`{"client_message_id":"x","text":"hello","sender_participant_id":1}`,
		`{"client_message_id":"x","text":"hello","cards":[]}`,
		`{"client_message_id":"x","text":" "}`,
	} {
		expectAuthError(t, chatRequest(h, "POST", path+"/messages", body, a), 400, "invalid_request")
	}
	firstSend := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, a), 200)
	retry := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, a), 200)
	if firstSend.Message.ID != retry.Message.ID || firstSend.Message.SenderParticipantID != d.SelfParticipantID {
		t.Fatal(firstSend, retry)
	}
	expectAuthError(t, chatRequest(h, "POST", path+"/messages", strings.Replace(testMessage, "周末", "周一", 1), a), 409, "message_id_conflict")
	reply := chatJSON[conversation.SendResult](t, chatRequest(h, "POST", path+"/messages", testMessage, b), 200)
	if reply.Message.ID == firstSend.Message.ID || reply.Message.SenderParticipantID == d.SelfParticipantID {
		t.Fatal(reply)
	}
	incremental := chatJSON[conversation.MessagePage](t, chatRequest(h, "GET", fmt.Sprintf("%s/messages?after_id=%d", path, firstSend.Message.ID), "", a), 200)
	if len(incremental.Items) != 1 || incremental.Items[0].ID != reply.Message.ID {
		t.Fatal(incremental)
	}
	expectAuthError(t, chatRequest(h, "GET", path+"/messages?before_id=4&after_id=2", "", a), 400, "invalid_request")
	for _, query := range []string{"limit=51", "after_id=-1", "limit=1&limit=2"} {
		expectAuthError(t, chatRequest(h, "GET", path+"/messages?"+query, "", a), 400, "invalid_request")
	}
	fromStart := chatJSON[conversation.MessagePage](t, chatRequest(h, "GET", path+"/messages?after_id=0&limit=1", "", b), 200)
	if !fromStart.HasMore || len(fromStart.Items) != 1 || fromStart.Items[0].ID != firstSend.Message.ID || fromStart.Room == nil || fromStart.Room.BookingStatus != "scheduled" {
		t.Fatal(fromStart)
	}
	expectAuthError(t, chatRequest(h, "GET", path, ""), 401, "unauthorized")
	read := func(mid int64) int64 {
		t.Helper()
		return chatJSON[map[string]int64](t, chatRequest(h, "PUT", path+"/read", fmt.Sprintf(`{"last_read_message_id":%d}`, mid), b), 200)["last_read_message_id"]
	}
	if read(reply.Message.ID) != reply.Message.ID || read(firstSend.Message.ID) != reply.Message.ID {
		t.Fatal("read position moved backwards")
	}
	page := chatJSON[struct{ Items []conversation.Summary }](t, chatRequest(h, "GET", chatsPath+"?scene=discussion", "", b), 200)
	if len(page.Items) != 1 || page.Items[0].ID != d.Conversation.ID {
		t.Fatal(page)
	}
}

func TestGuestTabsListAndClaimBothCredentials(t *testing.T) {
	h, _, _ := conversationRouter(t)
	first, tabA := newGuestConversation(t, h)
	second, tabB := newGuestConversation(t, h)
	if tabA.Name == tabB.Name {
		t.Fatal("parallel first tabs would overwrite a cookie")
	}
	type page struct {
		Items []conversation.Summary
		Next  *string `json:"next_cursor"`
	}
	const query = chatsPath + "?scene=buy_request&limit=1"
	latest := chatJSON[page](t, chatRequest(h, "GET", query, "", tabA, tabB), 200)
	if len(latest.Items) != 1 || latest.Items[0].ID != second.Conversation.ID || latest.Next == nil {
		t.Fatal(latest)
	}
	older := chatJSON[page](t, chatRequest(h, "GET", query+"&cursor="+url.QueryEscape(*latest.Next), "", tabA, tabB), 200)
	if len(older.Items) != 1 || older.Items[0].ID != first.Conversation.ID || older.Next != nil {
		t.Fatal(older)
	}
	r := chatRequest(h, "POST", "/api/auth/register", signUpBody, tabA, tabB)
	cookies := r.Result().Cookies()
	if r.Code != 201 || len(cookies) != 3 {
		t.Fatal(r.Body, cookies)
	}
	for _, d := range []conversation.Detail{first, second} {
		path := fmt.Sprintf("%s/%d", chatsPath, d.Conversation.ID)
		claimed := chatJSON[conversation.Detail](t, chatRequest(h, "GET", path, "", cookies[0]), 200)
		if conversationDraft(t, claimed).BuyerID == nil {
			t.Fatal(claimed)
		}
		expectAuthError(t, chatRequest(h, "GET", path, "", tabA, tabB), 404, "conversation_not_found")
	}
}
