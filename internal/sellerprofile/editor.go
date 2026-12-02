package sellerprofile

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/auth"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/statechange"
)

var (
	ErrNotOwner    = errors.New("seller does not own this editor")
	ErrTags        = errors.New("invalid public tags")
	ErrWeeklyScope = errors.New("a recurring record can only be changed for the entire series")
	ErrPreference  = errors.New("private trading preference cannot be a public tag")
)

type TagChanges struct {
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

type AvailabilityChange struct {
	Op      string     `json:"op"`
	ID      *int64     `json:"id,omitempty"`
	Scope   string     `json:"scope,omitempty"`
	StartAt *time.Time `json:"start_at,omitempty"`
	EndAt   *time.Time `json:"end_at,omitempty"`
	Repeat  *string    `json:"repeat,omitempty"`
}

type Changes struct {
	TagChanges          *TagChanges          `json:"tag_changes,omitempty"`
	AvailabilityChanges []AvailabilityChange `json:"availability_changes,omitempty"`
}

type Pending struct {
	Tags           TagChanges      `json:"tag_changes"`
	Availabilities []calendar.Edit `json:"availability_changes"`
}

type Values struct {
	Tags           []string                `json:"tags"`
	Availabilities []calendar.Availability `json:"availabilities"`
}

type Editor struct {
	Current       Values   `json:"current"`
	Preview       Values   `json:"preview"`
	Pending       *Pending `json:"pending,omitempty"`
	Conflict      string   `json:"conflict,omitempty"`
	nextPreviewID int64
}

func Read(ctx context.Context, tx *sql.Tx, id, userID int64) (Editor, error) {
	e := Editor{nextPreviewID: -1}
	if userID <= 0 {
		return e, auth.ErrUnauthorized
	}
	var owns bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations c JOIN conversation_participants p ON p.conversation_id=c.id WHERE c.id=? AND c.scene='time_listing' AND p.user_id=?)`, id, userID).Scan(&owns)
	if err != nil {
		return e, err
	}
	if !owns {
		return e, ErrNotOwner
	}
	p, err := profile.GetInTx(ctx, tx, userID)
	if err != nil {
		return e, err
	}
	if !p.HasListed {
		return e, profile.ErrListingRequired
	}
	records, err := calendar.OpenRecords(ctx, tx, userID)
	if err != nil {
		return e, err
	}
	e.Current = Values{Tags: p.Tags, Availabilities: records}
	e.Preview = e.Current
	var raw []byte
	err = tx.QueryRowContext(ctx, "SELECT next_preview_id, changes FROM seller_profile_previews WHERE conversation_id=? AND user_id=?", id, userID).Scan(&e.nextPreviewID, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return e, nil
	}
	if err != nil || raw == nil {
		return e, err
	}
	if err := json.Unmarshal(raw, &e.Pending); err != nil {
		return e, err
	}
	e.project()
	return e, nil
}

func (tags TagChanges) apply(current []string) []string {
	result := slices.DeleteFunc(slices.Clone(current), func(s string) bool { return slices.Contains(tags.Remove, s) })
	for _, tag := range tags.Add {
		if !slices.Contains(result, tag) {
			result = append(result, tag)
		}
	}
	return result
}

func tagDelta(current, desired []string) TagChanges {
	var change TagChanges
	for _, tag := range desired {
		if !slices.Contains(current, tag) {
			change.Add = append(change.Add, tag)
		}
	}
	for _, tag := range current {
		if !slices.Contains(desired, tag) {
			change.Remove = append(change.Remove, tag)
		}
	}
	return change
}

var privatePrice = regexp.MustCompile(`(低于|少于|最低(接单|时薪|价|报价)?|起步价|不低于)[¥￥人民币0-9一二三四五六七八九十百千万]|[0-9]+(元|块)(以下|起接)|不(用叫我|接.{0,8}单)`)

func (tags TagChanges) edit(current []string) ([]string, error) {
	seen := map[string]bool{}
	for _, list := range [][]string{tags.Add, tags.Remove} {
		for i, tag := range list {
			tag = strings.TrimSpace(tag)
			if tag == "" || seen[tag] {
				return nil, ErrTags
			}
			seen[tag] = true
			list[i] = tag
		}
	}
	for _, tag := range tags.Add {
		if privatePrice.MatchString(strings.Join(strings.Fields(tag), "")) {
			return nil, ErrPreference
		}
	}
	normalized, err := profile.NormalizeTags(tags.apply(current))
	if err != nil {
		return nil, ErrTags
	}
	return normalized, nil
}

func recordIndex(records []calendar.Availability, id int64) int {
	return slices.IndexFunc(records, func(a calendar.Availability) bool { return a.ID == id })
}

func (e *Editor) project() {
	e.Conflict = ""
	e.Preview = e.Current
	p := e.Pending
	if p == nil {
		return
	}
	e.Preview.Tags = p.Tags.apply(e.Current.Tags)
	if len(p.Tags.Add)+len(p.Tags.Remove) > 0 {
		if _, err := profile.NormalizeTags(e.Preview.Tags); err != nil {
			e.Conflict = "tags"
		}
	}
	records := slices.Clone(e.Current.Availabilities)
	for _, edit := range p.Availabilities {
		i := recordIndex(records, edit.ID)
		if edit.Before != nil && (i < 0 || !calendar.SameInput(records[i].AvailabilityInput, *edit.Before)) {
			e.Conflict = "availability_changes"
		}
		if edit.After == nil {
			if i >= 0 {
				records = slices.Delete(records, i, i+1)
			}
			continue
		}
		a := calendar.Availability{ID: edit.ID}
		if i >= 0 {
			a = records[i]
		}
		a.AvailabilityInput = *edit.After
		a.FirstSlot = nil
		if a.Repeat == calendar.Weekly {
			a.FirstSlot = new(a.Slot)
		}
		if i >= 0 {
			records[i] = a
		} else {
			records = append(records, a)
		}
	}
	e.Preview.Availabilities = records
}

func Stage(ctx context.Context, tx *sql.Tx, id, userID int64, changes Changes, replace bool) (Editor, *statechange.Update, error) {
	e, err := Read(ctx, tx, id, userID)
	if err != nil {
		return e, nil, err
	}
	before := e.Preview
	if e.Pending == nil || replace {
		e.Pending = &Pending{}
		e.project()
	}
	if changes.TagChanges != nil {
		tags, err := changes.TagChanges.edit(e.Preview.Tags)
		if err != nil {
			return e, nil, err
		}
		e.Pending.Tags = tagDelta(e.Current.Tags, tags)
	}
	for _, change := range changes.AvailabilityChanges {
		if err := e.editRecord(change); err != nil {
			return e, nil, err
		}
		e.project()
	}
	p := e.Pending
	var rawChanges *string
	if len(p.Tags.Add)+len(p.Tags.Remove)+len(p.Availabilities) == 0 {
		e.Pending = nil
	} else {
		raw, marshalErr := json.Marshal(p)
		if marshalErr != nil {
			return e, nil, marshalErr
		}
		rawChanges = new(string(raw))
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO seller_profile_previews (conversation_id,user_id,next_preview_id,changes) VALUES (?,?,?,?)
		ON CONFLICT(conversation_id) DO UPDATE SET next_preview_id=excluded.next_preview_id, changes=excluded.changes`, id, userID, e.nextPreviewID, rawChanges)
	if err != nil {
		return e, nil, err
	}
	e.project()
	update, err := valuesUpdate(before, e.Preview, "preview", "edit_seller_preview")
	return e, update, err
}

