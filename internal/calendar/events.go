package calendar

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type Executor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type Event struct {
	ID            int64  `json:"id"`
	BookingID     int64  `json:"booking_id"`
	BookingStatus string `json:"booking_status"`
	Title         string `json:"title"`
	Slot
	CreatedAt time.Time `json:"created_at"`
}

type Schedule struct {
	Window
	Rules
	AvailableSlots   []Slot  `json:"available_slots"`
	AvailableMinutes int64   `json:"available_minutes"`
	Events           []Event `json:"events"`
}

const bookingEventsFrom = ` FROM calendar_events e JOIN bookings b ON b.id = e.booking_id`
const occupiedInWindow = `e.start_at < ? AND e.end_at > ?
	AND (b.state != 'awaiting_payment' OR b.next_deadline_at > ?)`
const occupiedEvents = bookingEventsFrom + ` WHERE e.user_id = ? AND ` + occupiedInWindow
const eventWindowFilter = occupiedEvents + ` ORDER BY e.start_at, e.id`

func (s *Service) OwnerCalendar(ctx context.Context, userID int64, window Window) (Schedule, error) {
	if !window.valid() {
		return Schedule{}, ErrInvalidRequest
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Schedule{}, err
	}
	defer tx.Rollback()
	rules, err := ReadRules(ctx, tx, userID, &window)
	if err != nil {
		return Schedule{}, err
	}
	now := s.now()
	events, err := listEvents(ctx, tx, userID, window, now)
	if err != nil {
		return Schedule{}, err
	}
	if err := tx.Commit(); err != nil {
		return Schedule{}, err
	}
	occupied := make([]Slot, len(events))
	for i, event := range events {
		occupied[i] = event.Slot
	}
	future := window
	if future.From.Before(now) {
		future.From = now
	}
	free := future.availableSlots(rules.openSlots(), occupied...)
	return Schedule{Window: window, Rules: rules, AvailableSlots: free, AvailableMinutes: TotalMinutes(free), Events: events}, nil
}

func listEvents(ctx context.Context, exec Executor, userID int64, window Window, now time.Time) ([]Event, error) {
	rows, err := exec.QueryContext(ctx, "SELECT e.id, e.booking_id, b.state, e.title, e.start_at, e.end_at, e.created_at"+eventWindowFilter,
		userID, ceilUnix(window.To), window.From.Unix(), now.UnixMicro())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		var event Event
		var start, end, created int64
		if err := rows.Scan(&event.ID, &event.BookingID, &event.BookingStatus, &event.Title, &start, &end, &created); err != nil {
			return nil, err
		}
		event.Slot = slotFromUnix(start, end)
		event.CreatedAt = time.Unix(created, 0).UTC()
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Service) CoversAvailability(ctx context.Context, exec Executor, sellerID int64, slot Slot) (bool, error) {
	rules, err := ReadRules(ctx, exec, sellerID, &Window{slot.StartAt, slot.EndAt})
	if err != nil {
		return false, err
	}
	return coversSlot(rules.openSlots(), slot), nil
}

func (s *Service) HasEventConflict(ctx context.Context, exec Executor, userID int64, slot Slot, now time.Time) (bool, error) {
	var conflict bool
	err := exec.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1"+occupiedEvents+")",
		userID, slot.EndAt.Unix(), slot.StartAt.Unix(), now.UnixMicro()).Scan(&conflict)
	return conflict, err
}

func (s *Service) CreateBookingEvents(ctx context.Context, exec Executor, bookingID, buyerID, sellerID int64, title string, slot Slot, now time.Time) error {
	result, err := exec.ExecContext(ctx, `
		INSERT INTO calendar_events (user_id, booking_id, title, start_at, end_at, created_at)
		VALUES (?1, ?3, ?4, ?5, ?6, ?7), (?2, ?3, ?4, ?5, ?6, ?7)`,
		buyerID, sellerID, bookingID, title, slot.StartAt.Unix(), slot.EndAt.Unix(), now.Unix())
	return checkEventPair(result, err)
}

func DeleteBookingEvents(ctx context.Context, exec Executor, bookingID int64) error {
	result, err := exec.ExecContext(ctx, "DELETE FROM calendar_events WHERE booking_id = ?", bookingID)
	return checkEventPair(result, err)
}

func checkEventPair(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 2 {
		return fmt.Errorf("expected two booking events, affected %d", n)
	}
	return nil
}
