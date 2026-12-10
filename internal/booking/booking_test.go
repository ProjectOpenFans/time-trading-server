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
	valid := Agreement{BuyRequestID: 1, SellerID: 2, VersionInput: VersionInput{Details: "讨论约定主题", MeetingMode: "online", Slot: calendar.Slot{StartAt: start, EndAt: start.Add(5 * time.Minute)}, HourlyRateCents: 100, Title: "  咨询  "}}
	for _, tc := range []struct {
		name   string
		change func(*Agreement)
	}{
		{"missing request", func(in *Agreement) { in.BuyRequestID = 0 }},
		{"self", func(in *Agreement) { in.SellerID = 1 }},
		{"no seller", func(in *Agreement) { in.SellerID = 0 }},
		{"zero price", func(in *Agreement) { in.HourlyRateCents = 0 }},
		{"negative price", func(in *Agreement) { in.HourlyRateCents = -1 }},
		{"fractional yuan hourly rate", func(in *Agreement) { in.HourlyRateCents = 100_000_001 }},
		{"over total at five minutes", func(in *Agreement) { in.HourlyRateCents = 1_200_000_100 }},
		{"zero length", func(in *Agreement) { in.EndAt = start }},
		{"reversed", func(in *Agreement) { in.EndAt = start.Add(-time.Hour) }},
		{"over one day", func(in *Agreement) { in.EndAt = start.Add(24*time.Hour + 15*time.Minute) }},
		{"fractional start", func(in *Agreement) { in.StartAt = start.Add(time.Nanosecond) }},
		{"off grid end", func(in *Agreement) { in.EndAt = in.EndAt.Add(time.Second) }},
		{"four minutes", func(in *Agreement) { in.EndAt = start.Add(4 * time.Minute) }},
		{"one second short", func(in *Agreement) { in.EndAt = start.Add(5*time.Minute - time.Second) }},
		{"blank", func(in *Agreement) { in.Title = "　 " }},
		{"control before trim", func(in *Agreement) { in.Title = "hello\n" }},
		{"line separator", func(in *Agreement) { in.Title = "\u2028hello" }},
		{"paragraph separator", func(in *Agreement) { in.Title = "a\u2029b" }},
		{"malformed utf8", func(in *Agreement) { in.Title = string([]byte{0xff}) }},
		{"over length", func(in *Agreement) { in.Title = strings.Repeat("约", 201) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := valid
			tc.change(&in)
			if _, err := in.terms(1); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	if in, err := valid.terms(1); err != nil || in.Title != "咨询" {
		t.Fatalf("minimum: %+v, %v", in, err)
	}
	valid.HourlyRateCents = 1_200_000_000
	if in, err := valid.terms(1); err != nil || in.TotalPriceCents != 100_000_000 {
		t.Fatal("five minutes at the contract total limit", in, err)
	}
	valid.HourlyRateCents = 100_000_000
	valid.EndAt = start.Add(time.Hour)
	valid.StartAt = start.In(time.FixedZone("odd", 60))
	valid.Title = strings.Repeat("约", 200)
	if _, err := valid.terms(1); err != nil {
		t.Fatal(err)
	}
	valid.EndAt = start.Add(24 * time.Hour)
	valid.HourlyRateCents = 4_166_600
	if _, err := valid.terms(1); err != nil {
		t.Fatal(err)
	}
}
