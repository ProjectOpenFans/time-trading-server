package booking

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/tradeprice"
)

type VersionInput struct {
	calendar.Slot
	Title             string   `json:"title"`
	Details           string   `json:"details"`
	HourlyRateCents   int64    `json:"hourly_rate_cents"`
	MeetingMode       string   `json:"meeting_mode"`
	Location          *string  `json:"location"`
	AttachmentFileIDs []string `json:"attachment_file_ids"`
}

type ContractTerms struct {
	VersionInput
	Attachments     []files.File `json:"attachments"`
	DurationMinutes int64        `json:"duration_minutes"`
	TotalPriceCents int64        `json:"total_price_cents"`
}

type Signatures struct {
	Buyer  *time.Time `json:"buyer"`
	Seller *time.Time `json:"seller"`
}

type ContractVersion struct {
	VersionNo  int           `json:"version_no"`
	ProposedBy Role          `json:"proposed_by"`
	CreatedAt  time.Time     `json:"created_at"`
	AcceptedAt Signatures    `json:"accepted_at"`
	Terms      ContractTerms `json:"terms"`
}

func (in VersionInput) ContractTerms() (ContractTerms, error) {
	if !in.Slot.Valid(24*time.Hour) || in.HourlyRateCents <= 0 || in.HourlyRateCents > 100_000_000*12 {
		return ContractTerms{}, ErrInvalidRequest
	}
	minutes := int64(in.EndAt.Sub(in.StartAt) / time.Minute)
	total := tradeprice.Total(minutes, in.HourlyRateCents)
	if total == 0 {
		return ContractTerms{}, ErrInvalidRequest
	}
	terms, err := (Terms{Slot: in.Slot, Title: in.Title, PriceCents: total}).normalize()
	if err != nil {
		return ContractTerms{}, err
	}
	in.Title, in.Slot = terms.Title, terms.Slot
	in.Details = strings.TrimSpace(in.Details)
	if in.Details == "" || in.AttachmentFileIDs == nil || !files.ValidIDs(in.AttachmentFileIDs, 9) {
		return ContractTerms{}, ErrInvalidRequest
	}
	switch in.MeetingMode {
	case "online":
		if in.Location != nil {
			return ContractTerms{}, ErrInvalidRequest
		}
	case "offline":
		if in.Location == nil || strings.TrimSpace(*in.Location) == "" {
			return ContractTerms{}, ErrInvalidRequest
		}
		in.Location = new(strings.TrimSpace(*in.Location))
	default:
		return ContractTerms{}, ErrInvalidRequest
	}
	return ContractTerms{VersionInput: in, Attachments: []files.File{}, DurationMinutes: minutes, TotalPriceCents: terms.PriceCents}, nil
}

func (t *ContractTerms) ResolveFiles(ctx context.Context, q files.Reader, actor, bookingID int64) error {
	items, err := files.Resolve(ctx, q, files.Binding{UserID: actor, Purpose: files.Trade, BookingID: bookingID}, t.AttachmentFileIDs)
	if errors.Is(err, files.ErrInvalid) {
		return ErrInvalidRequest
	}
	t.Attachments = items
	return err
}

func (s *Service) Propose(ctx context.Context, actor, id, revision int64, base int, in VersionInput) (Booking, error) {
	terms, err := in.ContractTerms()
	if err != nil {
		return Booking{}, err
	}
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		return s.proposeVersion(ctx, conn, b, role, now, base, terms)
	})
}

