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
	res, err := s.Send(ctx, a, id, SendInput{"two", "加个网球标签，后天下午有空"})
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
	save := ActionInput{"save", "save_seller_profile", currentVersionData(t, s, a, id)}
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
	save.Data = currentVersionData(t, s, a, id)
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
	e := sellerPanel(t, s, a, id)
	if e.Pending != nil || len(e.Current.Availabilities) != 2 || e.Current.Availabilities[0].ID != blocked.ID {
		t.Fatal(e)
	}
	d, err := s.Get(ctx, a, id)
	var snapshot struct{ Current, Preview []string }
	if err != nil || len(d.Messages.Items) != 4 || json.Unmarshal(d.Messages.Items[1].Cards[0].Data, &snapshot) != nil || len(snapshot.Current) != 1 || len(snapshot.Preview) != 2 {
		t.Fatal(d, err)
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
	if _, err := s.Act(ctx, a, id, ActionInput{"save", "save_seller_profile", currentVersionData(t, s, a, id)}); !errors.Is(err, calendar.ErrAvailabilityConflict) {
		t.Fatal(err)
	}
	if e := sellerPanel(t, s, a, id); e.Conflict != "availability_changes" || e.Pending == nil {
		t.Fatal(e)
	}
	act(t, s, a, id, "restage", "edit_seller_preview", fmt.Sprintf(`{"replace":true,"availability_changes":[{"op":"remove","id":%d,"scope":"series"}]}`, weekly.ID))
	act(t, s, a, id, "save", "save_seller_profile", string(currentVersionData(t, s, a, id)))
	if e := sellerPanel(t, s, a, id); len(e.Current.Availabilities) != 0 {
		t.Fatal(e)
	}
	guest, token, err := s.Create(ctx, Actor{}, TimeListing)
	if err != nil || len(guest.PinnedCards) != 0 {
		t.Fatal(guest, err)
	}
	save := ActionInput{"x", "save_seller_profile", json.RawMessage(`{}`)}
	if _, err := s.Act(ctx, Actor{GuestTokens: []string{token}}, guest.Conversation.ID, save); !errors.Is(err, auth.ErrUnauthorized) {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, Actor{UserID: a.UserID + 1}, id, save); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}
