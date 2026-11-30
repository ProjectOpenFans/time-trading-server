package profile

import (
	"errors"
	"testing"
)

func TestNormalizeHandle(t *testing.T) {
	for input, want := range map[string]string{
		"tom": "TOM", "ToM7": "TOM7", "007a": "007A", "a123456789": "A123456789",
	} {
		if got, err := normalizeHandle(input); err != nil || got != want {
			t.Errorf("normalizeHandle(%q) = %q, %v, want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"", "AB", "ABCDEFGHIJK", "007", "1234567890", "@TOM", " TOM", "A_B", "ＡBC", "ſam", "A\x00B"} {
		if _, err := normalizeHandle(input); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("normalizeHandle(%q) returned %v, want invalid request", input, err)
		}
	}
}

func TestConcurrentHandleClaim(t *testing.T) {
	s := newProfileService(t)
	addListUsers(t, s, 2)
	ctx := t.Context()
	start := make(chan struct{})
	results := make(chan error, 2)
	for i, handle := range []string{"Tom7", "tOm7"} {
		go func() {
			input := sampleInput()
			input.Handle = handle
			<-start
			_, _, err := s.Upsert(ctx, int64(i+1), input)
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, ErrHandleTaken) {
		t.Fatalf("concurrent claims returned %v and %v", first, second)
	}
	page, err := s.List(ctx, 2, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].Handle != "TOM7" {
		t.Fatalf("profiles after claims = %+v, %v", page, err)
	}
}
