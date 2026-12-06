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

	"time-trading-server/internal/calendar"
)

func TestSellerSessionOverwritesSameSlotAndKeepsOtherSlots(t *testing.T) {
	s, db, actor, first := setupSeller(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Hour).Add(48 * time.Hour)
	cal := calendar.NewService(db)
	slot := func(offset int) calendar.AvailabilityInput {
		from := start.Add(time.Duration(offset) * time.Hour)
		return calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: from, EndAt: from.Add(time.Hour)}}
	}
	record, err := cal.Create(ctx, actor.UserID, slot(0))
	if err != nil {
		t.Fatal(err)
	}
	second := openChat(t, s, actor, TimeListing).Conversation.ID
	edit := func(id int64, desired calendar.AvailabilityInput) {
		t.Helper()
		data := fmt.Sprintf(`{"availability_changes":[{"op":"update","id":%d,"start_at":%q,"end_at":%q}]}`, record.ID, desired.StartAt.Format(time.RFC3339), desired.EndAt.Format(time.RFC3339))
		act(t, s, actor, id, "stage", "edit_seller_preview", data)
	}
	edit(first, slot(2))
	edit(second, slot(4))
	additional, err := cal.Create(ctx, actor.UserID, slot(6))
	if err != nil {
		t.Fatal(err)
	}
	if err := cal.Delete(ctx, actor.UserID, record.ID); err != nil {
		t.Fatal(err)
	}
	for i, id := range []int64{first, second} {
		act(t, s, actor, id, "save", "save_seller_profile", `{}`)
		records, err := calendar.OpenRecords(ctx, db, actor.UserID)
		if err != nil || len(records) != 2 || records[0].ID != record.ID || !calendar.SameInput(records[0].AvailabilityInput, slot(2+i*2)) || records[1].ID != additional.ID {
			t.Fatal("saved availability", records, err)
		}
	}
}

func TestSellerSessionExpiryDropsDraftAndBoundsSaveRetries(t *testing.T) {
	s, db, actor, abandoned := setupSeller(t)
	ctx := t.Context()
	buy := openChat(t, s, actor, BuyRequest).Conversation.ID
	saved := openChat(t, s, actor, TimeListing).Conversation.ID
	active := openChat(t, s, actor, TimeListing).Conversation.ID
	act(t, s, actor, abandoned, "stage", "edit_seller_preview", `{"tag_changes":{"add":["待确认"]}}`)
	sent, err := s.Send(ctx, actor, abandoned, SendInput{ClientMessageID: "question", Text: "再聊一次"})
	if err != nil {
		t.Fatal(err)
	}
	save := ActionInput{"save", "save_seller_profile", json.RawMessage(`{}`)}
	if _, err := s.Act(ctx, actor, saved, save); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cutoff := sellerSessionCutoff(now)
	if _, err := db.ExecContext(ctx, "UPDATE conversations SET last_activity_at=? WHERE id IN (?,?)", cutoff, abandoned, buy); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE seller_save_receipts SET saved_at=? WHERE conversation_id=?", cutoff, saved); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{abandoned, saved} {
		if _, err := s.Act(ctx, actor, id, save); !errors.Is(err, ErrNotFound) {
			t.Fatal("expired save", id, err)
		}
	}
	if _, err := s.Reply(ctx, abandoned, sent.Message.ID, func(context.Context, *sql.Tx) (ReplyContent, error) {
		t.Fatal("late reply applied to expired session")
		return ReplyContent{}, nil
	}); !errors.Is(err, ErrNotFound) {
		t.Fatal("late reply", err)
	}
	if err := PruneSellerSessions(ctx, db, now); err != nil {
		t.Fatal(err)
	}
	var rows int
	err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM conversations WHERE id=?1) +
		(SELECT count(*) FROM conversation_messages WHERE conversation_id=?1) +
		(SELECT count(*) FROM seller_profile_previews WHERE conversation_id=?1) +
		(SELECT count(*) FROM seller_save_receipts WHERE conversation_id=?2)`, abandoned, saved).Scan(&rows)
	if err != nil || rows != 0 {
		t.Fatal("expired data retained", rows, err)
	}
	if _, err := s.Get(ctx, actor, buy); err != nil {
		t.Fatal("buyer conversation", err)
	}
	panel := sellerPanel(t, s, actor, active)
	if panel.Pending != nil || !slices.Equal(panel.Current.Tags, []string{"摄影"}) {
		t.Fatal(panel)
	}
}

func TestSellerSessionFailedSaveKeepsDraftAndListingTogether(t *testing.T) {
	s, db, actor, id := setupSeller(t)
	ctx := t.Context()
	start := time.Now().UTC().Truncate(time.Hour).Add(48 * time.Hour)
	end := start.Add(time.Hour)
	cal := calendar.NewService(db)
	blocking, err := cal.Create(ctx, actor.UserID, calendar.AvailabilityInput{Slot: calendar.Slot{StartAt: start, EndAt: end}})
	if err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"tag_changes":{"add":["网球"]},"availability_changes":[{"op":"add","start_at":%q,"end_at":%q}]}`, start.Format(time.RFC3339), end.Format(time.RFC3339))
	act(t, s, actor, id, "stage", "edit_seller_preview", data)
	save := ActionInput{"save", "save_seller_profile", json.RawMessage(`{}`)}
	if _, err := s.Act(ctx, actor, id, save); !errors.Is(err, calendar.ErrAvailabilityConflict) {
		t.Fatal("overlapping slots", err)
	}
	if err := cal.Delete(ctx, actor.UserID, blocking.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER fail_close BEFORE DELETE ON conversations BEGIN SELECT RAISE(ABORT, 'close failed'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, actor, id, save); err == nil {
		t.Fatal("save succeeded despite failed session cleanup")
	}
	panel := sellerPanel(t, s, actor, id)
	if !slices.Equal(panel.Current.Tags, []string{"摄影"}) || len(panel.Current.Availabilities) != 0 || panel.Pending == nil ||
		!slices.Equal(panel.Preview.Tags, []string{"摄影", "网球"}) || len(panel.Preview.Availabilities) != 1 {
		t.Fatal("partial save", panel)
	}
	if _, err := db.ExecContext(ctx, "DROP TRIGGER fail_close"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Act(ctx, actor, id, save); err != nil {
		t.Fatal("retry after rollback", err)
	}
	if _, err := s.Get(ctx, actor, id); !errors.Is(err, ErrNotFound) {
		t.Fatal("saved session is still accessible", err)
	}
	fresh := openChat(t, s, actor, TimeListing)
	published := sellerPanel(t, s, actor, fresh.Conversation.ID)
	if published.Pending != nil || !slices.Equal(published.Current.Tags, panel.Preview.Tags) || len(published.Current.Availabilities) != 1 {
		t.Fatal("retried save", published)
	}
}
