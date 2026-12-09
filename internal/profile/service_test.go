package profile

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
	"time-trading-server/internal/sqlite"
	"time-trading-server/internal/testfixture"
)

func sampleIdentity() Identity {
	return Identity{
		Handle: "MING", Nickname: "小明", City: "上海", Gender: "male",
	}
}

func sampleListing(now time.Time, tags ...string) ListingInput {
	start := now.Truncate(time.Minute).Add(time.Hour)
	return ListingInput{
		ListingFields:  ListingFields{Tags: tags, Bio: "周末写 Go", ExpectedHourlyRateCents: new(int64(20000))},
		Availabilities: []calendar.AvailabilityInput{{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}}},
	}
}

func newProfileService(t *testing.T) *Service {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "profile.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err = db.Exec("INSERT INTO users (id, email, password_hash, created_at, updated_at) VALUES (1, 'a@example.com', 'hash', 0, 0)"); err != nil {
		t.Fatal(err)
	}
	return NewService(db)
}

func createTestProfile(ctx context.Context, s *Service, userID int64, input Identity) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := CreateInTx(ctx, tx, userID, input, s.now()); err != nil {
		return err
	}
	return tx.Commit()
}

func TestProfileTextBoundaries(t *testing.T) {
	in := Identity{
		Handle: "MING", Nickname: strings.Repeat("名", 30), City: "香港", Gender: "female",
	}
	got, err := in.normalize()
	if err != nil || !reflect.DeepEqual(got, in) {
		t.Fatalf("at field limits: input = %+v, error = %v", got, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Identity)
	}{
		{"empty nickname", func(p *Identity) { p.Nickname = "　" }},
		{"long nickname", func(p *Identity) { p.Nickname += "名" }},
		{"newline prefix", func(p *Identity) { p.Nickname = "\n小明" }},
		{"invalid UTF-8", func(p *Identity) { p.City = "\xff" }},
		{"empty city", func(p *Identity) { p.City = " " }},
		{"unsupported city", func(p *Identity) { p.City = "广州" }},
		{"city suffix", func(p *Identity) { p.City += "市" }},
		{"control in city", func(p *Identity) { p.City = "上\t海" }},
		{"missing gender", func(p *Identity) { p.Gender = "" }},
		{"gender case", func(p *Identity) { p.Gender = "Female" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := in
			tc.edit(&invalid)
			if _, err := invalid.normalize(); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestProfileAvatar(t *testing.T) {
	s := newProfileService(t)
	ctx := t.Context()
	in := sampleIdentity()
	if err := createTestProfile(ctx, s, 1, in); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, "INSERT INTO users(id,email,password_hash,created_at,updated_at) VALUES(2,'other','hash',0,0)"); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		id, purpose string
		owner       int64
	}{{"mine", "avatar", 1}, {"theirs", "avatar", 2}, {"wrong-purpose", "portfolio", 1}} {
		if err := testfixture.ReadyFile(ctx, s.db, v.owner, v.purpose, v.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"theirs", "wrong-purpose", "missing"} {
		in.AvatarFileID = &id
		if _, err := s.Update(ctx, 1, in); !errors.Is(err, ErrInvalidRequest) {
			t.Fatal(id, err)
		}
	}
	in.AvatarFileID = new("mine")
	got, err := s.Update(ctx, 1, in)
	if err != nil || got.Avatar != "/api/files/mine" {
		t.Fatal(got, err)
	}
}

func TestProfileTimestampsAndNormalization(t *testing.T) {
	s := newProfileService(t)
	now := time.Unix(100, 900).UTC()
	s.now = func() time.Time { return now }
	ctx := t.Context()
	in := sampleIdentity()
	in.Nickname = " 小明　"
	if err := createTestProfile(ctx, s, 1, in); err != nil {
		t.Fatal(err)
	}
	p, err := s.GetByUserID(ctx, 1)
	if err != nil || p.Identity != sampleIdentity() || p.HasListed || p.ExpectedHourlyRateCents != nil {
		t.Fatalf("created profile = %+v, error = %v", p, err)
	}
	start := now.Truncate(time.Second)
	if p.CreatedAt != start || p.UpdatedAt != start {
		t.Fatalf("timestamps differ: %+v", p)
	}
	for _, offset := range []time.Duration{0, time.Second} {
		now = start.Add(offset)
		in.Nickname = " 小红　"
		p, err = s.Update(ctx, 1, in)
		if err != nil || p.CreatedAt != start || p.UpdatedAt != now || p.Nickname != "小红" {
			t.Fatalf("updated profile = %+v, error = %v", p, err)
		}
		stored, err := s.GetByUserID(ctx, 1)
		if err != nil || !reflect.DeepEqual(stored, p) {
			t.Fatalf("stored = %+v, want %+v, error = %v", stored, p, err)
		}
	}
}

func TestListingTagRollbackAndCascade(t *testing.T) {
	s := newProfileService(t)
	ctx := t.Context()
	if err := createTestProfile(ctx, s, 1, sampleIdentity()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER reject_tag BEFORE INSERT ON listing_tags
		WHEN NEW.tag = 'blocked' BEGIN SELECT RAISE(ABORT, 'tag failure'); END`); err != nil {
		t.Fatal(err)
	}
	rejected := sampleListing(s.now(), "first", "blocked")
	if _, err := s.CreateListing(ctx, 1, rejected); err == nil {
		t.Fatal("creation succeeded with rejected tag")
	}
	if _, err := s.GetListing(ctx, 1); !errors.Is(err, ErrListingRequired) {
		t.Fatalf("after rejected creation: %v", err)
	}
	original, err := s.CreateListing(ctx, 1, sampleListing(s.now(), "摄影"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateListing(ctx, 1, ListingPatch{Tags: &rejected.Tags, Bio: new("新简介")}); err == nil {
		t.Fatal("update succeeded with rejected tag")
	}
	stored, err := s.GetListing(ctx, 1)
	if err != nil || !reflect.DeepEqual(stored, original) {
		t.Fatalf("after rejected update: %+v, error = %v", stored, err)
	}
	if _, err := s.db.Exec("DELETE FROM users WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	var profiles, listings, tags, slots int
	err = s.db.QueryRow(`SELECT (SELECT count(*) FROM profiles), (SELECT count(*) FROM seller_listings),
		(SELECT count(*) FROM listing_tags), (SELECT count(*) FROM calendar_availabilities)`).Scan(&profiles, &listings, &tags, &slots)
	if err != nil || profiles != 0 || listings != 0 || tags != 0 || slots != 0 {
		t.Fatalf("after cascade: profiles = %d, listings = %d, tags = %d, slots = %d, error = %v", profiles, listings, tags, slots, err)
	}
}

func TestPublicProfileTimestampTracksPublicListingChanges(t *testing.T) {
	s := newProfileService(t)
	now := time.Unix(100, 0).UTC()
	s.now = func() time.Time { return now }
	ctx := t.Context()
	if err := createTestProfile(ctx, s, 1, sampleIdentity()); err != nil {
		t.Fatal(err)
	}
	check := func(want time.Time) {
		t.Helper()
		got, err := s.GetByUserID(ctx, 1)
		if err != nil || !got.UpdatedAt.Equal(want) {
			t.Fatalf("public updated_at = %v, want %v, err = %v", got.UpdatedAt, want, err)
		}
	}
	now = now.Add(time.Millisecond)
	if _, err := s.CreateListing(ctx, 1, sampleListing(now, "摄影")); err != nil {
		t.Fatal(err)
	}
	check(now)
	if err := testfixture.ReadyFile(ctx, s.db, 1, "portfolio", "art"); err != nil {
		t.Fatal(err)
	}
	for _, patch := range []ListingPatch{
		{Tags: &[]string{"设计"}}, {Bio: new("新简介")}, {ExpectedHourlyRateCents: new(int64(23000))},
		{AttachmentFileIDs: &[]string{"art"}},
	} {
		now = now.Add(time.Millisecond)
		if _, err := s.UpdateListing(ctx, 1, patch); err != nil {
			t.Fatal(err)
		}
		check(now)
	}
	lastPublic := now
	now = now.Add(time.Millisecond)
	private, err := s.UpdateListing(ctx, 1, ListingPatch{TradingPreferences: &[]string{"私密"}, Bio: new("新简介"), Tags: &[]string{"设计"}})
	if err != nil || !private.UpdatedAt.Equal(now) {
		t.Fatal(private, err)
	}
	check(lastPublic)
}
