package agent

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

func TestEditorToolsUseServerSelectedMaterial(t *testing.T) {
	reg := NewRegistry(nil, time.Now)
	catalog, err := LoadCatalog(reg)
	if err != nil || !catalog.AllowsAnonymous("buy-request-editor") || catalog.AllowsAnonymous("seller-profile-editor") || catalog.IsSingleTurn("buy-request-editor") || catalog.IsSingleTurn("seller-profile-editor") {
		t.Fatal(err)
	}
	seller := reg.tools["get_my_availability"]
	start := time.Now().UTC().Truncate(time.Minute)
	exception := calendar.DateOverride{Slot: calendar.Slot{StartAt: start, EndAt: start.Add(time.Hour)}, State: calendar.Unavailable}
	ctx := WithSellerRecords(t.Context(), 9, calendar.Rules{
		Availabilities: []calendar.Availability{{ID: 12, AvailabilityInput: calendar.AvailabilityInput{Repeat: calendar.Weekly}}},
		DateOverrides:  []calendar.DateOverride{exception},
	})
	for _, a := range []Actor{{}, {UserID: 8}} {
		if _, err := seller.Run(ctx, a, `{}`); !errors.Is(err, ErrAuthenticationRequired) {
			t.Fatal(a, err)
		}
	}
	if _, err := seller.Run(ctx, Actor{9}, `{"user_id":8}`); !errors.Is(err, ErrInvalidToolArgs) {
		t.Fatal(err)
	}
	material, err := seller.Run(ctx, Actor{9}, `{}`)
	var rows calendar.Rules
	if err != nil || json.Unmarshal(material, &rows) != nil || len(rows.Availabilities) != 1 || rows.Availabilities[0].ID != 12 ||
		len(rows.DateOverrides) != 1 || rows.DateOverrides[0] != exception {
		t.Fatal(string(material), err)
	}
	e := buyrequest.Editor{}
	e.Pricing = buyrequest.Pricing{Basis: []string{buyrequest.Rate}, HourlyRateCents: new(int64(80000)), RateSource: "buyer"}
	public := WithBuyerEditor(t.Context(), e)
	result, err := reg.tools["get_target_seller"].Run(public, Actor{}, `{}`)
	if err != nil || string(result) != `{"target_seller":null}` {
		t.Fatal(string(result), err)
	}
	if _, err := reg.tools["get_target_seller"].Run(public, Actor{}, `{"id":99}`); !errors.Is(err, ErrInvalidToolArgs) {
		t.Fatal(err)
	}
	result, err = reg.tools["preview_buy_pricing"].Run(public, Actor{}, `{"duration_minutes":90}`)
	var p buyrequest.Pricing
	if err != nil || json.Unmarshal(result, &p) != nil || p.ExpectedTotalPriceCents == nil || *p.ExpectedTotalPriceCents != 120000 || e.Pricing.DurationMinutes != nil {
		t.Fatal(p, err)
	}
}
