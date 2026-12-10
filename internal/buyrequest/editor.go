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
	"time-trading-server/internal/statechange"
	"time-trading-server/internal/tradeprice"
)

type TargetSeller struct {
	Bio             string          `json:"bio,omitempty"`
	Tags            []string        `json:"tags,omitempty"`
	UserID          int64           `json:"user_id"`
	Handle          string          `json:"handle"`
	Nickname        string          `json:"nickname"`
	HourlyRateCents *int64          `json:"hourly_rate_cents"`
	AvailableSlots  []calendar.Slot `json:"available_slots"`
}

type TimeSelection struct {
	Issue     FieldError      `json:"issue,omitempty"`
	Windows   []calendar.Slot `json:"time_windows"`
	Target    *TargetSeller   `json:"target_seller,omitempty"`
	Confirmed bool            `json:"confirmed"`
}

type PublishCheck struct {
	RequiresLogin bool       `json:"requires_login"`
	InvalidField  FieldError `json:"invalid_field,omitempty"`
}

type Editor struct {
	Guidance     *Guidance    `json:"guidance,omitempty"`
	BuyerCity    string       `json:"buyer_city,omitempty"`
	PublishCheck PublishCheck `json:"publish_check"`
	BuyRequest
	Pricing       Pricing       `json:"pricing"`
	TimeSelection TimeSelection `json:"time_selection"`
}

func targetProfile(ctx context.Context, tx *sql.Tx, id int64) (profile.Profile, error) {
	p, err := profile.GetInTx(ctx, tx, id)
	if errors.Is(err, profile.ErrNotFound) || (err == nil && !p.HasListed) {
		return profile.Profile{}, ErrTarget
	}
	return p, err
}

