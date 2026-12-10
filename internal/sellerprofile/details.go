package sellerprofile

import (
	"context"
	"database/sql"
	"reflect"
	"time"

	"time-trading-server/internal/profile"
)

type ProfileFields struct {
	profile.Identity
	Bio                     string   `json:"bio"`
	ExpectedHourlyRateCents int64    `json:"expected_hourly_rate_cents"`
	AttachmentFileIDs       []string `json:"attachment_file_ids"`
	TradingPreferences      []string `json:"trading_preferences"`
}

type ProfileChanges struct {
	Nickname                *string   `json:"nickname,omitempty"`
	City                    *string   `json:"city,omitempty"`
	Gender                  *string   `json:"gender,omitempty"`
	AvatarFileID            *string   `json:"avatar_file_id,omitempty"`
	Bio                     *string   `json:"bio,omitempty"`
	ExpectedHourlyRateCents *int64    `json:"expected_hourly_rate_cents,omitempty"`
	AttachmentFileIDs       *[]string `json:"attachment_file_ids,omitempty"`
	TradingPreferences      *[]string `json:"trading_preferences,omitempty"`
}

func assign[T any](dst *T, value *T) {
	if value != nil {
		*dst = *value
	}
}

func (p ProfileChanges) apply(v ProfileFields) ProfileFields {
	assign(&v.Nickname, p.Nickname)
	assign(&v.City, p.City)
	assign(&v.Gender, p.Gender)
	if p.AvatarFileID != nil {
		v.AvatarFileID = p.AvatarFileID
		if *p.AvatarFileID == "" {
			v.AvatarFileID = nil
		}
	}
	assign(&v.Bio, p.Bio)
	assign(&v.ExpectedHourlyRateCents, p.ExpectedHourlyRateCents)
	assign(&v.AttachmentFileIDs, p.AttachmentFileIDs)
	assign(&v.TradingPreferences, p.TradingPreferences)
	return v
}

func (p ProfileChanges) listing(tags *[]string) profile.ListingPatch {
	return profile.ListingPatch{Tags: tags, Bio: p.Bio, AttachmentFileIDs: p.AttachmentFileIDs, TradingPreferences: p.TradingPreferences, ExpectedHourlyRateCents: p.ExpectedHourlyRateCents}
}

func (p ProfileChanges) identityChanged() bool {
	return p.Nickname != nil || p.City != nil || p.Gender != nil || p.AvatarFileID != nil
}

func (p ProfileChanges) saveFields(ctx context.Context, tx *sql.Tx, userID int64, current ProfileFields, tags *[]string, now time.Time) error {
	var identity *profile.Identity
	if p.identityChanged() {
		identity = new(p.apply(current).Identity)
	}
	return profile.UpdateSellerInTx(ctx, tx, userID, identity, p.listing(tags), now)
}

func difference[T any](before, after T) *T {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	return &after
}

func avatarID(v ProfileFields) string {
	if v.AvatarFileID == nil {
		return ""
	}
	return *v.AvatarFileID
}

func (e *Editor) stageProfile(ctx context.Context, tx *sql.Tx, userID int64, patch ProfileChanges) error {
	v := patch.apply(e.Preview.ProfileFields)
	if patch.identityChanged() {
		identity, err := profile.ValidateIdentity(ctx, tx, userID, v.Identity)
		if err != nil {
			return err
		}
		v.Identity = identity
	}
	listing, err := patch.listing(nil).Normalized(ctx, tx, userID)
	if err != nil {
		return err
	}
	assign(&v.Bio, listing.Bio)
	assign(&v.TradingPreferences, listing.TradingPreferences)
	p := profileDifference(e.Current.ProfileFields, v)
	e.Pending.ProfileChanges = nil
	if p != (ProfileChanges{}) {
		e.Pending.ProfileChanges = &p
	}
	return nil
}

func profileDifference(c, v ProfileFields) ProfileChanges {
	return ProfileChanges{
		Nickname: difference(c.Nickname, v.Nickname), City: difference(c.City, v.City), Gender: difference(c.Gender, v.Gender),
		AvatarFileID: difference(avatarID(c), avatarID(v)), Bio: difference(c.Bio, v.Bio),
		ExpectedHourlyRateCents: difference(c.ExpectedHourlyRateCents, v.ExpectedHourlyRateCents),
		TradingPreferences:      difference(c.TradingPreferences, v.TradingPreferences), AttachmentFileIDs: difference(c.AttachmentFileIDs, v.AttachmentFileIDs),
	}
}
