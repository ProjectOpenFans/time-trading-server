package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/sqlite"
)

func TestSimulatedPaymentIsConsoleOnlyAndBuyerOnly(t *testing.T) {
	ctx := t.Context()
	err := sqlite.WithMemory(ctx, func(db *sql.DB) error {
		normal, err := newHandler(ctx, db, false, false, nil)
		if err != nil {
			return err
		}
		const action = "/api-console/bookings/%d/simulate-payment"
		r := serverRequest(ctx, normal, http.MethodPost, fmt.Sprintf(action, 1), `{"expected_revision":2}`, nil)
		if r.Code != http.StatusNotFound {
			t.Fatalf("simulation outside console: HTTP %d", r.Code)
		}
		console, err := newHandler(ctx, db, false, true, nil)
		if err != nil {
			return err
		}
		login := func(email string) *http.Cookie {
			t.Helper()
			r := serverRequest(ctx, console, http.MethodPost, "/api/auth/login",
				fmt.Sprintf(`{"email":%q,"password":"time-trading-demo"}`, email), nil)
			if r.Code != http.StatusOK || len(r.Result().Cookies()) != 1 {
				t.Fatalf("login %s: HTTP %d", email, r.Code)
			}
			return r.Result().Cookies()[0]
		}
		buyer := login("buyer@example.test")
		seller := login("design-seller@example.test")
		outsider := login("newcomer@example.test")
		r = serverRequest(ctx, console, http.MethodGet, "/api/bookings?status=awaiting_payment", "", buyer)
		var page struct{ Items []booking.Summary }
		if err := json.Unmarshal(r.Body.Bytes(), &page); err != nil || r.Code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("seeded payment list: HTTP %d %s", r.Code, r.Body)
		}
		hold := page.Items[0]
		if hold.PaymentDueAt == nil {
			t.Fatal("missing payment deadline")
		}
		path := fmt.Sprintf(action, hold.ID)
		body := fmt.Sprintf(`{"expected_revision":%d}`, hold.Version)
		for _, tc := range []struct {
			who    *http.Cookie
			status int
		}{{nil, http.StatusUnauthorized}, {seller, http.StatusForbidden}, {outsider, http.StatusNotFound}} {
			r = serverRequest(ctx, console, http.MethodPost, path, body, tc.who)
			if r.Code != tc.status {
				t.Fatalf("unauthorized payment: HTTP %d, want %d", r.Code, tc.status)
			}
		}
		for range 2 {
			r = serverRequest(ctx, console, http.MethodPost, path, body, buyer)
			var response struct{ Booking booking.Detail }
			if err := json.Unmarshal(r.Body.Bytes(), &response); err != nil || r.Code != http.StatusOK ||
				response.Booking.Status != "scheduled" || response.Booking.Revision != hold.Version+1 || response.Booking.Payment == nil || response.Booking.Payment.PaidAt == nil {
				t.Fatalf("confirm payment: HTTP %d %s", r.Code, r.Body)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestServerExpiresUnpaidBookingWithoutRequests(t *testing.T) {
	err := sqlite.WithMemory(t.Context(), func(db *sql.DB) error {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if _, err := newHandler(ctx, db, false, true, nil); err != nil {
			return err
		}
		var id int64
		due := time.Now().Add(1200 * time.Millisecond)
		if err := db.QueryRowContext(ctx, "UPDATE bookings SET next_deadline_at=? WHERE state='awaiting_payment' RETURNING id", due.UnixMicro()).Scan(&id); err != nil {
			return err
		}
		done := make(chan error, 1)
		go func() { done <- serve(ctx, "127.0.0.1:0", db, false, false) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		}()
		for cutoff := due.Add(5 * time.Second); time.Now().Before(cutoff); {
			var status booking.Status
			var events int
			err := db.QueryRowContext(ctx, `SELECT state, (SELECT count(*) FROM calendar_events WHERE booking_id=b.id)
				FROM bookings b WHERE id=?`, id).Scan(&status, &events)
			if err != nil {
				return err
			}
			if status == booking.Cancelled && events == 0 {
				return nil
			}
			if status != booking.AwaitingPayment || events != 2 {
				return fmt.Errorf("partially expired booking: %s, %d events", status, events)
			}
			time.Sleep(25 * time.Millisecond)
		}
		return fmt.Errorf("idle server did not release booking %d", id)
	})
	if err != nil {
		t.Fatal(err)
	}
}
