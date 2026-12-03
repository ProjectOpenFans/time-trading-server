package profile

import (
	"slices"
	"testing"
	"time"
)

func TestSearchHandlePrefixAndNicknameSubstring(t *testing.T) {
	s := newProfileService(t)
	addListUsers(t, s, 2, 3, 4, 5)
	s.now = func() time.Time { return time.Unix(100, 0) }
	for i, p := range []struct{ handle, nickname string }{
		{"ANN", "安娜"}, {"ANNA", "小ann同学"}, {"ZHOU35", "ann"},
		{"XANN", "阿远_100%"}, {"7ANN", "周远山"},
	} {
		input := sampleIdentity()
		input.Handle, input.Nickname = p.handle, p.nickname
		id := int64(i + 1)
		if err := createTestProfile(t.Context(), s, id, input); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateListing(t.Context(), id, sampleListing(s.now(), "摄影")); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"ann", []string{"ANN", "ZHOU35", "ANNA"}},
		{" @AnN ", []string{"ANN", "ANNA"}},
		{"@远", []string{"7ANN", "XANN"}},
		{"7", []string{"7ANN"}},
		{"%", []string{"XANN"}},
		{"_", []string{"XANN"}},
		{"hou", nil},
		{"摄影", nil},
	} {
		t.Run(tc.query, func(t *testing.T) {
			items, err := s.Search(t.Context(), tc.query)
			if err != nil {
				t.Fatal(err)
			}
			var handles []string
			for _, item := range items {
				handles = append(handles, item.Handle)
			}
			if !slices.Equal(handles, tc.want) {
				t.Fatalf("search %q = %v, want %v", tc.query, handles, tc.want)
			}
		})
	}
}

func TestSearchRanksExactMatchBeforeLimitingToTen(t *testing.T) {
	s := newProfileService(t)
	s.now = func() time.Time { return time.Unix(1, 0) }
	input := sampleIdentity()
	input.Handle = "USER"
	if err := createTestProfile(t.Context(), s, 1, input); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateListing(t.Context(), 1, sampleListing(s.now(), "摄影")); err != nil {
		t.Fatal(err)
	}
	for id := int64(2); id <= 12; id++ {
		addListUsers(t, s, id)
		saveListProfile(t, s, id, 100, "摄影")
	}
	items, err := s.Search(t.Context(), "user")
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, item := range items {
		ids = append(ids, item.UserID)
	}
	if want := []int64{1, 12, 11, 10, 9, 8, 7, 6, 5, 4}; !slices.Equal(ids, want) {
		t.Fatalf("first ten users = %v, want %v", ids, want)
	}
}
