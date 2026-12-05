package profile

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func addListUsers(t *testing.T, s *Service, ids ...int64) {
	t.Helper()
	for _, id := range ids {
		_, err := s.db.ExecContext(t.Context(), `
			INSERT INTO users (id, email, password_hash, created_at, updated_at)
			VALUES (?, ?, 'hash', 0, 0)`, id, fmt.Sprintf("user%d@example.com", id))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func saveListProfile(t *testing.T, s *Service, id, second int64, tags ...string) {
	t.Helper()
	s.now = func() time.Time { return time.Unix(second, 0) }
	input := sampleIdentity()
	input.Handle = fmt.Sprintf("USER%d", id)
	if err := createTestProfile(t.Context(), s, id, input); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateListing(t.Context(), id, sampleListing(s.now(), tags...)); err != nil {
		t.Fatal(err)
	}
}

func expectListPage(t *testing.T, s *Service, query ListQuery, wantIDs ...int64) ListPage {
	t.Helper()
	page, err := s.List(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.UserID)
	}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("query %+v: got %v, want %v", query, ids, wantIDs)
	}
	return page
}

func TestListRejectsInvalidArguments(t *testing.T) {
	s := newProfileService(t)
	for _, query := range []ListQuery{
		{Limit: 0}, {Limit: MaxListLimit + 1},
		{Limit: 1, Cursor: testListCursor(t, listPosition{CreatedAt: 100, UserID: 0})},
		{Limit: 1, Cursor: testListCursor(t, listPosition{CreatedAt: 100, UserID: -1})},
	} {
		_, err := s.List(t.Context(), query)
		if !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("List(%+v) error = %v, want %v", query, err, ErrInvalidRequest)
		}
	}
}

func testListCursor(t *testing.T, p listPosition) string {
	t.Helper()
	cursor, err := (ListCriteria{Sort: SortDefault}).cursorFor(p)
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

func TestListProfileOrderTagsAndPageEnds(t *testing.T) {
	s := newProfileService(t)
	addListUsers(t, s, 7, 9, 12, 15)
	saveListProfile(t, s, 9, 100, "z", "y", "x", "w")
	saveListProfile(t, s, 7, 101, "solo")
	saveListProfile(t, s, 15, 99, "second", "first")
	saveListProfile(t, s, 12, 100, "c", "b", "a")
	wantTags := map[int64][]string{
		7: {"solo"}, 9: {"z", "y", "x"}, 12: {"c", "b", "a"}, 15: {"second", "first"},
	}
	for _, tc := range []struct {
		limit int
		pages [][]int64
	}{
		{1, [][]int64{{7}, {12}, {9}, {15}}},
		{2, [][]int64{{7, 12}, {9, 15}}},
		{3, [][]int64{{7, 12, 9}, {15}}},
		{4, [][]int64{{7, 12, 9, 15}}},
	} {
		t.Run(fmt.Sprintf("limit_%d", tc.limit), func(t *testing.T) {
			query := ListQuery{Limit: tc.limit}
			for i, ids := range tc.pages {
				page := expectListPage(t, s, query, ids...)
				for _, item := range page.Items {
					if !slices.Equal(item.Tags, wantTags[item.UserID]) {
						t.Fatalf("user %d: tags = %v, want %v", item.UserID, item.Tags, wantTags[item.UserID])
					}
				}
				wantNext := i+1 < len(tc.pages)
				if (page.NextCursor != nil) != wantNext {
					t.Fatalf("page %d: next = %v, want another page = %t", i+1, page.NextCursor, wantNext)
				}
				if wantNext {
					query.Cursor = *page.NextCursor
				}
			}
		})
	}
}

func TestListAcrossProfileWrites(t *testing.T) {
	s := newProfileService(t)
	addListUsers(t, s, 7, 8, 9, 12, 15)
	for _, id := range []int64{12, 9, 7} {
		saveListProfile(t, s, id, 100, "original")
	}
	first := expectListPage(t, s, ListQuery{Limit: 2}, 12, 9)
	if first.Summary.ListedUserCount != 3 || first.Summary.TotalAvailableMinutes7D != 180 {
		t.Fatalf("first page summary = %+v", first.Summary)
	}
	wantCursor := testListCursor(t, listPosition{CreatedAt: 100, UserID: 9})
	if first.NextCursor == nil || *first.NextCursor != wantCursor {
		t.Fatalf("next = %v, want %s", first.NextCursor, wantCursor)
	}
	saveListProfile(t, s, 8, 100, "eight")
	saveListProfile(t, s, 15, 100, "fifteen")
	s.now = func() time.Time { return time.Unix(200, 0) }
	edited := []string{"edited"}
	if _, err := s.UpdateListing(t.Context(), 7, ListingPatch{Tags: &edited}); err != nil {
		t.Fatal(err)
	}
	next := ListQuery{Limit: 2, Cursor: *first.NextCursor}
	second := expectListPage(t, s, next, 8, 7)
	if second.Summary.ListedUserCount != 5 || second.Summary.TotalAvailableMinutes7D != 300 {
		t.Fatalf("summary after listing two more sellers = %+v", second.Summary)
	}
	if second.NextCursor != nil || !slices.Equal(second.Items[1].Tags, []string{"edited"}) {
		t.Fatalf("after edits: %+v", second)
	}
	expectListPage(t, s, ListQuery{Limit: 2}, 15, 12)

	if _, err := s.db.ExecContext(t.Context(), "DELETE FROM profiles WHERE user_id = ?", first.Items[1].UserID); err != nil {
		t.Fatal(err)
	}
	expectListPage(t, s, next, 8, 7)
	end := expectListPage(t, s, ListQuery{Limit: 2, Cursor: testListCursor(t, listPosition{CreatedAt: 100, UserID: 7})})
	if end.Summary.ListedUserCount != 4 || end.Summary.TotalAvailableMinutes7D != 240 {
		t.Fatalf("empty page summary after deleting a seller = %+v", end.Summary)
	}
	if end.Items == nil || end.NextCursor != nil {
		t.Fatalf("exhausted page = %+v", end)
	}
}
