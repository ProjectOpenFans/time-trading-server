package buyrequest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
)

type TargetSeller struct {
	UserID          int64           `json:"user_id"`
	Handle          string          `json:"handle"`
	Nickname        string          `json:"nickname"`
	HourlyRateCents *int64          `json:"hourly_rate_cents"`
	AvailableSlots  []calendar.Slot `json:"available_slots"`
}

type TimeSelection struct {
	Windows   []calendar.Slot `json:"time_windows"`
	Target    *TargetSeller   `json:"target_seller,omitempty"`
	Confirmed bool            `json:"confirmed"`
}

type Editor struct {
	BuyRequest
	Pricing       Pricing       `json:"pricing"`
	TimeSelection TimeSelection `json:"time_selection"`
}

func targetSeller(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (*TargetSeller, error) {
	p, err := profile.GetInTx(ctx, tx, id)
	if errors.Is(err, profile.ErrNotFound) {
		return nil, ErrTarget
	}
	if err != nil {
		return nil, err
	}
	local := now.In(time.FixedZone("北京时间", 8*60*60))
	until := time.Date(local.Year(), local.Month(), local.Day()+7, 0, 0, 0, 0, local.Location())
	slots, err := calendar.PublicSlots(ctx, tx, id, calendar.Window{From: now, To: until})
	if err != nil {
		return nil, err
	}
	return &TargetSeller{id, p.Handle, p.Nickname, p.ExpectedHourlyRateCents, slots}, nil
}

func ReadEditor(ctx context.Context, tx *sql.Tx, id int64, r BuyRequest, now time.Time) (Editor, error) {
	e := Editor{BuyRequest: r, TimeSelection: TimeSelection{Windows: r.TimeWindows}}
	var raw []byte
	if err := tx.QueryRowContext(ctx, "SELECT pricing,time_confirmed FROM buy_request_conversations WHERE conversation_id=? AND buy_request_id=?", id, r.ID).Scan(&raw, &e.TimeSelection.Confirmed); err != nil {
		return e, err
	}
	if r.TargetUserID != nil {
		target, err := targetSeller(ctx, tx, *r.TargetUserID, now)
		if err != nil {
			return e, err
		}
		e.TimeSelection.Target = target
	}
	if raw != nil {
		if err := json.Unmarshal(raw, &e.Pricing); err != nil {
			return e, err
		}
		return e, nil
	}
	p := Pricing{Basis: []string{}}
	if e.TimeSelection.Target != nil && e.TimeSelection.Target.HourlyRateCents != nil {
		p.set(Rate, e.TimeSelection.Target.HourlyRateCents)
		p.RateSource = "seller"
	}
	in := PricingInput{DurationMinutes: Set(r.DurationMinutes), ExpectedTotalPriceCents: Set(r.ExpectedTotalPriceCents)}
	in.DurationMinutes.Set = r.DurationMinutes != nil
	in.ExpectedTotalPriceCents.Set = r.ExpectedTotalPriceCents != nil
	var err error
	e.Pricing, err = PreviewPricing(p, in, r.TargetUserID != nil)
	return e, err
}

type EditorChanges struct {
	Draft          Patch
	Pricing        PricingInput
	ConfirmPricing bool
	ConfirmTime    bool
}

func (s *Service) EditConversation(ctx context.Context, tx *sql.Tx, id int64, r BuyRequest, changes EditorChanges) (Editor, error) {
	e, err := ReadEditor(ctx, tx, id, r, s.now())
	if err != nil {
		return e, err
	}
	if r.Status != Draft {
		return e, ErrPublished
	}
	patch, in := changes.Draft, changes.Pricing
	if patch.DurationMinutes.Set {
		in.DurationMinutes = patch.DurationMinutes
	}
	if patch.ExpectedTotalPriceCents.Set {
		in.ExpectedTotalPriceCents = patch.ExpectedTotalPriceCents
	}
	p := e.Pricing
	target := r.TargetUserID
	if patch.TargetUserID.Set && !sameNumber(target, patch.TargetUserID.Value) {
		target = patch.TargetUserID.Value
		e.TimeSelection.Target = nil
		if p.RateSource == "seller" {
			p.set(Rate, nil)
			p.RateSource = ""
		}
		if target != nil {
			selected, err := targetSeller(ctx, tx, *target, s.now())
			if err != nil {
				return e, err
			}
			e.TimeSelection.Target = selected
			if selected.HourlyRateCents != nil && !slices.Contains(p.Basis, Rate) && len(p.Basis) < 2 {
				p.set(Rate, selected.HourlyRateCents)
				p.RateSource = "seller"
			}
		}
		p.Confirmed = false
		e.TimeSelection.Confirmed = false
	}
	p, err = PreviewPricing(p, in, target != nil)
	if err != nil {
		return e, err
	}
	if changes.ConfirmPricing {
		if p.Issue != "" {
			return e, ErrPricing
		}
		p.Confirmed = true
	}
	if !sameNumber(p.DurationMinutes, r.DurationMinutes) {
		e.TimeSelection.Confirmed = false
	}
	patch.DurationMinutes = Set(p.DurationMinutes)
	patch.ExpectedTotalPriceCents = Set(p.ExpectedTotalPriceCents)
	draft, err := s.UpdateConversationDraft(ctx, tx, id, patch)
	if err != nil {
		return e, err
	}
	if !slices.Equal(draft.TimeWindows, r.TimeWindows) {
		e.TimeSelection.Confirmed = false
	}
	if changes.ConfirmTime {
		if len(draft.TimeWindows) == 0 {
			return e, ErrWindows
		}
		if err := s.validateWindows(ctx, tx, draft, s.now()); err != nil {
			return e, err
		}
		e.TimeSelection.Confirmed = true
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return e, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE buy_request_conversations SET pricing=?,time_confirmed=? WHERE conversation_id=?", string(raw), e.TimeSelection.Confirmed, id)
	e.BuyRequest = draft
	e.Pricing = p
	e.TimeSelection.Windows = draft.TimeWindows
	return e, err
}

func (s *Service) PublishConversation(ctx context.Context, tx *sql.Tx, conversationID, userID int64) (BuyRequest, error) {
	if userID <= 0 {
		return BuyRequest{}, ErrUnauthorized
	}
	draft, err := ConversationDraft(ctx, tx, conversationID, userID, "")
	if err != nil {
		return BuyRequest{}, err
	}
	return s.publishInTx(ctx, tx, userID, draft)
}
