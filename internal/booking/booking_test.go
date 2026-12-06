package booking

import (
	"errors"
	"strings"
	"testing"
	"time"

	"time-trading-server/internal/calendar"
)

func TestBookingInputBounds(t *testing.T) {
	start := time.Date(2030, 1, 4, 8, 3, 0, 0, time.UTC)
	valid := Input{BuyRequestID: 1, SellerID: 2, Terms: Terms{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(5 * time.Minute)}, PriceCents: 1, Title: "  咨询  "}}
	for _, tc := range []struct {
		name   string
		change func(*Input)
	}{
		{"missing request", func(in *Input) { in.BuyRequestID = 0 }},
		{"self", func(in *Input) { in.SellerID = 1 }},
		{"no seller", func(in *Input) { in.SellerID = 0 }},
		{"zero price", func(in *Input) { in.PriceCents = 0 }},
		{"negative price", func(in *Input) { in.PriceCents = -1 }},
		{"over price", func(in *Input) { in.PriceCents = 100_000_001 }},
		{"zero length", func(in *Input) { in.EndAt = start }},
		{"reversed", func(in *Input) { in.EndAt = start.Add(-time.Hour) }},
		{"over one day", func(in *Input) { in.EndAt = start.Add(24*time.Hour + 15*time.Minute) }},
		{"fractional start", func(in *Input) { in.StartAt = start.Add(time.Nanosecond) }},
		{"off grid end", func(in *Input) { in.EndAt = in.EndAt.Add(time.Second) }},
		{"four minutes", func(in *Input) { in.EndAt = start.Add(4 * time.Minute) }},
		{"one second short", func(in *Input) { in.EndAt = start.Add(5*time.Minute - time.Second) }},
		{"blank", func(in *Input) { in.Title = "　 " }},
		{"control before trim", func(in *Input) { in.Title = "hello\n" }},
		{"line separator", func(in *Input) { in.Title = "\u2028hello" }},
		{"paragraph separator", func(in *Input) { in.Title = "a\u2029b" }},
		{"malformed utf8", func(in *Input) { in.Title = string([]byte{0xff}) }},
		{"over length", func(in *Input) { in.Title = strings.Repeat("约", 201) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			tc.change(&in)
			if _, err := in.normalize(1); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if in, err := valid.normalize(1); err != nil || in.Title != "咨询" {
		t.Fatalf("minimum: %+v, %v", in, err)
	}
	valid.PriceCents = 100_000_000
	valid.EndAt = start.Add(time.Hour)
	valid.StartAt = start.In(time.FixedZone("odd", 60))
	valid.Title = strings.Repeat("约", 200)
	if _, err := valid.normalize(1); err != nil {
		t.Fatal(err)
	}
	valid.EndAt = start.Add(24 * time.Hour)
	valid.PriceCents = 99_999_984
	if _, err := valid.normalize(1); err != nil {
		t.Fatal(err)
	}
}
