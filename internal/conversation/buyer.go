package conversation

import (
	"context"
	"database/sql"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

func (s *Service) buyerAction(ctx context.Context, tx *sql.Tx, id int64, self Participant, in ActionInput) (actionOutcome, error) {
	out := actionOutcome{Action: in.Action, Result: "updated"}
	draft, err := buyrequest.ConversationDraft(ctx, tx, id, self.UserID, self.guestHash)
	if err != nil {
		return out, err
	}
	var change buyrequest.EditorChanges
	switch in.Action {
	case "edit_draft":
		var fields struct {
			buyrequest.Patch
			PriceCeiling *buyrequest.PriceCeiling `json:"price_ceiling,omitempty"`
		}
		if err := decodeFields(in.Data, &fields); err != nil {
			return out, err
		}
		change.Draft = fields.Patch
		if c := fields.PriceCeiling; c != nil {
			if (c.HourlyRateCents != nil && *c.HourlyRateCents < 0) || (c.TotalPriceCents != nil && *c.TotalPriceCents < 0) {
				return out, ErrInvalid
			}
			change.Guidance = &buyrequest.GuidanceChange{PriceCeiling: *c}
		}
	case "edit_pricing", "confirm_pricing":
		if err := decodeFields(in.Data, &change.Pricing); err != nil {
			return out, err
		}
		change.ConfirmPricing = in.Action == "confirm_pricing"
		if change.ConfirmPricing {
			out.Result = "confirmed"
		}
	case "confirm_time":
		var fields struct {
			Windows buyrequest.Change[[]calendar.Slot] `json:"time_windows"`
		}
		if err := decodeFields(in.Data, &fields); err != nil {
			return out, err
		}
		change.Draft.TimeWindows = fields.Windows
		change.ConfirmTime = true
		out.Result = "confirmed"
	case "publish_buy_request":
		if self.UserID <= 0 {
			return out, buyrequest.ErrUnauthorized
		}
		editor, err := s.requests.ReadEditor(ctx, tx, id, draft, s.now())
		if err != nil {
			return out, err
		}
		if err := checkEditorVersion(in.Data, termsOf(editor)); err != nil {
			return out, err
		}
		published, update, err := s.requests.PublishConversation(ctx, tx, self.UserID, editor)
		out.update = update
		out.Result = "published"
		out.After = published
		return out, err
	default:
		return out, ErrInvalid
	}
	editor, err := s.requests.EditConversation(ctx, tx, id, draft, change)
	if err != nil {
		return out, err
	}
	out.update = editor.Update
	switch in.Action {
	case "edit_pricing", "confirm_pricing":
		out.After = editor.Pricing
	case "confirm_time":
		out.After = editor.TimeSelection
	default:
		out.After = editor.Editor
	}
	return out, nil
}

func buyerChanges(out agent.BuyRequestEditorOutput) (buyrequest.EditorChanges, error) {
	var change buyrequest.EditorChanges
	if d := out.DraftChanges; d != nil {
		if d.AttachmentFileIds != nil {
			change.Draft.AttachmentFileIDs = buyrequest.Set(*d.AttachmentFileIds)
		}
		fields := map[string]struct {
			value *string
			dest  *buyrequest.Change[string]
		}{
			"title": {d.Title, &change.Draft.Title}, "details": {d.Details, &change.Draft.Details},
			"counterparty_requirements": {d.CounterpartyRequirements, &change.Draft.CounterpartyRequirements},
			"meeting_mode":              {d.MeetingMode, &change.Draft.MeetingMode}, "location": {d.Location, &change.Draft.Location},
			"private_notes": {d.PrivateNotes, &change.Draft.PrivateNotes},
		}
		for _, field := range fields {
			if field.value != nil {
				*field.dest = buyrequest.Set(*field.value)
			}
		}
		if d.ClearFields != nil {
			for _, name := range *d.ClearFields {
				field, ok := fields[name]
				if !ok || field.dest.Set {
					return change, agent.ErrInvalidOutput
				}
				*field.dest = buyrequest.Set("")
			}
		}
	}
	if p := out.Pricing; p != nil {
		change.ConfirmPricing = p.Confirm != nil && *p.Confirm
		fields := map[string]struct {
			value *int64
			dest  *buyrequest.Change[*int64]
		}{
			buyrequest.Duration: {p.DurationMinutes, &change.Pricing.DurationMinutes},
			buyrequest.Rate:     {p.HourlyRateCents, &change.Pricing.HourlyRateCents},
			buyrequest.Total:    {p.ExpectedTotalPriceCents, &change.Pricing.ExpectedTotalPriceCents},
		}
		for _, field := range fields {
			if field.value != nil {
				*field.dest = buyrequest.Set(field.value)
			}
		}
		if p.Basis != nil {
			change.Pricing.Basis = *p.Basis
		}
		if p.ClearFields != nil {
			for _, name := range *p.ClearFields {
				field, ok := fields[name]
				if !ok || field.dest.Set {
					return change, agent.ErrInvalidOutput
				}
				*field.dest = buyrequest.Set((*int64)(nil))
			}
		}
	}
	if selection := out.TimeSelection; selection != nil {
		change.ConfirmTime = selection.Confirm != nil && *selection.Confirm
	}
	if selection := out.TimeSelection; selection != nil && selection.TimeWindows != nil {
		slots := make([]calendar.Slot, 0, len(*selection.TimeWindows))
		for _, window := range *selection.TimeWindows {
			start, err := time.Parse(time.RFC3339, window.StartAt)
			if err != nil {
				return change, agent.ErrInvalidOutput
			}
			end, err := time.Parse(time.RFC3339, window.EndAt)
			if err != nil {
				return change, agent.ErrInvalidOutput
			}
			slots = append(slots, calendar.Slot{StartAt: start, EndAt: end})
		}
		change.Draft.TimeWindows = buyrequest.Set(slots)
	}
	return change, nil
}

func preserveManualEdits(change *buyrequest.EditorChanges, editor buyrequest.Editor, fields map[string]bool) bool {
	if len(fields) == 0 {
		return false
	}
	skipped := false
	draft := &change.Draft
	price := &change.Pricing
	for name, set := range map[string]*bool{
		"title": &draft.Title.Set, "details": &draft.Details.Set, "counterparty_requirements": &draft.CounterpartyRequirements.Set,
		"meeting_mode": &draft.MeetingMode.Set, "location": &draft.Location.Set, "private_notes": &draft.PrivateNotes.Set,
		"time_windows": &draft.TimeWindows.Set, "attachment_file_ids": &draft.AttachmentFileIDs.Set,
		buyrequest.Rate: &price.HourlyRateCents.Set, buyrequest.Total: &price.ExpectedTotalPriceCents.Set, buyrequest.Duration: &price.DurationMinutes.Set,
	} {
		if fields[name] && *set {
			*set = false
			skipped = true
		}
	}
	if !fields["basis"] && !fields[buyrequest.Rate] && !fields[buyrequest.Total] && !fields[buyrequest.Duration] {
		return skipped
	}
	if price.Basis != nil {
		price.Basis = nil
		skipped = true
	}
	next, err := buyrequest.PreviewPricing(editor.Pricing, *price, editor.TargetUserID != nil)
	if err != nil || !next.RetainsValues(editor.Pricing, fields) {
		*price = buyrequest.PricingInput{}
		skipped = true
	}
	return skipped
}
