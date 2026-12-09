package buyrequest

import (
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/statechange"
)

type EditResult struct {
	Editor
	Update *statechange.Update
}

type draftFields struct {
	Attachments              []Attachment `json:"attachments,omitempty"`
	TargetUserID             *int64       `json:"target_user_id"`
	Title                    string       `json:"title"`
	Details                  string       `json:"details"`
	CounterpartyRequirements string       `json:"counterparty_requirements"`
	MeetingMode              string       `json:"meeting_mode,omitempty"`
	Location                 string       `json:"location,omitempty"`
	PrivateNotes             string       `json:"private_notes"`
	Status                   string       `json:"status"`
	PublishedAt              *time.Time   `json:"published_at"`
}

func (r BuyRequest) draftFields() draftFields {
	return draftFields{
		Attachments: r.Attachments, TargetUserID: r.TargetUserID, Title: r.Title, Details: r.Details, CounterpartyRequirements: r.CounterpartyRequirements,
		MeetingMode: r.MeetingMode, Location: r.Location, PrivateNotes: r.PrivateNotes,
		Status: r.Status, PublishedAt: r.PublishedAt,
	}
}

func windowChanges(before, after []calendar.Slot) statechange.Changes {
	old := make(map[calendar.Slot]bool, len(before))
	for _, slot := range before {
		old[slot] = true
	}
	var added, removed []calendar.Slot
	for _, slot := range after {
		if !old[slot] {
			added = append(added, slot)
		}
		delete(old, slot)
	}
	for _, slot := range before {
		if old[slot] {
			removed = append(removed, slot)
		}
	}
	change := statechange.Changes{}
	if len(added) > 0 {
		change["add"] = added
	}
	if len(removed) > 0 {
		change["remove"] = removed
	}
	return change
}

func editorUpdate(before, after Editor, in EditorChanges) (*statechange.Update, error) {
	changes, err := statechange.Diff(before.draftFields(), after.draftFields())
	if err != nil {
		return nil, err
	}
	ceiling, err := statechange.Diff(before.priceCeiling(), after.priceCeiling())
	if err != nil {
		return nil, err
	}
	if len(ceiling) > 0 {
		changes["price_ceiling"] = ceiling
	}
	oldPrice := before.Pricing
	if sameBasis(oldPrice.Basis, after.Pricing.Basis) {
		oldPrice.Basis = after.Pricing.Basis
	}
	if sameBasis(oldPrice.PreferredBasis, after.Pricing.PreferredBasis) {
		oldPrice.PreferredBasis = after.Pricing.PreferredBasis
	}
	price, err := statechange.Diff(oldPrice, after.Pricing)
	if err != nil {
		return nil, err
	}
	windows := windowChanges(before.TimeSelection.Windows, after.TimeSelection.Windows)
	action := "edit_draft"
	switch {
	case in.ConfirmTime:
		action = "confirm_time"
	case in.ConfirmPricing:
		action = "confirm_pricing"
	case len(changes) == 0 && len(windows) == 0 && len(price) > 0:
		action = "edit_pricing"
	}
	if len(price) > 0 {
		changes["pricing"] = price
	}
	selection := statechange.Changes{}
	if len(windows) > 0 {
		selection["time_windows"] = windows
	}
	if before.TimeSelection.Confirmed != after.TimeSelection.Confirmed {
		selection["confirmed"] = statechange.Changes{"from": before.TimeSelection.Confirmed, "to": after.TimeSelection.Confirmed}
	}
	if len(selection) > 0 {
		changes["time_selection"] = selection
	}
	if len(changes) == 0 {
		return nil, nil
	}
	return &statechange.Update{Object: "buy_request", Action: action, Changes: changes}, nil
}
