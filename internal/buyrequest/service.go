package buyrequest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
)

type Service struct {
	db        *sql.DB
	calendars *calendar.Service
	now       func() time.Time
}

func NewService(db *sql.DB, calendars *calendar.Service) *Service {
	return &Service{db: db, calendars: calendars, now: time.Now}
}

func commitRequest(tx *sql.Tx, request BuyRequest) (BuyRequest, error) {
	if err := tx.Commit(); err != nil {
		return BuyRequest{}, err
	}
	return request, nil
}

func (s *Service) Create(ctx context.Context, owner Owner, patch Patch) (BuyRequest, string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BuyRequest{}, "", err
	}
	defer tx.Rollback()
	now := s.now().UTC().Truncate(time.Second)
	r := BuyRequest{Status: Draft, CreatedAt: now, UpdatedAt: now, TimeWindows: []calendar.Slot{}}
	var issued string
	if owner.UserID > 0 {
		r.BuyerID = &owner.UserID
		err = tx.QueryRowContext(ctx, "INSERT INTO buy_requests (buyer_id, created_at, updated_at) VALUES (?, ?, ?) RETURNING id",
			owner.UserID, now.Unix(), now.Unix()).Scan(&r.ID)
	} else {
		issued = rand.Text()
		newHash := auth.GuestTokenHash(issued)
		var stored string
		err = tx.QueryRowContext(ctx, `INSERT INTO buy_requests (guest_hash, created_at, updated_at)
			VALUES (coalesce((SELECT guest_hash FROM buy_requests WHERE `+guestFilter+` ORDER BY guest_hash LIMIT 1), ?), ?, ?)
			RETURNING id, guest_hash`, owner.guestHashes(), newHash, now.Unix(), now.Unix()).Scan(&r.ID, &stored)
		if stored != newHash {
			issued = ""
		}
	}
	if err != nil {
		return BuyRequest{}, "", err
	}
	if err := saveDraft(ctx, tx, &r, patch); err != nil {
		return BuyRequest{}, "", err
	}
	if err := tx.Commit(); err != nil {
		return BuyRequest{}, "", err
	}
	return r, issued, nil
}

