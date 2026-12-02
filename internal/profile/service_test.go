package profile

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/sqlite"
)

func sampleInput() Input {
	return Input{
		Identity: Identity{
			Handle: "MING", Nickname: "小明", City: "上海", Gender: "male",
			Avatar: "https://bucket.cos.ap-shanghai.myqcloud.com/avatar.png",
		},
		Bio: "周末写 Go", Tags: []string{"Go", "摄影"},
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

func createTestProfile(ctx context.Context, s *Service, userID int64, input Input) error {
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
	in := Input{
		Identity: Identity{
			Handle: "MING", Nickname: strings.Repeat("名", 30), City: "香港", Gender: "female",
			Avatar: "http://example.com/" + strings.Repeat("a", 2048-len("http://example.com/")),
		},
		Bio: strings.Repeat("文", 40), Tags: []string{strings.Repeat("字", 20), "Go", "go"},
	}
	got, err := in.normalize()
	if err != nil || !reflect.DeepEqual(got, in) {
		t.Fatalf("at field limits: input = %+v, error = %v", got, err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Input)
	}{
		{"empty nickname", func(p *Input) { p.Nickname = "　" }},
		{"long nickname", func(p *Input) { p.Nickname += "名" }},
		{"newline prefix", func(p *Input) { p.Nickname = "\n小明" }},
		{"invalid UTF-8", func(p *Input) { p.City = "\xff" }},
		{"long bio", func(p *Input) { p.Bio += "文" }},
		{"line separator", func(p *Input) { p.Bio = "文\u2028" }},
		{"empty city", func(p *Input) { p.City = " " }},
		{"unsupported city", func(p *Input) { p.City = "广州" }},
		{"city suffix", func(p *Input) { p.City += "市" }},
		{"control in city", func(p *Input) { p.City = "上\t海" }},
		{"missing gender", func(p *Input) { p.Gender = "" }},
		{"gender case", func(p *Input) { p.Gender = "Female" }},
		{"empty tags", func(p *Input) { p.Tags = []string{} }},
		{"empty tag", func(p *Input) { p.Tags = []string{" "} }},
		{"long tag", func(p *Input) { p.Tags = []string{strings.Repeat("字", 21)} }},
		{"control in tag", func(p *Input) { p.Tags = []string{"Go\r"} }},
		{"duplicate tag", func(p *Input) { p.Tags = []string{"Go", "　Go "} }},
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
	for _, value := range []string{
		"https://bucket.cos.ap-shanghai.myqcloud.com/a.png?size=2", "http://localhost:8080/a.png",
		"https://[::1]/头像", "https://example.com/a%20b.png",
	} {
		if !validAvatar(value) {
			t.Errorf("rejected %q", value)
		}
	}
	for _, value := range []string{
		"", "/a.png", "example.com/a.png", "https:///a.png", "javascript:alert", "data:image/png",
		"https://name@host/a", "https://name:pass@host/a", "https://@host/a", "https://:8080/a",
		"https://bad..host/a", "https://[bad]/a", "https://host:65536/a", "https://host/a b",
		"https://host/a　b", "https://host/a\nb", "https://host/" + strings.Repeat("字", 680),
	} {
		if validAvatar(value) {
			t.Errorf("accepted %q", value)
		}
	}
}

func TestProfileTimestampsAndNormalization(t *testing.T) {
	s := newProfileService(t)
	now := time.Unix(100, 900).UTC()
	s.now = func() time.Time { return now }
	ctx := t.Context()
	in := sampleInput()
	in.Nickname = " 小明　"
	in.Tags = []string{" Go ", "摄影"}
	if err := createTestProfile(ctx, s, 1, in); err != nil {
		t.Fatal(err)
	}
	p, err := s.GetByUserID(ctx, 1)
	if err != nil || !reflect.DeepEqual(p.Input, sampleInput()) {
		t.Fatalf("created profile = %+v, error = %v", p, err)
	}
	start := now.Truncate(time.Second)
	if p.CreatedAt != start || p.UpdatedAt != start || in.Tags[0] != " Go " {
		t.Fatalf("timestamps or input tags differ: %+v, %v", p, in.Tags)
	}
	for _, offset := range []time.Duration{0, time.Second} {
		now = start.Add(offset)
		in.Bio = "　 "
		p, err = s.Update(ctx, 1, in)
		if err != nil || p.CreatedAt != start || p.UpdatedAt != now || p.Bio != "" {
			t.Fatalf("updated profile = %+v, error = %v", p, err)
		}
		stored, err := s.GetByUserID(ctx, 1)
		if err != nil || !reflect.DeepEqual(stored, p) {
			t.Fatalf("stored = %+v, want %+v, error = %v", stored, p, err)
		}
	}
}

func TestProfileRollbackAndCascade(t *testing.T) {
	s := newProfileService(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`CREATE TRIGGER reject_tag BEFORE INSERT ON profile_tags
		WHEN NEW.tag = 'blocked' BEGIN SELECT RAISE(ABORT, 'tag failure'); END`); err != nil {
		t.Fatal(err)
	}
	rejected := sampleInput()
	rejected.Nickname = "新名字"
	rejected.Tags = []string{"first", "blocked"}
	if err := createTestProfile(ctx, s, 1, rejected); err == nil {
		t.Fatal("creation succeeded with rejected tag")
	}
	if _, err := s.GetByUserID(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after rejected creation: %v", err)
	}
	if err := createTestProfile(ctx, s, 1, sampleInput()); err != nil {
		t.Fatal(err)
	}
	original, err := s.GetByUserID(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(ctx, 1, rejected); err == nil {
		t.Fatal("update succeeded with rejected tag")
	}
	stored, err := s.GetByUserID(ctx, 1)
	if err != nil || !reflect.DeepEqual(stored, original) {
		t.Fatalf("after rejected update: %+v, error = %v", stored, err)
	}
	if _, err := s.db.Exec("DELETE FROM users WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	var profiles, tags int
	err = s.db.QueryRow("SELECT (SELECT count(*) FROM profiles), (SELECT count(*) FROM profile_tags)").Scan(&profiles, &tags)
	if err != nil || profiles != 0 || tags != 0 {
		t.Fatalf("after cascade: profiles = %d, tags = %d, error = %v", profiles, tags, err)
	}
}
