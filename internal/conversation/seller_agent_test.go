package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/llm"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

func setupSeller(t *testing.T) (*Service, *sql.DB, Actor, int64) {
	t.Helper()
	s, db, actor := conversationDB(t)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	input := profile.Identity{Handle: "QIU", Nickname: "小邱", City: "杭州", Gender: "female", Avatar: "https://example.test/q.jpg"}
	if err := profile.CreateInTx(t.Context(), tx, actor.UserID, input, time.Now()); err != nil {
		t.Fatal(err)
	}
	err = tx.Commit()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Hour).Add(24 * time.Hour)
	_, err = profile.NewService(db).CreateListing(t.Context(), actor.UserID, profile.ListingInput{
		ListingFields:  profile.ListingFields{Tags: []string{"摄影"}, ExpectedHourlyRateCents: new(int64(12300))},
		Availabilities: []calendar.AvailabilityInput{{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "DELETE FROM calendar_availabilities WHERE user_id=?", actor.UserID); err != nil {
		t.Fatal(err)
	}
	id := openChat(t, s, actor, TimeListing).Conversation.ID
	return s, db, actor, id
}

func sellerPanel(t *testing.T, s *Service, a Actor, id int64) sellerprofile.Editor {
	t.Helper()
	d, err := s.Get(t.Context(), a, id)
	if err != nil || len(d.PinnedCards) != 1 || d.PinnedCards[0].Type != "seller_profile" {
		t.Fatal(d, err)
	}
	var e sellerprofile.Editor
	if err := json.Unmarshal(d.PinnedCards[0].Data, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestSellerCombinedPreviewRollbackRepairAndSave(t *testing.T) {
	s, db, a, id := setupSeller(t)
	ctx := t.Context()
	start := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	end := start.Add(2 * time.Hour)
	payload := fmt.Sprintf(`{"reply":"网球和开放时段已暂存","tag_changes":{"add":["网球"]},"availability_changes":[{"op":"add","start_at":%q,"end_at":%q}]}`, start.Format(time.RFC3339), end.Format(time.RFC3339))
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) { return modelAnswer(payload), nil })
	res, err := s.Send(ctx, a, id, SendInput{ClientMessageID: "two", Text: "加个网球标签，后天下午有空"})
	if err != nil || res.Reply == nil || len(res.Reply.Cards) != 2 {
		t.Fatal(res, err)
	}
	before := sellerPanel(t, s, a, id)
	if !slices.Equal(before.Preview.Tags, []string{"摄影", "网球"}) || len(before.Preview.Availabilities) != 1 || len(before.Current.Availabilities) != 0 || before.Pending == nil {
		t.Fatal(before)
	}
	blocked, err := calendar.NewService(db).Create(ctx, a.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: end}})
	if err != nil {
		t.Fatal(err)
	}
	save := ActionInput{"save", "save_seller_profile", json.RawMessage(`{}`)}
	if _, err := s.Act(ctx, a, id, save); !errors.Is(err, calendar.ErrAvailabilityConflict) {
		t.Fatal(err)
	}
	after := sellerPanel(t, s, a, id)
	if !slices.Equal(after.Current.Tags, []string{"摄影"}) || after.Pending == nil || len(after.Preview.Availabilities) != 2 {
		t.Fatal(after)
	}
	if _, err := db.Exec("UPDATE profiles SET nickname='新昵称' WHERE user_id=?", a.UserID); err != nil {
		t.Fatal(err)
	}
	if _, err := profile.NewService(db).UpdateListing(ctx, a.UserID, profile.ListingPatch{ExpectedHourlyRateCents: new(int64(12345))}); err != nil {
		t.Fatal(err)
	}
	act(t, s, a, id, "fix", "edit_seller_preview", fmt.Sprintf(`{"availability_changes":[{"op":"update","id":%d,"start_at":%q,"end_at":%q}]}`, before.Preview.Availabilities[0].ID, end.Format(time.RFC3339), end.Add(time.Hour).Format(time.RFC3339)))
	d, err := s.Get(ctx, a, id)
	var snapshot struct{ Current, Preview []string }
	if err != nil || len(d.Messages.Items) != 3 || len(d.Messages.Items[1].Cards) != 2 || json.Unmarshal(d.Messages.Items[1].Cards[0].Data, &snapshot) != nil ||
		!slices.Equal(snapshot.Current, []string{"摄影"}) || !slices.Equal(snapshot.Preview, []string{"摄影", "网球"}) {
		t.Fatal("agent proposal during this session", d, err)
	}
	var savedID int64
	for range 2 {
		result, err := s.Act(ctx, a, id, save)
		if err != nil || savedID != 0 && savedID != result.Message.ID {
			t.Fatal(result, err)
		}
		savedID = result.Message.ID
	}
	p, err := profile.NewService(db).GetByUserID(ctx, a.UserID)
	if err != nil || p.Nickname != "新昵称" || *p.ExpectedHourlyRateCents != 12345 || !slices.Contains(p.Tags, "网球") {
		t.Fatal(p, err)
	}
	records, err := calendar.OpenRecords(ctx, db, a.UserID)
	if err != nil || len(records) != 2 || records[0].ID != blocked.ID || !records[1].StartAt.Equal(end) || !records[1].EndAt.Equal(end.Add(time.Hour)) {
		t.Fatal("saved slots after repair", records, err)
	}
	if _, err := s.Get(ctx, a, id); !errors.Is(err, ErrNotFound) {
		t.Fatal("saved session", err)
	}
}