func targetSeller(ctx context.Context, tx *sql.Tx, id int64, now time.Time) (*TargetSeller, error) {
	p, err := targetProfile(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	slots, err := calendar.PublicSlots(ctx, tx, id, calendar.NextSevenDays(now), now)
	if err != nil {
		return nil, err
	}
	return &TargetSeller{UserID: id, Handle: p.Handle, Nickname: p.Nickname, Bio: p.Bio, Tags: p.Tags, HourlyRateCents: p.ExpectedHourlyRateCents, AvailableSlots: slots}, nil
}

func (s *Service) ReadEditor(ctx context.Context, tx *sql.Tx, id int64, r BuyRequest, now time.Time) (Editor, error) {
	e := Editor{BuyRequest: r, TimeSelection: TimeSelection{Windows: r.TimeWindows}}
	var raw, guided []byte
	if err := tx.QueryRowContext(ctx, `SELECT pricing,time_confirmed,guidance,coalesce((SELECT city FROM profiles WHERE user_id=?),'') FROM buy_request_conversations WHERE conversation_id=? AND buy_request_id=?`, r.BuyerID, id, r.ID).Scan(&raw, &e.TimeSelection.Confirmed, &guided, &e.BuyerCity); err != nil {
		return e, err
	}
	if guided != nil {
		if err := json.Unmarshal(guided, &e.Guidance); err != nil {
			return e, err
		}
	}
	if terms := r.PublishedTerms; terms != nil {
		e.Pricing = Pricing{
			DurationMinutes: r.DurationMinutes, ExpectedTotalPriceCents: r.ExpectedTotalPriceCents,
			HourlyRateCents: terms.HourlyRateCents, Basis: terms.PricingBasis,
			RateSource: terms.RateSource, Confirmed: terms.PricingConfirmed,
		}
		e.TimeSelection.Confirmed = terms.TimeConfirmed
		return e, nil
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
	} else {
		var rate *int64
		if e.TimeSelection.Target != nil {
			rate = e.TimeSelection.Target.HourlyRateCents
		}
		pricing, err := initialPricing(r, rate)
		if err != nil {
			return e, err
		}
		e.Pricing = pricing
	}
	err := s.checkEditor(ctx, tx, &e, now)
	return e, err
}

func initialPricing(r BuyRequest, rate *int64) (Pricing, error) {
	p := Pricing{Basis: []string{}}
	if rate != nil {
		p.set(Rate, rate)
		p.RateSource = "seller"
	}
	var in PricingInput
	if r.HourlyRateCents != nil {
		in.HourlyRateCents = Set(r.HourlyRateCents)
	}
	if r.DurationMinutes != nil {
		in.DurationMinutes = Set(r.DurationMinutes)
	}
	if r.ExpectedTotalPriceCents != nil {
		in.ExpectedTotalPriceCents = Set(r.ExpectedTotalPriceCents)
	}
	if r.DurationMinutes != nil && r.HourlyRateCents != nil && r.ExpectedTotalPriceCents != nil && tradeprice.Total(*r.DurationMinutes, *r.HourlyRateCents) == *r.ExpectedTotalPriceCents {
		in.Basis = []string{Duration, Rate}
	}
	return PreviewPricing(p, in, r.TargetUserID != nil)
}

func (e Editor) publicationTerms() (BuyRequest, Pricing) {
	r, p := e.BuyRequest, e.Pricing
	p.ClearedField = ""
	p.calculate(r.TargetUserID != nil)
	r.DurationMinutes, r.HourlyRateCents, r.ExpectedTotalPriceCents = p.DurationMinutes, p.HourlyRateCents, p.ExpectedTotalPriceCents
	return r, p
}

func (s *Service) checkEditor(ctx context.Context, tx *sql.Tx, e *Editor, now time.Time) error {
	e.TimeSelection.Issue = ""
	e.PublishCheck = PublishCheck{RequiresLogin: e.BuyerID == nil}
	if e.Status == Published {
		return nil
	}
	var buyerID int64
	if e.BuyerID != nil {
		buyerID = *e.BuyerID
	}
	contract, _ := e.publicationTerms()
	e.PublishCheck.InvalidField = requiredPublishField(buyerID, contract)
	err := s.validateWindows(ctx, tx, contract, now)
	if errors.Is(err, ErrWindows) {
		e.TimeSelection.Issue = ErrWindows
		if e.PublishCheck.InvalidField == "" {
			e.PublishCheck.InvalidField = ErrWindows
		}
		return nil
	}
	return err
}

type EditorChanges struct {
	Guidance       *GuidanceChange
	Draft          Patch
	Pricing        PricingInput
	ConfirmPricing bool
	ConfirmTime    bool
}

func (s *Service) EditConversation(ctx context.Context, tx *sql.Tx, id int64, r BuyRequest, changes EditorChanges) (EditResult, error) {
	now := s.now()
	before, err := s.ReadEditor(ctx, tx, id, r, now)
	if err != nil {
		return EditResult{}, err
	}
	after, err := s.applyEditorChanges(ctx, tx, id, before, changes, now)
	if err != nil {
		return EditResult{}, err
	}
	update, err := editorUpdate(before, after, changes)
	return EditResult{after, update}, err
}

func (s *Service) applyEditorChanges(ctx context.Context, tx *sql.Tx, id int64, e Editor, changes EditorChanges, now time.Time) (Editor, error) {
	r := e.BuyRequest
	if r.Status != Draft {
		return e, ErrPublished
	}
	patch, in := changes.Draft, changes.Pricing
	if patch.HourlyRateCents.Set {
		in.HourlyRateCents = patch.HourlyRateCents
	}
	if patch.DurationMinutes.Set {
		in.DurationMinutes = patch.DurationMinutes
	}
	if patch.ExpectedTotalPriceCents.Set {
		in.ExpectedTotalPriceCents = patch.ExpectedTotalPriceCents
	}
	p := e.Pricing
	p.Basis = slices.Clone(p.Basis)
	var g Guidance
	if e.Guidance != nil {
		g = *e.Guidance
	}
	if c := changes.Guidance; c != nil {
		g.PriceCeiling = g.PriceCeiling.apply(c.PriceCeiling)
		if c.PriceCeiling != (PriceCeiling{}) && !patch.PrivateNotes.Set {
			patch.PrivateNotes = Set(updateCeilingNote(r.PrivateNotes, e.priceCeiling(), g.PriceCeiling))
		}
	}
	if changes.Guidance == nil && patch.PrivateNotes.Set && patch.PrivateNotes.Value == "" {
		g.PriceCeiling = PriceCeiling{}
	}
	target := r.TargetUserID
	if patch.TargetUserID.Set && !sameNumber(target, patch.TargetUserID.Value) {
		p.Basis = slices.Clone(p.Basis)
		p.ClearedField = ""
		target = patch.TargetUserID.Value
		e.TimeSelection.Target = nil
		g.RateShown = false
		if p.RateSource == "seller" || p.RateSource == "suggested" {
			p.set(Rate, nil)
			p.RateSource = ""
		}
		if target != nil {
			selected, err := targetSeller(ctx, tx, *target, now)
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
	if target == nil && p.RateSource == "suggested" && in.ExpectedTotalPriceCents.Set && !in.HourlyRateCents.Set && !in.DurationMinutes.Set {
		p.set(Rate, nil)
	}
	if cg := changes.Guidance; cg != nil && cg.SuggestedRate != nil && target == nil && p.HourlyRateCents == nil && !in.HourlyRateCents.Set && p.ExpectedTotalPriceCents == nil && !in.ExpectedTotalPriceCents.Set {
		p.set(Rate, cg.SuggestedRate)
		p.RateSource = "suggested"
	}
	p, err := PreviewPricing(p, in, target != nil)
	if err != nil {
		return e, err
	}
	if (p.RateSource == "seller" || p.RateSource == "suggested") && !g.PriceCeiling.allows(p) {
		p.set(Rate, nil)
		p.calculate(target != nil)
		p.Confirmed = false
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
	patch.HourlyRateCents = Set(p.HourlyRateCents)
	patch.DurationMinutes = Set(p.DurationMinutes)
	patch.ExpectedTotalPriceCents = Set(p.ExpectedTotalPriceCents)
	draft, err := s.UpdateConversationDraft(ctx, tx, id, patch)
	if err != nil {
		return e, err
	}
	if !slices.Equal(draft.TimeWindows, r.TimeWindows) {
		e.TimeSelection.Confirmed = false
	}
	e.BuyRequest = draft
	e.Pricing = p
	e.TimeSelection.Windows = draft.TimeWindows
	if err := s.checkEditor(ctx, tx, &e, now); err != nil {
		return e, err
	}
	if changes.ConfirmTime {
		if len(draft.TimeWindows) == 0 || e.TimeSelection.Issue != "" {
			return e, ErrWindows
		}
		e.TimeSelection.Confirmed = true
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return e, err
	}
	g.advance(e, changes.Guidance)
	var guidanceJSON *string
	if g != (Guidance{}) {
		e.Guidance = &g
		data, err := json.Marshal(g)
		if err != nil {
			return e, err
		}
		guidanceJSON = new(string(data))
	} else {
		e.Guidance = nil
	}
	_, err = tx.ExecContext(ctx, "UPDATE buy_request_conversations SET pricing=?,time_confirmed=?,guidance=? WHERE conversation_id=?", string(raw), e.TimeSelection.Confirmed, guidanceJSON, id)
	return e, err
}

func (s *Service) PublishConversation(ctx context.Context, tx *sql.Tx, userID int64, editor Editor) (BuyRequest, *statechange.Update, error) {
	if userID <= 0 {
		return BuyRequest{}, nil, ErrUnauthorized
	}
	if editor.BuyerID == nil || *editor.BuyerID != userID {
		return BuyRequest{}, nil, ErrNotFound
	}
	if editor.Status == Published {
		return editor.BuyRequest, nil, nil
	}
	published, err := s.publishInTx(ctx, tx, userID, editor)
	if err != nil {
		return BuyRequest{}, nil, err
	}
	fields, err := statechange.Diff(editor.draftFields(), published.draftFields())
	if err != nil {
		return BuyRequest{}, nil, err
	}
	return published, &statechange.Update{Object: "buy_request", Action: "publish_buy_request", Changes: fields}, nil
}
