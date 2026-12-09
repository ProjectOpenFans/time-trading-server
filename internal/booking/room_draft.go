package booking

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
)

var ErrDraftConflict = errors.New("private contract draft changed")

type RoomDraft struct {
	Revision      int64        `json:"revision"`
	BaseVersionNo int          `json:"base_version_no"`
	Changes       DraftChanges `json:"changes"`
	Stale         bool         `json:"stale"`
	Attachments   []files.File `json:"attachments,omitempty"`
}

type DraftEdit struct {
	ExpectedRevision *int64       `json:"expected_draft_revision"`
	BaseVersionNo    int          `json:"base_version_no"`
	Changes          DraftChanges `json:"changes"`
}

func ReadRoomDraft(ctx context.Context, q calendar.Executor, b Detail) (RoomDraft, error) {
	var d RoomDraft
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT draft_revision,coalesce(draft_base,?),draft_changes FROM booking_conversations WHERE conversation_id=?", b.Contract.CurrentVersionNo, b.NegotiationConversationID).Scan(&d.Revision, &d.BaseVersionNo, &raw)
	if err != nil {
		return d, err
	}
	d.Stale = d.BaseVersionNo != b.Contract.CurrentVersionNo
	err = json.Unmarshal(raw, &d.Changes)
	if err == nil && d.Changes["attachment_file_ids"] != nil {
		var ids []string
		if err = json.Unmarshal(d.Changes["attachment_file_ids"], &ids); err == nil {
			d.Attachments, err = files.Resolve(ctx, q, files.Binding{UserID: b.RoleUserID(), Purpose: files.Trade, BookingID: b.ID}, ids)
		}
	}
	return d, err
}

func DraftDifference(before, after VersionInput) (DraftChanges, error) {
	a, err := json.Marshal(before)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(after)
	if err != nil {
		return nil, err
	}
	var base, patch DraftChanges
	if err = json.Unmarshal(a, &base); err != nil {
		return nil, err
	}
	if err = json.Unmarshal(b, &patch); err != nil {
		return nil, err
	}
	for key, v := range patch {
		if bytes.Equal(v, base[key]) {
			delete(patch, key)
		}
	}
	return patch, nil
}

func (s *Service) CheckDraftSlot(ctx context.Context, q calendar.Executor, b Detail, slot calendar.Slot, now time.Time) error {
	if !slot.StartAt.After(now) {
		return ErrSlotUnavailable
	}
	if b.Role == Buyer {
		open, err := s.calendars.CoversAvailability(ctx, q, b.Seller.ID, slot)
		if err != nil {
			return err
		}
		if !open {
			return ErrSlotUnavailable
		}
	}
	return s.checkEventConflicts(ctx, q, Summary{BuyerID: b.Buyer.ID, SellerID: b.Seller.ID}, b.Role, slot, now)
}