func (s *Service) proposeVersion(ctx context.Context, conn calendar.Executor, b Booking, role Role, now time.Time, base int, terms ContractTerms) error {
	actor, id := b.BuyerID, b.ID
	if role == Seller {
		actor = b.SellerID
	}
	if b.Status != Negotiating {
		return ErrInvalidBookingState
	}
	if base != b.LatestOffer.OfferNo {
		return ErrVersionConflict
	}
	remaining := b.contract().RemainingProposals
	if (role == Buyer && remaining.Buyer == 0) || (role == Seller && remaining.Seller == 0) {
		return ErrOfferLimitReached
	}
	if err := terms.ResolveFiles(ctx, conn, actor, id); err != nil {
		return err
	}
	if reflect.DeepEqual(terms, b.current().Terms) {
		return ErrOfferUnchanged
	}
	if err := s.prepareOfferSlot(ctx, conn, b, role, terms.Slot, now); err != nil {
		return err
	}
	attachments, err := json.Marshal(terms.Attachments)
	if err != nil {
		return err
	}
	next := base + 1
	_, err = conn.ExecContext(ctx, `INSERT INTO booking_contract_versions
            (booking_id,version_no,proposed_by,start_at,end_at,total_price_cents,hourly_rate_cents,title,details,meeting_mode,location,attachments,created_at)
            VALUES(?,?,?,?,?,?,?,?,?,?,coalesce(?,''),?,?)`, id, next, role, terms.StartAt.Unix(), terms.EndAt.Unix(), terms.TotalPriceCents, terms.HourlyRateCents, terms.Title, terms.Details, terms.MeetingMode, terms.Location, string(attachments), now.UnixMicro())
	if err != nil {
		return err
	}
	if err := signVersion(ctx, conn, id, next, role, now); err != nil {
		return err
	}
	view := b.Detail(actor)
	draft, err := ReadRoomDraft(ctx, conn, view)
	if err != nil {
		return err
	}
	if !draft.Stale && len(draft.Changes) > 0 {
		private, err := b.current().Terms.WithChanges(draft.Changes)
		if err != nil {
			return err
		}
		if reflect.DeepEqual(private.VersionInput, terms.VersionInput) {
			if _, err = conn.ExecContext(ctx, "UPDATE booking_conversations SET draft_base=NULL,draft_changes='{}',draft_revision=draft_revision+1 WHERE conversation_id=?", view.NegotiationConversationID); err != nil {
				return err
			}
		}
	}
	return b.advance(ctx, conn, Negotiating, &terms.StartAt, now)
}

func signVersion(ctx context.Context, conn calendar.Executor, id int64, version int, role Role, now time.Time) error {
	_, err := conn.ExecContext(ctx, `INSERT INTO booking_contract_acceptances(booking_id,version_no,role,accepted_at) VALUES(?,?,?,?)`, id, version, role, now.UnixMicro())
	return err
}

func (s *Service) Sign(ctx context.Context, actor, id, revision int64, version int) (Booking, error) {
	return s.change(ctx, actor, id, revision, func(conn *sql.Conn, b Booking, role Role, now time.Time) error {
		return s.signContract(ctx, conn, b, role, now, version)
	})
}

func (s *Service) signContract(ctx context.Context, conn calendar.Executor, b Booking, role Role, now time.Time, version int) error {
	id := b.ID
	if b.Status != Negotiating {
		return ErrInvalidBookingState
	}
	if version != b.LatestOffer.OfferNo {
		return ErrVersionConflict
	}
	if (role == Buyer && b.BuyerAccepted) || (role == Seller && b.SellerAccepted) {
		return ErrForbidden
	}
	o := b.LatestOffer
	if err := s.checkEventConflicts(ctx, conn, b.Summary, role, o.Slot, now); err != nil {
		return err
	}
	if role == Seller {
		if err := s.calendars.EnsureAvailability(ctx, conn, b.SellerID, o.Slot, now); err != nil {
			return err
		}
	}
	if err := signVersion(ctx, conn, id, version, role, now); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "UPDATE booking_conversations SET draft_changes='{}',draft_base=NULL,draft_revision=draft_revision+1 WHERE booking_id=? AND room=? AND draft_base IS NOT NULL", id, string(role)+"_agent"); err != nil {
		return err
	}
	if !b.BuyerAccepted && !b.SellerAccepted {
		return b.advance(ctx, conn, Negotiating, &o.StartAt, now)
	}
	if err := s.calendars.CreateBookingEvents(ctx, conn, id, b.BuyerID, b.SellerID, o.Title, o.Slot, now); err != nil {
		return err
	}
	due := paymentDeadline(now, o.StartAt)
	return oneRow(conn.ExecContext(ctx, `UPDATE bookings SET final_version_no=?,state='awaiting_payment',next_deadline_at=?,revision=revision+1,updated_at=? WHERE id=?`, version, due.UnixMicro(), now.UnixMicro(), id))
}

func paymentDeadline(finalized, start time.Time) time.Time {
	due := finalized.Add(24 * time.Hour)
	if start.Before(due) {
		return start
	}
	return due
}