func (e *Editor) editRecord(ch AvailabilityChange) error {
	p := e.Pending
	var id int64
	var input calendar.AvailabilityInput
	var before *calendar.AvailabilityInput
	switch ch.Op {
	case "add":
		if ch.ID != nil || ch.StartAt == nil || ch.EndAt == nil {
			return calendar.ErrInvalidRequest
		}
		id = e.nextPreviewID
		e.nextPreviewID--
	case "update", "remove":
		if ch.ID == nil || *ch.ID == 0 {
			return calendar.ErrInvalidRequest
		}
		id = *ch.ID
		i := recordIndex(e.Preview.Availabilities, id)
		if i < 0 {
			return calendar.ErrAvailabilityNotFound
		}
		input = e.Preview.Availabilities[i].AvailabilityInput
		if index := recordIndex(e.Current.Availabilities, id); index >= 0 {
			before = new(e.Current.Availabilities[index].AvailabilityInput)
		} else if id > 0 {
			return calendar.ErrAvailabilityNotFound
		}
		if (input.Repeat == calendar.Weekly || before != nil && before.Repeat == calendar.Weekly) && ch.Scope != "series" {
			return ErrWeeklyScope
		}
		if ch.Scope == "series" && input.Repeat != calendar.Weekly && (before == nil || before.Repeat != calendar.Weekly) {
			return calendar.ErrInvalidRequest
		}
	default:
		return calendar.ErrInvalidRequest
	}
	if ch.Scope != "" && ch.Scope != "series" && ch.Scope != "once" {
		return calendar.ErrInvalidRequest
	}
	var after *calendar.AvailabilityInput
	if ch.Op == "remove" {
		if ch.StartAt != nil || ch.EndAt != nil || ch.Repeat != nil {
			return calendar.ErrInvalidRequest
		}
	} else {
		if ch.StartAt != nil {
			input.StartAt = ch.StartAt.UTC()
		}
		if ch.EndAt != nil {
			input.EndAt = ch.EndAt.UTC()
		}
		if ch.Repeat != nil {
			input.Repeat = *ch.Repeat
		}
		if !input.Valid() {
			return calendar.ErrInvalidRequest
		}
		after = &input
	}
	p.Availabilities = slices.DeleteFunc(p.Availabilities, func(a calendar.Edit) bool { return a.ID == id })
	if before == nil && after == nil || before != nil && after != nil && calendar.SameInput(*before, *after) {
		return nil
	}
	p.Availabilities = append(p.Availabilities, calendar.Edit{ID: id, Before: before, After: after})
	return nil
}

func Save(ctx context.Context, tx *sql.Tx, id, userID int64) (Editor, *statechange.Update, error) {
	e, err := Read(ctx, tx, id, userID)
	if err != nil || e.Pending == nil {
		return e, nil, err
	}
	p := e.Pending
	if e.Conflict == "availability_changes" {
		return e, nil, calendar.ErrAvailabilityConflict
	}
	now := time.Now()
	if len(p.Tags.Add)+len(p.Tags.Remove) > 0 {
		if err := profile.UpdateTags(ctx, tx, userID, e.Preview.Tags, now); err != nil {
			if errors.Is(err, profile.ErrListingTags) {
				return e, nil, ErrTags
			}
			return e, nil, err
		}
	}
	if err := calendar.ApplyEdits(ctx, tx, userID, p.Availabilities, now); err != nil {
		return e, nil, err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE seller_profile_previews SET changes=NULL WHERE conversation_id=? AND user_id=?", id, userID); err != nil {
		return e, nil, err
	}
	after, err := Read(ctx, tx, id, userID)
	if err != nil {
		return after, nil, err
	}
	update, err := valuesUpdate(e.Current, after.Current, "current", "save_seller_profile")
	return after, update, err
}