func (s *Service) WriteRoomDraft(ctx context.Context, q calendar.Executor, b Detail, edit DraftEdit, now time.Time) (RoomDraft, error) {
	if b.Status != Negotiating || b.NextDeadline == nil || !now.Before(b.NextDeadline.At) {
		return RoomDraft{}, ErrInvalidBookingState
	}
	if edit.ExpectedRevision == nil || *edit.ExpectedRevision < 0 || edit.Changes == nil || edit.BaseVersionNo < 1 {
		return RoomDraft{}, ErrInvalidRequest
	}
	d, err := ReadRoomDraft(ctx, q, b)
	if err != nil {
		return d, err
	}
	if *edit.ExpectedRevision != d.Revision {
		return d, ErrDraftConflict
	}
	if edit.BaseVersionNo != b.Contract.CurrentVersionNo {
		return d, ErrVersionConflict
	}
	base := b.Contract.Versions[len(b.Contract.Versions)-1].Terms
	terms, err := base.WithChanges(edit.Changes)
	if err != nil {
		return d, err
	}
	if err = terms.ResolveFiles(ctx, q, b.RoleUserID(), b.ID); err != nil {
		return d, err
	}
	if terms.Slot != base.Slot {
		if err = s.CheckDraftSlot(ctx, q, b, terms.Slot, now); err != nil {
			return d, err
		}
	}
	changes, err := DraftDifference(base.VersionInput, terms.VersionInput)
	if err != nil {
		return d, err
	}
	if !d.Stale && reflect.DeepEqual(d.Changes, changes) {
		return d, nil
	}
	raw, err := json.Marshal(changes)
	if err != nil {
		return d, err
	}
	var baseNo *int
	if len(changes) > 0 {
		baseNo = &edit.BaseVersionNo
	}
	row, err := q.ExecContext(ctx, "UPDATE booking_conversations SET draft_revision=draft_revision+1,draft_base=?,draft_changes=? WHERE conversation_id=? AND draft_revision=?", baseNo, string(raw), b.NegotiationConversationID, d.Revision)
	if err != nil {
		return d, err
	}
	n, err := row.RowsAffected()
	if err != nil {
		return d, err
	}
	if n != 1 {
		return d, ErrDraftConflict
	}
	d = RoomDraft{Revision: d.Revision + 1, BaseVersionNo: edit.BaseVersionNo, Changes: changes}
	if changes["attachment_file_ids"] != nil {
		d.Attachments = terms.Attachments
	}
	return d, nil
}

func (d Detail) RoleUserID() int64 {
	if d.Role == Seller {
		return d.Seller.ID
	}
	return d.Buyer.ID
}

func (s *Service) RoomDraft(ctx context.Context, actor, id int64) (RoomDraft, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RoomDraft{}, err
	}
	defer tx.Rollback()
	b, err := s.ReadDetail(ctx, tx, actor, id, s.now())
	if err != nil {
		return RoomDraft{}, err
	}
	d, err := ReadRoomDraft(ctx, tx, b)
	if err != nil {
		return RoomDraft{}, err
	}
	return d, tx.Commit()
}

func (s *Service) EditRoomDraft(ctx context.Context, actor, id int64, edit DraftEdit) (RoomDraft, error) {
	var d RoomDraft
	err := WithCurrent(ctx, s.db, s.now, func(q *sql.Conn, now time.Time) error {
		b, err := s.load(ctx, q, actor, id, now)
		if err != nil {
			return err
		}
		d, err = s.WriteRoomDraft(ctx, q, b.Detail(actor), edit, now)
		return err
	})
	return d, err
}

func (s *Service) ApplyRoomAction(ctx context.Context, tx *sql.Tx, d Detail, action string, terms VersionInput, now time.Time) error {
	b, err := s.load(ctx, tx, d.RoleUserID(), d.ID, now)
	if err != nil {
		return err
	}
	if b.Version != d.Revision {
		return ErrVersionConflict
	}
	if b.Status != Negotiating || b.due == nil || !now.Before(*b.due) {
		return ErrInvalidBookingState
	}
	switch action {
	case "send":
		proposed, err := terms.ContractTerms()
		if err != nil {
			return err
		}
		return s.proposeVersion(ctx, tx, b, d.Role, now, d.Contract.CurrentVersionNo, proposed)
	case "accept":
		return s.signContract(ctx, tx, b, d.Role, now, d.Contract.CurrentVersionNo)
	default:
		return ErrInvalidRequest
	}
}

func (s *Service) PublishRoomDraft(ctx context.Context, actor, id, revision, draftRevision int64) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(q *sql.Conn, b Booking, role Role, now time.Time) error {
		if b.Status != Negotiating {
			return ErrInvalidBookingState
		}
		d, err := ReadRoomDraft(ctx, q, b.Detail(actor))
		if err != nil {
			return err
		}
		if d.Revision != draftRevision {
			return ErrDraftConflict
		}
		if d.Stale {
			return ErrVersionConflict
		}
		if len(d.Changes) == 0 {
			return ErrOfferUnchanged
		}
		terms, err := b.current().Terms.WithChanges(d.Changes)
		if err != nil {
			return err
		}
		return s.proposeVersion(ctx, q, b, role, now, d.BaseVersionNo, terms)
	})
}
