package conversation

import (
	"encoding/json"
	"errors"
	"testing"

	"time-trading-server/internal/buyrequest"
)

func TestConfirmPricingWithClearedDerivedField(t *testing.T) {
	s, _, a := conversationDB(t)
	for _, tc := range []struct {
		name, payload string
		exact         bool
	}{
		{"fractional total", `{"hourly_rate_cents":10000,"duration_minutes":25,"expected_total_price_cents":null}`, true},
		{"fractional duration", `{"hourly_rate_cents":10000,"expected_total_price_cents":1,"duration_minutes":null}`, false},
		{"fractional rate", `{"duration_minutes":90,"expected_total_price_cents":10000,"hourly_rate_cents":null}`, true},
		{"exact optional total", `{"hourly_rate_cents":10000,"duration_minutes":60,"expected_total_price_cents":null}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := openChat(t, s, a, BuyRequest).Conversation.ID
			result, err := s.Act(t.Context(), a, id, ActionInput{"confirm", "confirm_pricing", json.RawMessage(tc.payload)})
			if !tc.exact {
				if !errors.Is(err, buyrequest.ErrPricing) {
					t.Fatalf("confirm got %v, want pricing error", err)
				}
				return
			}
			var editor buyrequest.Editor
			if err != nil || json.Unmarshal(result.PinnedCards[0].Data, &editor) != nil || !editor.Pricing.Confirmed || (tc.name == "fractional rate" && editor.HourlyRateCents != nil) || (tc.name != "fractional rate" && editor.ExpectedTotalPriceCents != nil) {
				t.Fatal(editor, err)
			}
		})
	}
}
