package sellerprofile

import (
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/statechange"
)

type recordChange struct {
	ID      int64               `json:"id"`
	Op      string              `json:"op"`
	Changes statechange.Changes `json:"changes"`
}

func recordChanges(before, after []calendar.Availability) ([]recordChange, error) {
	old := make(map[int64]calendar.AvailabilityInput, len(before))
	for _, a := range before {
		old[a.ID] = a.AvailabilityInput
	}
	var result []recordChange
	for _, a := range after {
		previous, existed := old[a.ID]
		delete(old, a.ID)
		if existed && calendar.SameInput(previous, a.AvailabilityInput) {
			continue
		}
		op := "add"
		var from *calendar.AvailabilityInput
		if existed {
			op, from = "update", &previous
		}
		fields, err := statechange.Diff(from, a.AvailabilityInput)
		if err != nil {
			return nil, err
		}
		result = append(result, recordChange{a.ID, op, fields})
	}
	for _, a := range before {
		if _, removed := old[a.ID]; removed {
			fields, err := statechange.Diff(a.AvailabilityInput, nil)
			if err != nil {
				return nil, err
			}
			result = append(result, recordChange{a.ID, "remove", fields})
		}
	}
	return result, nil
}

func valuesUpdate(before, after Values, area, action string) (*statechange.Update, error) {
	fields, err := statechange.Diff(before.ProfileFields, after.ProfileFields)
	if err != nil {
		return nil, err
	}
	tags := tagDelta(before.Tags, after.Tags)
	if len(tags.Add)+len(tags.Remove) > 0 {
		fields["tags"] = tags
	}
	records, err := recordChanges(before.Availabilities, after.Availabilities)
	if err != nil {
		return nil, err
	}
	if len(records) > 0 {
		fields["availabilities"] = records
	}
	if dates := calendar.DateOverrideChanges(before.DateOverrides, after.DateOverrides); len(dates) > 0 {
		fields["date_overrides"] = dates
	}
	if len(fields) == 0 {
		return nil, nil
	}
	return &statechange.Update{Object: "seller_profile", Action: action, Changes: statechange.Changes{area: fields}}, nil
}
