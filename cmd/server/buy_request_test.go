package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"time-trading-server/internal/buyrequest"
)

func TestConsoleBuyRequestSamples(t *testing.T) {
	withAPIConsoleSession(t, func(h http.Handler, buyer *http.Cookie) {
		const path = "/api/buy-requests"
		page := serverRequest(t.Context(), h, "GET", "/api-console", "", nil)
		for _, route := range []string{"POST " + path, "GET " + path, "GET " + path + "/:id", "PATCH " + path + "/:id", "DELETE " + path + "/:id", "POST " + path + "/:id/publish"} {
			if !strings.Contains(page.Body.String(), `data-route="`+route+`"`) {
				t.Error(route)
			}
		}
		resp := serverRequest(t.Context(), h, "GET", path, "", buyer)
		var list struct{ Items []buyrequest.BuyRequest }
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &list) != nil || len(list.Items) != 4 {
			t.Fatal(resp.Body)
		}
		seller := serverRequest(t.Context(), h, "POST", "/api/auth/login", `{"email":"photo-seller@example.test","password":"time-trading-demo"}`, nil)
		cookies := seller.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatal(seller.Body)
		}
		var open, targeted bool
		for _, r := range list.Items {
			switch r.Status {
			case buyrequest.Draft:
				open = r.TargetUserID == nil && r.ExpectedTotalPriceCents != nil && *r.ExpectedTotalPriceCents == 49999 &&
					r.DurationMinutes == nil && len(r.TimeWindows) == 0 && r.MeetingMode == "" && r.Location == "" && r.PrivateNotes == ""
			case buyrequest.Published:
				targeted = targeted || r.TargetUserID != nil && r.ExpectedTotalPriceCents != nil && r.DurationMinutes != nil && len(r.TimeWindows) == 1 &&
					r.MeetingMode == "offline" && r.Location == "西湖附近" && r.PrivateNotes != ""
				if r.PrivateNotes != "" && strings.Contains(page.Body.String(), r.PrivateNotes) {
					t.Fatal("private notes in public console page")
				}
				private := serverRequest(t.Context(), h, "GET", fmt.Sprintf("%s/%d", path, r.ID), "", cookies[0])
				if private.Code != 404 {
					t.Fatalf("target can read buyer's request: %d", private.Code)
				}
			}
		}
		if !open || !targeted {
			t.Fatal(list)
		}
	})
}