func TestSellerWeeklyScopeOwnershipAndPublicTags(t *testing.T) {
	s, db, a, id := setupSeller(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Hour)
	c := calendar.NewService(db)
	weekly, err := c.Create(ctx, a.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}, Repeat: calendar.Weekly})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		data string
		want error
	}{
		{`{"tag_changes":{"remove":["摄影"]}}`, sellerprofile.ErrTags},
		{`{"tag_changes":{"add":["低于 500 元的单不用叫我"]}}`, sellerprofile.ErrPreference},
		{fmt.Sprintf(`{"availability_changes":[{"op":"remove","id":%d,"scope":"once"}]}`, weekly.ID), sellerprofile.ErrWeeklyScope},
		{`{"date_overrides":[{"end_at":"2030-01-04T19:00:00Z","state":"unavailable"}]}`, calendar.ErrInvalidDateOverride},
		{`{"availability_changes":[{"op":"remove","id":999}]}`, calendar.ErrAvailabilityNotFound},
	} {
		if _, err := s.Act(ctx, a, id, ActionInput{"invalid", "edit_seller_preview", json.RawMessage(tc.data)}); !errors.Is(err, tc.want) {
			t.Fatal(tc, err)
		}
	}
	if e := sellerPanel(t, s, a, id); e.Pending != nil || len(e.Current.Availabilities) != 1 {
		t.Fatal(e)
	}
	act(t, s, a, id, "group", "edit_seller_preview", fmt.Sprintf(`{"availability_changes":[{"op":"remove","id":%d,"scope":"series"}]}`, weekly.ID))
	if _, err := c.Update(ctx, a.UserID, weekly.ID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(2 * time.Hour)}, Repeat: calendar.Weekly}); err != nil {
		t.Fatal(err)
	}
	save := ActionInput{"save", "save_seller_profile", json.RawMessage(`{}`)}
	if _, err := s.Act(ctx, Actor{UserID: a.UserID + 1}, id, save); !errors.Is(err, ErrNotFound) {
		t.Fatal("other user saved the seller draft", err)
	}
	if _, err := s.Act(ctx, a, id, save); err != nil {
		t.Fatal("remove edited series", err)
	}
	if records, err := calendar.OpenRecords(ctx, db, a.UserID); err != nil || len(records) != 0 {
		t.Fatal(records, err)
	}
	guest, token, err := s.Create(ctx, Actor{}, TimeListing)
	if err != nil || len(guest.PinnedCards) != 0 {
		t.Fatal(guest, err)
	}
	if _, err := s.Act(ctx, Actor{GuestTokens: []string{token}}, guest.Conversation.ID, save); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatal(err)
	}
}

func TestSellerDatePreviewSavePreservesSeparatelyEditedDates(t *testing.T) {
	s, db, actor, id := setupSeller(t)
	ctx := t.Context()
	cal := calendar.NewService(db)
	start := time.Now().UTC().Truncate(time.Hour).AddDate(0, 0, 2)
	base := calendar.Slot{StartAt: start, EndAt: start.Add(2 * time.Hour)}
	if _, err := cal.Create(ctx, actor.UserID, calendar.AvailabilityInput{Slot: base, Repeat: calendar.Weekly}); err != nil {
		t.Fatal(err)
	}
	closed := calendar.DateOverride{Slot: calendar.Slot{StartAt: start.AddDate(0, 0, 7), EndAt: start.AddDate(0, 0, 7).Add(time.Hour)}, State: calendar.Unavailable}
	payload := func(change calendar.DateOverride, agent bool) string {
		body := map[string]any{"date_overrides": []calendar.DateOverride{change}}
		if agent {
			body["reply"] = "已暂存下周的日期例外。"
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	connectModel(t, s, func(context.Context, llm.Request) (llm.Result, error) { return modelAnswer(payload(closed, true)), nil })
	res, err := s.Send(ctx, actor, id, SendInput{ClientMessageID: "one-date", Text: "下周这个时段的前一小时关掉。"})
	if err != nil || res.Reply == nil || len(res.Reply.Cards) != 1 || res.Reply.Cards[0].Type != "seller_availability" {
		t.Fatal(res, err)
	}
	var snapshot struct{ Current, Preview calendar.Rules }
	if err := json.Unmarshal(res.Reply.Cards[0].Data, &snapshot); err != nil || len(snapshot.Current.DateOverrides) != 0 ||
		!slices.Equal(snapshot.Preview.DateOverrides, []calendar.DateOverride{closed}) {
		t.Fatal(snapshot, err)
	}
	next := calendar.Window{From: closed.StartAt, To: base.EndAt.AddDate(0, 0, 7)}
	own, err := cal.OwnerCalendar(ctx, actor.UserID, next)
	if err != nil || len(own.DateOverrides) != 0 || !slices.Equal(own.AvailableSlots, []calendar.Slot{{StartAt: next.From, EndAt: next.To}}) {
		t.Fatal("before save", own, err)
	}
	other := calendar.DateOverride{Slot: calendar.Slot{StartAt: next.From.AddDate(0, 0, 1), EndAt: next.To.AddDate(0, 0, 1)}, State: calendar.Unavailable}
	act(t, s, actor, id, "second-date", "edit_seller_preview", payload(other, false))
	other.State = calendar.Inherit
	act(t, s, actor, id, "undo-second", "edit_seller_preview", payload(other, false))
	other.State = calendar.Available
	if err := cal.SetDateOverride(ctx, actor.UserID, other); err != nil {
		t.Fatal(err)
	}
	act(t, s, actor, id, "save-dates", "save_seller_profile", "{}")
	own, err = cal.OwnerCalendar(ctx, actor.UserID, calendar.Window{From: next.From, To: other.EndAt})
	if err != nil || !slices.Equal(own.DateOverrides, []calendar.DateOverride{closed, other}) ||
		!slices.Equal(own.AvailableSlots, []calendar.Slot{{StartAt: closed.EndAt, EndAt: next.To}, other.Slot}) {
		t.Fatal("after save", own, err)
	}
}
