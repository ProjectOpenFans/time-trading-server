package conversation

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"time-trading-server/internal/buyrequest"
)

type recordedUpdate struct {
	Object  string
	Actor   string
	Action  string
	Changes json.RawMessage
}

type recordedEntry struct {
	ID      int64           `json:"message_id"`
	Text    string          `json:"text"`
	ReplyTo *int64          `json:"reply_to_id"`
	Update  *recordedUpdate `json:"state_update"`
	State   []Card          `json:"current_state"`
	Cards   json.RawMessage `json:"cards"`
}

func sendTurn(t *testing.T, s *Service, a Actor, id int64, key, text string) SendResult {
	t.Helper()
	got, err := s.Send(t.Context(), a, id, SendInput{ClientMessageID: key, Text: text})
	if err != nil || got.Reply == nil {
		t.Fatalf("turn %q: reply=%v err=%v", text, got.Reply, err)
	}
	return got
}

func nextHistory(t *testing.T, s *Service, a Actor, id int64) []json.RawMessage {
	t.Helper()
	input, err := s.saveUserMessage(t.Context(), a, id, SendInput{ClientMessageID: "inspect", Text: "核对面板"})
	if err != nil {
		t.Fatal(err)
	}
	_, history, err := s.replyHistory(t.Context(), a, id, input.message.ID)
	if err != nil {
		t.Fatal(err)
	}
	return history
}

func readModelMessage(t *testing.T, raw json.RawMessage) (string, string) {
	t.Helper()
	var message struct{ Role, Content string }
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatal(err)
	}
	return message.Role, message.Content
}

func readEntry(t *testing.T, raw json.RawMessage) (string, recordedEntry) {
	t.Helper()
	role, content := readModelMessage(t, raw)
	var entry recordedEntry
	if err := json.Unmarshal([]byte(content), &entry); err != nil || entry.Cards != nil {
		t.Fatalf("invalid history content: %s (%v)", content, err)
	}
	return role, entry
}

func requireUpdate(t *testing.T, raw json.RawMessage, id int64, object, actor, action string) json.RawMessage {
	t.Helper()
	role, entry := readEntry(t, raw)
	u := entry.Update
	if role != "user" || entry.ID != id || entry.Text != "" || entry.ReplyTo != nil || entry.State != nil ||
		u == nil || u.Object != object || u.Actor != actor || u.Action != action {
		t.Fatalf("unexpected state update: %s", raw)
	}
	return u.Changes
}

func requireJSON(t *testing.T, actual json.RawMessage, expected string) {
	t.Helper()
	decode := func(raw []byte) any {
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("invalid JSON %q: %v", raw, err)
		}
		return value
	}
	if !reflect.DeepEqual(decode(actual), decode([]byte(expected))) {
		t.Fatalf("got %s, want %s", actual, expected)
	}
}

func TestFirstHistoryContainsAuthorizedPanel(t *testing.T) {
	check := func(t *testing.T, s *Service, a Actor, id int64) {
		t.Helper()
		panel, err := s.Get(t.Context(), a, id)
		if err != nil || len(panel.PinnedCards) != 1 {
			t.Fatal(panel, err)
		}
		history := nextHistory(t, s, a, id)
		if len(history) != 1 {
			t.Fatalf("opening the editor created history: %s", history)
		}
		role, entry := readEntry(t, history[0])
		card := panel.PinnedCards[0]
		if role != "user" || len(entry.State) != 1 || entry.State[0].Type != card.Type {
			t.Fatal("first snapshot is missing the authorized editor")
		}
		var panelData map[string]any
		decoder := json.NewDecoder(bytes.NewReader(card.Data))
		decoder.UseNumber()
		if err := decoder.Decode(&panelData); err != nil {
			t.Fatal(err)
		}
		switch card.Type {
		case BuyRequest:
			delete(panelData["time_selection"].(map[string]any), "target_seller")
		case "seller_profile":
			current := panelData["current"].(map[string]any)
			if current["availabilities"] == nil || current["date_overrides"] == nil {
				t.Fatal("public rules missing from the seller panel")
			}
			delete(current, "availabilities")
			delete(current, "date_overrides")
		}
		want, err := json.Marshal(panelData)
		if err != nil {
			t.Fatal(err)
		}
		requireJSON(t, entry.State[0].Data, string(want))
		_, leaked, err := s.replyHistory(t.Context(), Actor{UserID: a.UserID + 1}, id, 0)
		if !errors.Is(err, ErrNotFound) || len(leaked) != 0 {
			t.Fatal("another user could read editor history", err)
		}
	}
	t.Run("new buyer draft", func(t *testing.T) {
		s, _, a := conversationDB(t)
		check(t, s, a, openChat(t, s, a, BuyRequest).Conversation.ID)
	})
	t.Run("existing seller profile", func(t *testing.T) {
		s, _, a, id := setupSeller(t)
		check(t, s, a, id)
	})
}

func TestSlowReplyRecordsOnlyTheAppliedEdit(t *testing.T) {
	s, _, a := conversationDB(t)
	id := openChat(t, s, a, BuyRequest).Conversation.ID
	act(t, s, a, id, "budget", "edit_pricing", `{"expected_total_price_cents":50000}`)
	wait, release := holdFirstReply(t, s, `{"reply":"已修改。","pricing":{"expected_total_price_cents":80000},"draft_changes":{"details":"约聊作品集"}}`)
	type outcome struct {
		result SendResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := s.Send(t.Context(), a, id, SendInput{ClientMessageID: "slow", Text: "改成八百，讨论作品集"})
		done <- outcome{result, err}
	}()
	wait()
	confirmed := act(t, s, a, id, "confirm", "confirm_pricing", `{}`)
	release()
	got := <-done
	if got.err != nil || got.result.Reply == nil {
		t.Fatal(got)
	}
	history := nextHistory(t, s, a, id)
	if len(history) != 8 {
		t.Fatal(len(history))
	}
	requireJSON(t, requireUpdate(t, history[3], confirmed.Message.ID, BuyRequest, "user", "confirm_pricing"), `{"pricing":{"confirmed":{"from":false,"to":true}}}`)
	requireJSON(t, requireUpdate(t, history[6], got.result.Reply.ID, BuyRequest, "agent", "edit_draft"), `{"details":{"from":"","to":"约聊作品集"}}`)
	_, snapshot := readEntry(t, history[7])
	var saved buyrequest.Editor
	if err := json.Unmarshal(snapshot.State[0].Data, &saved); err != nil || !saved.Pricing.Confirmed || saved.Pricing.ExpectedTotalPriceCents == nil || *saved.Pricing.ExpectedTotalPriceCents != 50000 {
		t.Fatal(saved, err)
	}
}
