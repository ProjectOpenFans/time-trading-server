package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"time-trading-server/internal/profile"
)

func TestDiscoverySessionRankingAndPrivateValuation(t *testing.T) {
	router, db := authRouter(t, false)
	alice, a := profileAccountWithHandle(t, router, "alice@example.test", "ALICE")
	bob, b := profileAccountWithHandle(t, router, "bob@example.test", "BOB")
	newcomer, _ := profileAccountWithHandle(t, router, "new@example.test", "NEW")
	input := sampleListingRequest()
	if q := createTestListing(t, router, bob, input).HourlyValuation; q != nil {
		t.Fatal("quote before first valuation", q)
	}
	createTestListing(t, router, alice, input)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `UPDATE seller_listings SET look_score=CASE user_id WHEN ? THEN 20 ELSE 6 END,
		suggested_hourly_rate_cents=20000,valuation_explanation='按本人标签估价'`, a); err != nil {
		t.Fatal(err)
	}
	ids := func(cookie *http.Cookie) []int64 {
		resp := profileRequest(router, "GET", usersPath, "", cookie, "")
		raw := resp.Body.String()
		var page profile.ListPage
		if resp.Code != 200 || json.Unmarshal([]byte(raw), &page) != nil || strings.Contains(raw, "valuation") || strings.Contains(raw, "look_score") {
			t.Fatal(resp.Code, raw)
		}
		var got []int64
		for _, p := range page.Items {
			got = append(got, p.UserID)
		}
		return got
	}
	if got := ids(nil); !slices.Equal(got, []int64{a, b}) {
		t.Fatal("guest", got)
	}
	if got := ids(newcomer); !slices.Equal(got, []int64{a, b}) {
		t.Fatal("unlisted", got)
	}
	ids(alice)
	if _, err := db.ExecContext(ctx, `UPDATE discovery_fits SET fit=32,viewer_revision=1,seller_revision=1 WHERE viewer_id=? AND seller_id=?`, a, b); err != nil {
		t.Fatal(err)
	}
	if got := ids(alice); !slices.Equal(got, []int64{b, a}) {
		t.Fatal("personalized", got)
	}
	if got := ids(bob); !slices.Equal(got, []int64{a, b}) {
		t.Fatal("reverse direction", got)
	}
	q := expectListing(t, profileRequest(router, "GET", listingPath, "", alice, ""), 200).HourlyValuation
	if q == nil || q.SuggestedHourlyRateCents != 20000 || q.Explanation != "按本人标签估价" {
		t.Fatal("private quote", q)
	}
	public := profileRequest(router, "GET", fmt.Sprintf("/api/users/%d/profile", a), "", bob, "")
	if public.Code != 200 || strings.Contains(public.Body.String(), "估价") || strings.Contains(public.Body.String(), "valuation") {
		t.Fatal(public.Body.String())
	}
	if resp := profileRequest(router, "PATCH", listingPath, `{"hourly_valuation":{"suggested_hourly_rate_cents":1}}`, alice, ""); resp.Code != 400 {
		t.Fatal("client-supplied quote", resp.Code)
	}
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET expires_at=0 WHERE user_id=?`, a); err != nil {
		t.Fatal(err)
	}
	if got := ids(alice); !slices.Equal(got, []int64{a, b}) {
		t.Fatal("expired session", got)
	}
}
