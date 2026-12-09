package buyrequest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/tradeprice"
)

type Service struct {
	db        *sql.DB
	calendars *calendar.Service
	now       func() time.Time
}

func NewService(db *sql.DB, calendars *calendar.Service) *Service {
	return NewServiceWithClock(db, calendars, time.Now)
}

func NewServiceWithClock(db *sql.DB, calendars *calendar.Service, now func() time.Time) *Service {
	return &Service{db: db, calendars: calendars, now: now}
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
	r := BuyRequest{Attachments: []Attachment{}, Status: Draft, CreatedAt: now, UpdatedAt: now, TimeWindows: []calendar.Slot{}}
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
	previousTarget := r.TargetUserID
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
	targetChanged := !sameNumber(previousTarget, r.TargetUserID)
	if patch.AttachmentFileIDs.Set || targetChanged {
		b := files.Binding{Purpose: files.Trade, DraftID: r.ID, TargetID: r.TargetUserID}
		if r.BuyerID != nil {
			b.UserID = *r.BuyerID
		}
		ids := files.IDs(r.Attachments)
		if patch.AttachmentFileIDs.Set {
			ids = patch.AttachmentFileIDs.Value
		}
		if targetChanged {
			b.BeforeRetarget = r.Attachments
		}
		items, err := files.Resolve(ctx, tx, b, ids)
		if errors.Is(err, files.ErrInvalid) {
			return ErrAttachments
		}
		if err != nil {
			return err
		}
		r.Attachments = items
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
	attachments, err := json.Marshal(r.Attachments)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE buy_requests SET hourly_rate_cents=?,attachments=?,target_user_id = ?, title = ?, details = ?, counterparty_requirements = ?,
		expected_total_price_cents = ?, duration_minutes = ?, meeting_mode = ?, location = ?, private_notes = ? WHERE id = ?`,
		r.HourlyRateCents, string(attachments), r.TargetUserID, r.Title, r.Details, r.CounterpartyRequirements, r.ExpectedTotalPriceCents, r.DurationMinutes,
		r.MeetingMode, r.Location, r.PrivateNotes, r.ID)
	return err
}

func lockOwned(ctx context.Context, tx *sql.Tx, owner Owner, id int64, now time.Time) (BuyRequest, error) {
	return lockRequest(ctx, tx, now, "id = ? AND "+ownerFilter, id, owner.UserID, owner.guestHashes())
}

func lockRequest(ctx context.Context, tx *sql.Tx, now time.Time, filter string, args ...any) (BuyRequest, error) {
	_, err := tx.ExecContext(ctx, `UPDATE buy_requests SET updated_at = max(updated_at, ?)
        WHERE NOT EXISTS (SELECT 1 FROM buy_request_publications WHERE buy_request_id = buy_requests.id) AND `+filter, append([]any{now.Unix()}, args...)...)
	if err != nil {
		return BuyRequest{}, err
	}
	return readRequest(ctx, tx, tx.QueryRowContext(ctx, "SELECT "+columns+requestFrom+filter, args...))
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
		if editor.Update != nil {
			err = markDirectEdit(ctx, tx, conversationID)
		}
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
	if strings.TrimSpace(r.Details) == "" {
		return ErrDetails
	}
	if r.MeetingMode == "" {
		return ErrMeetingMode
	}
	if len(r.TimeWindows) == 0 || (r.TargetUserID != nil && len(r.TimeWindows) != 1) {
		return ErrWindows
	}
	if r.ExpectedTotalPriceCents == nil {
		return ErrPricing
	}
	if r.DurationMinutes == nil && r.HourlyRateCents == nil && r.TargetUserID == nil {
		return ""
	}
	if r.DurationMinutes == nil || r.HourlyRateCents == nil ||
		tradeprice.Total(*r.DurationMinutes, *r.HourlyRateCents) != *r.ExpectedTotalPriceCents {
		return ErrPricing
	}
	return ""
}

func (s *Service) validateWindows(ctx context.Context, tx *sql.Tx, r BuyRequest, now time.Time) error {
	if len(r.TimeWindows) == 0 {
		return nil
	}
	cutoff := calendar.CeilToMinute(now)
	for _, slot := range r.TimeWindows {
		from := slot.StartAt
		if from.Before(cutoff) {
			from = cutoff
		}
		minutes := (slot.EndAt.Unix() - from.Unix()) / 60
		if minutes <= 0 || (r.DurationMinutes != nil && minutes < *r.DurationMinutes) {
			return ErrWindows
		}
		if r.TargetUserID != nil {
			ok, err := s.calendars.HasAvailableMinutes(ctx, tx, *r.TargetUserID, calendar.Window{From: from, To: slot.EndAt}, minutes)
			if err != nil {
				return err
			}
			if !ok {
				return ErrWindows
			}
		}
	}
	return nil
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
		var rate *int64
		if r.TargetUserID != nil {
			target, targetErr := targetProfile(ctx, tx, *r.TargetUserID)
			if targetErr != nil {
				return BuyRequest{}, targetErr
			}
			rate = target.ExpectedHourlyRateCents
		}
		editor.Pricing, err = initialPricing(r, rate)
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
	r, pricing := editor.publicationTerms()
	now := s.now().UTC()
	if err := s.validatePublish(ctx, tx, buyerID, r, now); err != nil {
		return BuyRequest{}, err
	}
	r.PublishedTerms = &PublishedTerms{
		HourlyRateCents: r.HourlyRateCents, PricingBasis: pricing.Basis,
		RateSource: pricing.RateSource, PricingConfirmed: pricing.Confirmed, TimeConfirmed: editor.TimeSelection.Confirmed,
	}
	basis, err := json.Marshal(pricing.Basis)
	if err != nil {
		return BuyRequest{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE buy_requests SET buyer_id=?,guest_hash=NULL,updated_at=?,duration_minutes=?,
        expected_total_price_cents=?,hourly_rate_cents=? WHERE id=?`, buyerID, now.Unix(), r.DurationMinutes, r.ExpectedTotalPriceCents, r.HourlyRateCents, r.ID)
	if err != nil {
		return BuyRequest{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO buy_request_publications (buy_request_id,published_at,
        pricing_basis,rate_source,pricing_confirmed,time_confirmed,updated_at) VALUES (?,?,?,?,?,?,?)`,
		r.ID, now.Unix(), string(basis), pricing.RateSource, pricing.Confirmed, editor.TimeSelection.Confirmed, now.Unix())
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
	if r.Status == Published {
		return ErrPublished
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM conversations WHERE id =
			(SELECT conversation_id FROM buy_request_conversations WHERE buy_request_id=?)`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM buy_requests WHERE id=?", id); err != nil {
		return err
	}
	return tx.Commit()
}

func StopMatching(ctx context.Context, conn *sql.Conn, id int64, now time.Time) error {
	_, err := conn.ExecContext(ctx, `UPDATE buy_request_publications SET matching_closed_at=?,matching_close_reason='stopped',revision=revision+1,updated_at=max(updated_at,?)
        WHERE buy_request_id=? AND matching_closed_at IS NULL`, now.Unix(), now.Unix(), id)
	return err
}
