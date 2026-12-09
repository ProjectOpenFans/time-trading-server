package booking

import (
	"bytes"
	"encoding/json"
)

type DraftChanges map[string]json.RawMessage

func (in VersionInput) WithChanges(changes DraftChanges) (ContractTerms, error) {
	if _, ok := changes["location"]; ok {
		in.Location = nil
	}
	if _, ok := changes["attachment_file_ids"]; ok {
		in.AttachmentFileIDs = nil
	}
	fields := map[string]any{
		"title": &in.Title, "details": &in.Details, "start_at": &in.StartAt, "end_at": &in.EndAt,
		"hourly_rate_cents": &in.HourlyRateCents, "meeting_mode": &in.MeetingMode, "location": &in.Location, "attachment_file_ids": &in.AttachmentFileIDs,
	}
	for key, raw := range changes {
		field, ok := fields[key]
		if !ok || !json.Valid(raw) || (key != "location" && bytes.Equal(bytes.TrimSpace(raw), []byte("null"))) {
			return ContractTerms{}, ErrInvalidRequest
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(field); err != nil {
			return ContractTerms{}, ErrInvalidRequest
		}
	}
	return in.ContractTerms()
}