func saveDraft(ctx context.Context, tx *sql.Tx, r *BuyRequest, patch Patch) error {
	if err := patch.apply(r); err != nil {
		return err
	}
	if patch.TargetUserID.Set && r.TargetUserID != nil {
		exists, err := profile.Exists(ctx, tx, *r.TargetUserID)
		if err != nil {
			return err
		}
		if !exists {
			return ErrTarget
		}
	}
	if patch.TimeWindows.Set {
		if _, err := tx.ExecContext(ctx, "DELETE FROM buy_request_time_windows WHERE buy_request_id = ?", r.ID); err != nil {
			return err
		}
		for _, slot := range r.TimeWindows {
			if _, err := tx.ExecContext(ctx, "INSERT INTO buy_request_time_windows (buy_request_id, start_at, end_at) VALUES (?, ?, ?)",
				r.ID, slot.StartAt.Unix(), slot.EndAt.Unix()); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE buy_requests SET target_user_id = ?, title = ?, details = ?, counterparty_requirements = ?,
		expected_total_price_cents = ?, duration_minutes = ?, meeting_mode = ?, location = ?, private_notes = ? WHERE id = ?`,
		r.TargetUserID, r.Title, r.Details, r.CounterpartyRequirements, r.ExpectedTotalPriceCents, r.DurationMinutes,
		r.MeetingMode, r.Location, r.PrivateNotes, r.ID)
	return err
}

func lockOwned(ctx context.Context, tx *sql.Tx, owner Owner, id int64, now time.Time) (BuyRequest, error) {
	return lockRequest(ctx, tx, now, "id = ? AND "+ownerFilter, id, owner.UserID, owner.guestHashes())
}

func lockRequest(ctx context.Context, tx *sql.Tx, now time.Time, filter string, args ...any) (BuyRequest, error) {
	row := tx.QueryRowContext(ctx, `UPDATE buy_requests
		SET updated_at = CASE WHEN published_at IS NULL THEN max(updated_at, ?) ELSE updated_at END WHERE `+filter+" RETURNING "+columns,
		append([]any{now.Unix()}, args...)...)
	return readRequest(ctx, tx, row)
}

func (s *Service) Update(ctx context.Context, owner Owner, id int64, patch Patch) (BuyRequest, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BuyRequest{}, err
	}
	defer tx.Rollback()
	r, err := lockOwned(ctx, tx, owner, id, s.now())
	if err != nil {
		return BuyRequest{}, err
	}
	var conversationID int64
	err = tx.QueryRowContext(ctx, "SELECT conversation_id FROM buy_request_conversations WHERE buy_request_id=?", id).Scan(&conversationID)
	switch {
	case err == nil:
		editor, editErr := s.EditConversation(ctx, tx, conversationID, r, EditorChanges{Draft: patch})
		if editErr != nil {
			return BuyRequest{}, editErr
		}
		r = editor.BuyRequest
		err = recordDirectEdit(ctx, tx, conversationID, editor.Update, s.now())
	case errors.Is(err, sql.ErrNoRows):
		r, err = editDraft(ctx, tx, r, patch)
	}
	if err != nil {
		return BuyRequest{}, err
	}
	return commitRequest(tx, r)
}

func editDraft(ctx context.Context, tx *sql.Tx, r BuyRequest, patch Patch) (BuyRequest, error) {
	if r.Status == Published {
		return BuyRequest{}, ErrPublished
	}
	if err := saveDraft(ctx, tx, &r, patch); err != nil {
		return BuyRequest{}, err
	}
	return r, nil
}

func (s *Service) validatePublish(ctx context.Context, tx *sql.Tx, buyerID int64, r BuyRequest, now time.Time) error {
	if field := requiredPublishField(buyerID, r); field != "" {
		return field
	}
	return s.validateWindows(ctx, tx, r, now)
}

func requiredPublishField(buyerID int64, r BuyRequest) FieldError {
	if r.TargetUserID != nil && *r.TargetUserID == buyerID {
		return ErrTarget
	}
	if r.Title == "" {
		return ErrTitle
	}
	if r.MeetingMode == "offline" && r.Location == "" {
		return ErrLocation
	}
	return ""
}

func (s *Service) validateWindows(ctx context.Context, tx *sql.Tx, r BuyRequest, now time.Time) error {
	if len(r.TimeWindows) == 0 {
		return nil
	}
	requiredMinutes := int64(1)
	if r.DurationMinutes != nil {
		requiredMinutes = *r.DurationMinutes
	}
	cutoff := calendar.CeilToMinute(now)
	for _, slot := range r.TimeWindows {
		if slot.StartAt.Before(cutoff) {
			slot.StartAt = cutoff
		}
		if (slot.EndAt.Unix()-slot.StartAt.Unix())/60 < requiredMinutes {
			continue
		}
		if r.TargetUserID == nil {
			return nil
		}
		ok, err := s.calendars.HasAvailableMinutes(ctx, tx, *r.TargetUserID,
			calendar.Window{From: slot.StartAt, To: slot.EndAt}, requiredMinutes)
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
	}
	return ErrWindows
}

func (s *Service) Publish(ctx context.Context, owner Owner, id int64) (BuyRequest, error) {
	if owner.UserID <= 0 {
		return BuyRequest{}, ErrUnauthorized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return BuyRequest{}, err
	}
	defer tx.Rollback()
	r, err := lockOwned(ctx, tx, owner, id, s.now())
	if err != nil {
		return BuyRequest{}, err
	}
	if r.Status == Published {
		return commitRequest(tx, r)
	}
	editor := Editor{BuyRequest: r}
	var conversationID int64
	err = tx.QueryRowContext(ctx, "SELECT conversation_id FROM buy_request_conversations WHERE buy_request_id=?", r.ID).Scan(&conversationID)
	switch {
	case err == nil:
		editor, err = s.ReadEditor(ctx, tx, conversationID, r, s.now())
	case errors.Is(err, sql.ErrNoRows):
		editor.Pricing, err = initialPricing(r, nil)
	}
	if err != nil {
		return BuyRequest{}, err
	}
	r, err = s.publishInTx(ctx, tx, owner.UserID, editor)
	if err != nil {
		return BuyRequest{}, err
	}
	return commitRequest(tx, r)
}

func (s *Service) publishInTx(ctx context.Context, tx *sql.Tx, buyerID int64, editor Editor) (BuyRequest, error) {
	r := editor.BuyRequest
	r.DurationMinutes = editor.Pricing.DurationMinutes
	r.ExpectedTotalPriceCents = editor.Pricing.ExpectedTotalPriceCents
	now := s.now().UTC()
	if err := s.validatePublish(ctx, tx, buyerID, r, now); err != nil {
		return BuyRequest{}, err
	}
	r.PublishedTerms = &PublishedTerms{
		HourlyRateCents: editor.Pricing.HourlyRateCents, PricingBasis: editor.Pricing.Basis,
		RateSource: editor.Pricing.RateSource, PricingConfirmed: editor.Pricing.Confirmed, TimeConfirmed: editor.TimeSelection.Confirmed,
	}
	terms, err := json.Marshal(r.PublishedTerms)
	if err != nil {
		return BuyRequest{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE buy_requests SET buyer_id=?1, guest_hash=NULL, published_at=?2, updated_at=?2,
		duration_minutes=?3, expected_total_price_cents=?4, published_terms=?5 WHERE id=?6`,
		buyerID, now.Unix(), r.DurationMinutes, r.ExpectedTotalPriceCents, string(terms), r.ID)
	if err != nil {
		return BuyRequest{}, err
	}
	r.BuyerID = &buyerID
	r.Status = Published
	r.UpdatedAt = now.Truncate(time.Second)
	r.PublishedAt = new(r.UpdatedAt)
	return r, nil
}

func (s *Service) Delete(ctx context.Context, owner Owner, id int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	r, err := lockOwned(ctx, tx, owner, id, s.now())
	if err != nil {
		return err
	}
	if r.Status == Draft {
		if _, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id =
			(SELECT conversation_id FROM buy_request_conversations WHERE buy_request_id=?)`, id); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM buy_requests WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}
