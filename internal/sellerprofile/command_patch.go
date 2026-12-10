package sellerprofile

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/profile"
)

type commandPatch struct {
	ProfileChanges
	Tags    *[]string               `json:"tags,omitempty"`
	Records []calendar.Edit         `json:"records,omitempty"`
	Dates   []calendar.DateOverride `json:"dates,omitempty"`
}

func between(from, to Values) commandPatch {
	p := commandPatch{ProfileChanges: profileDifference(from.ProfileFields, to.ProfileFields), Tags: difference(from.Tags, to.Tags), Dates: calendar.DateOverrideChanges(from.DateOverrides, to.DateOverrides)}
	old := make(map[int64]calendar.AvailabilityInput, len(from.Availabilities))
	for _, a := range from.Availabilities {
		old[a.ID] = a.AvailabilityInput
	}
	for _, a := range to.Availabilities {
		previous, ok := old[a.ID]
		delete(old, a.ID)
		if !ok || !calendar.SameInput(previous, a.AvailabilityInput) {
			p.Records = append(p.Records, calendar.Edit{ID: a.ID, After: new(a.AvailabilityInput)})
		}
	}
	for _, a := range from.Availabilities {
		if _, ok := old[a.ID]; ok {
			p.Records = append(p.Records, calendar.Edit{ID: a.ID})
		}
	}
	return p
}

func (p commandPatch) matches(current Values) bool {
	if !reflect.DeepEqual(p.ProfileChanges.apply(current.ProfileFields), current.ProfileFields) || p.Tags != nil && !slices.Equal(*p.Tags, current.Tags) {
		return false
	}
	for _, edit := range p.Records {
		i := recordIndex(current.Availabilities, edit.ID)
		if edit.After == nil {
			if i >= 0 {
				return false
			}
		} else if i < 0 || !calendar.SameInput(*edit.After, current.Availabilities[i].AvailabilityInput) {
			return false
		}
	}
	for _, d := range p.Dates {
		if !slices.Equal(d.ApplyTo(current.DateOverrides), current.DateOverrides) {
			return false
		}
	}
	return true
}

func (p commandPatch) fields() []string {
	fields := []string{}
	for _, field := range []struct {
		name    string
		changed bool
	}{
		{"昵称", p.Nickname != nil}, {"城市", p.City != nil}, {"性别", p.Gender != nil}, {"头像", p.AvatarFileID != nil}, {"简介", p.Bio != nil}, {"照片", p.AttachmentFileIDs != nil},
		{"标签", p.Tags != nil}, {"时价", p.ExpectedHourlyRateCents != nil}, {"时间", len(p.Records)+len(p.Dates) > 0}, {"交易倾向", p.TradingPreferences != nil},
	} {
		if field.changed {
			fields = append(fields, field.name)
		}
	}
	return fields
}

func (p commandPatch) save(ctx context.Context, tx *sql.Tx, owner int64, current Values, now time.Time) error {
	if err := p.saveFields(ctx, tx, owner, current.ProfileFields, p.Tags, now); err != nil {
		return err
	}
	return calendar.ApplyProfileEdits(ctx, tx, owner, current.Rules, p.Records, p.Dates, now)
}

type commandProblem string

func (p commandProblem) Error() string { return string(p) }

func problemText(err error) string {
	var p commandProblem
	var bound *calendar.BoundBookingsError
	switch {
	case errors.As(err, &p):
		return p.Error()
	case errors.Is(err, calendar.ErrOccupiedTime), errors.As(err, &bound):
		return "所选时段已有预约占用，请选择其他时间。"
	case errors.Is(err, profile.ErrInvalidRequest):
		return "请核对昵称、城市、性别和所选头像。"
	case errors.Is(err, ErrTags), errors.Is(err, profile.ErrListingTags):
		return "需要保留至少一个有效公开标签，最多20个。"
	case errors.Is(err, ErrPreference):
		return "接单门槛应写入私密交易倾向。"
	case errors.Is(err, profile.ErrListingAttachments):
		return "请选择本人已上传的有效照片或作品文件。"
	case errors.Is(err, profile.ErrListingBio):
		return "简介须为单行且最多18字。"
	case errors.Is(err, profile.ErrListingPreferences):
		return "请核对要修改的私密交易倾向。"
	case errors.Is(err, profile.ErrListingRate):
		return "挂牌时价须为正整数元。"
	case errors.Is(err, calendar.ErrInvalidRequest), errors.Is(err, calendar.ErrAvailabilityConflict):
		return "请核对时段的日期、起止时间和重叠情况。"
	}
	return ""
}
