package httpapi

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

func TestConcurrentFirstGuestDrafts(t *testing.T) {
	for _, scenario := range []string{"first visit", "after last draft was deleted"} {
		t.Run(scenario, func(t *testing.T) {
			h, _ := authRouter(t, false)
			endpoint := &url.URL{Scheme: "http", Host: "example.test", Path: buyRequestsPath}
			var initial []*http.Cookie
			if scenario == "after last draft was deleted" {
				first := callBuyRequest(h, "POST", "", "{}")
				id := readBuyRequest(t, first, 201).ID
				initial = first.Result().Cookies()
				if len(initial) != 1 {
					t.Fatalf("first draft returned %d cookies", len(initial))
				}
				path := fmt.Sprintf("/%d", id)
				original := &http.Cookie{Name: guestDraftCookie, Value: initial[0].Value}
				readBuyRequest(t, callBuyRequest(h, "GET", path, "", original), 200)
				if resp := callBuyRequest(h, "DELETE", path, "", initial...); resp.Code != 204 {
					t.Fatal(resp.Body)
				}
			}

			var responses [2]*httptest.ResponseRecorder
			var wg sync.WaitGroup
			start := make(chan struct{})
			for i := range responses {
				wg.Go(func() {
					<-start
					responses[i] = callBuyRequest(h, "POST", "", contractBody(fmt.Sprintf("委托 %d", i), futureWindow()), initial...)
				})
			}
			close(start)
			wg.Wait()
			ids := [2]int64{readBuyRequest(t, responses[0], 201).ID, readBuyRequest(t, responses[1], 201).ID}
			if ids[0] == ids[1] {
				t.Fatal("expected distinct drafts")
			}
			var guests []*http.Cookie
			for _, order := range [][2]int{{0, 1}, {1, 0}} {
				jar, err := cookiejar.New(nil)
				if err != nil {
					t.Fatal(err)
				}
				jar.SetCookies(endpoint, initial)
				for _, i := range order {
					jar.SetCookies(endpoint, responses[i].Result().Cookies())
				}
				guests = jar.Cookies(endpoint)
				items := readBuyRequestList(t, callBuyRequest(h, "GET", "", "", guests...)).Items
				if len(guests) != 2 || len(items) != 2 || items[0].ID == items[1].ID {
					t.Fatalf("response order %v: %d cookies, drafts %v", order, len(guests), items)
				}
				for _, id := range ids {
					if items[0].ID != id && items[1].ID != id {
						t.Fatalf("missing draft %d", id)
					}
					readBuyRequest(t, callBuyRequest(h, "GET", fmt.Sprintf("/%d", id), "", guests...), 200)
				}
			}

			for i, id := range ids {
				path := fmt.Sprintf("/%d", id)
				other := responses[1-i].Result().Cookies()
				expectAuthError(t, callBuyRequest(h, "GET", path, "", other...), 404, "buy_request_not_found")
				readBuyRequest(t, callBuyRequest(h, "PATCH", path, `{"details":"补充材料"}`, guests...), 200)
			}
			more := callBuyRequest(h, "POST", "", "{}", guests...)
			next := readBuyRequest(t, more, 201)
			if len(more.Result().Cookies()) != 0 {
				t.Fatal("existing guest credentials should be reused")
			}
			buyer, buyerID := profileAccount(t, h, "claim@example.com")
			path := fmt.Sprintf("/%d", ids[0])
			published := readBuyRequest(t, callBuyRequest(h, "POST", path+"/publish", "", append(guests, buyer)...), 200)
			if published.ID != ids[0] || published.BuyerID == nil || *published.BuyerID != buyerID {
				t.Fatal(published)
			}
			expectAuthError(t, callBuyRequest(h, "GET", path, "", guests...), 404, "buy_request_not_found")
			if resp := callBuyRequest(h, "DELETE", fmt.Sprintf("/%d", ids[1]), "", guests...); resp.Code != 204 {
				t.Fatal(resp.Body)
			}
			items := readBuyRequestList(t, callBuyRequest(h, "GET", "", "", guests...)).Items
			if len(items) != 1 || items[0].ID != next.ID {
				t.Fatal(items)
			}
		})
	}
}
