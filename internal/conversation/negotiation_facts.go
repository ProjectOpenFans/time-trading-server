package conversation

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

type roomBackground struct {
	Rate     *int64                    `json:"initial_hourly_rate_cents,omitempty"`
	Request  any                       `json:"request,omitempty"`
	Notes    []string                  `json:"notes,omitempty"`
	Dialogue []buyrequest.OrderMessage `json:"order_dialogue,omitempty"`
}

func roomBackgroundFor(ctx context.Context, tx *sql.Tx, b booking.Detail) (roomBackground, map[string]any, error) {
	var mine roomBackground
	seller, err := booking.ReadNegotiatedSeller(ctx, tx, b)
	if err != nil {
		return mine, nil, err
	}
	if b.Role == booking.Seller {
		mine.Rate, mine.Notes = seller.Rate, seller.Preferences
		price, err := buyrequest.PublishedPrice(ctx, tx, b.BuyRequestID)
		return mine, map[string]any{"nickname": b.Buyer.Nickname, "initial_hourly_rate_cents": price.HourlyRateCents, "initial_total_price_cents": price.ExpectedTotalPriceCents, "initial_duration_minutes": price.DurationMinutes}, err
	}
	request, err := buyrequest.PublishedInTx(ctx, tx, b.Buyer.ID, b.BuyRequestID)
	if err != nil {
		return mine, nil, err
	}
	mine.Rate = request.HourlyRateCents
	mine.Request = map[string]any{"title": request.Title, "details": request.Details, "meeting_mode": request.MeetingMode, "location": request.Location, "time_windows": request.TimeWindows, "duration_minutes": request.DurationMinutes, "expected_total_price_cents": request.ExpectedTotalPriceCents}
	for _, note := range []string{request.CounterpartyRequirements, request.PrivateNotes} {
		if note != "" {
			mine.Notes = append(mine.Notes, note)
		}
	}
	mine.Dialogue, err = buyrequest.PublishedDialogue(ctx, tx, b.Buyer.ID, b.BuyRequestID)
	return mine, map[string]any{"nickname": b.Seller.Nickname, "initial_hourly_rate_cents": seller.Rate}, err
}

func roomSlots(ctx context.Context, tx *sql.Tx, b booking.Detail, window calendar.Window, now time.Time) ([]calendar.Slot, error) {
	if window.From.Before(now) {
		window.From = calendar.CeilToMinute(now)
	}
	if !window.To.After(window.From) {
		return []calendar.Slot{}, nil
	}
	slots, err := calendar.PublicSlots(ctx, tx, b.Seller.ID, window, now)
	for i := range slots {
		slots[i].StartAt = slots[i].StartAt.In(roomZone)
		slots[i].EndAt = slots[i].EndAt.In(roomZone)
	}
	return slots, err
}

var roomZone = time.FixedZone("北京时间", 8*60*60)

func roomTerms(t booking.ContractTerms) map[string]any {
	names := []map[string]string{}
	for _, f := range t.Attachments {
		names = append(names, map[string]string{"name": f.Name})
	}
	return map[string]any{"title": t.Title, "details": t.Details, "duration_minutes": t.DurationMinutes, "hourly_rate_cents": t.HourlyRateCents,
		"total_price_cents": t.TotalPriceCents, "start_at": t.StartAt.In(roomZone), "end_at": t.EndAt.In(roomZone), "meeting_mode": t.MeetingMode, "location": t.Location, "attachments": names}
}

func roomStatus(b booking.Detail, d booking.RoomDraft) string {
	if b.Status == booking.AwaitingPayment {
		return "final"
	}
	if b.Status != booking.Negotiating {
		return "cancelled"
	}
	if len(d.Changes) > 0 && !d.Stale {
		return "draft"
	}
	for _, role := range b.WaitingFor {
		if b.Role == role {
			return "pending_me"
		}
	}
	return "waiting"
}

func roomFacts(ctx context.Context, tx *sql.Tx, b booking.Detail, d booking.RoomDraft, event string, version int, now time.Time) (map[string]any, error) {
	mine, counterparty, err := roomBackgroundFor(ctx, tx, b)
	if err != nil {
		return nil, err
	}
	transcript, err := booking.ReadBrokerMessages(ctx, tx, b.ID)
	if err != nil {
		return nil, err
	}
	talks := []map[string]any{}
	for _, turn := range transcript {
		by := "theirs"
		if turn.Side == b.Role {
			by = "mine"
		}
		talks = append(talks, map[string]any{"round": turn.RoundNo, "by": by, "summary": turn.Summary, "text": turn.Message})
	}
	slots, err := roomSlots(ctx, tx, b, calendar.NextSevenDays(now), now)
	if err != nil {
		return nil, err
	}
	published := b.Contract.Versions[:version]
	v := published[len(published)-1]
	terms := v.Terms
	status := roomStatus(b, d)
	if event == "message" && len(d.Changes) > 0 {
		base := published[d.BaseVersionNo-1]
		terms, err = base.Terms.WithChanges(d.Changes)
		if err != nil {
			return nil, err
		}
		if err = terms.ResolveFiles(ctx, tx, b.RoleUserID(), b.ID); err != nil {
			return nil, err
		}
	}
	accepted := v.AcceptedAt.Seller != nil
	if b.Role == booking.Seller {
		accepted = v.AcceptedAt.Buyer != nil
	}
	if event != "message" {
		status = "pending_me"
		accepted = v.ProposedBy != booking.Broker && v.ProposedBy != b.Role
	}
	local := now.In(roomZone)
	f := map[string]any{"booking_id": b.ID, "role": b.Role, "event": event, "status": status, "server_time": now, "today": fmt.Sprintf("%s 周%c", local.Format(time.DateOnly), []rune("日一二三四五六")[local.Weekday()]),
		"counterparty_accepted": accepted, "counterparty": counterparty,
		"mine": mine, "negotiation": talks, "available_slots": slots}
	addRoomVersions(f, published, terms, event)
	if event == "message" {
		f["waiting_for"] = b.WaitingFor
		f["actions"] = b.Actions
		f["payment"] = b.Payment
		f["next_deadline"] = b.NextDeadline
		f["stale_draft"] = d.Stale
		if d.Stale {
			f["draft_base_version_no"] = d.BaseVersionNo
		}
		f["remaining_proposals"] = b.Contract.RemainingProposals
	}
	return f, nil
}

func addRoomVersions(f map[string]any, published []booking.ContractVersion, terms booking.ContractTerms, event string) {
	v := published[len(published)-1]
	version := v.VersionNo
	versions := make([]map[string]any, 0, len(published))
	for _, item := range published {
		signatures := item.AcceptedAt
		if event != "message" && item.VersionNo == version {
			signatures = booking.Signatures{}
			if item.ProposedBy == booking.Buyer {
				signatures.Buyer = &item.CreatedAt
			}
			if item.ProposedBy == booking.Seller {
				signatures.Seller = &item.CreatedAt
			}
		}
		versions = append(versions, map[string]any{"version_no": item.VersionNo, "proposed_by": item.ProposedBy, "terms": roomTerms(item.Terms), "accepted_at": signatures})
	}
	contract := map[string]any{"current_version_no": version, "versions": versions}
	var previous map[string]any
	changes := map[string]any{}
	if len(published) > 1 {
		previous = roomTerms(published[len(published)-2].Terms)
		for k, to := range roomTerms(v.Terms) {
			if !reflect.DeepEqual(previous[k], to) {
				changes[k] = map[string]any{"from": previous[k], "to": to}
			}
		}
	}
	f["contract"] = contract
	f["private_draft"] = roomTerms(terms)
	if previous != nil {
		f["previous"] = previous
		f["compare_changes"] = changes
	}
}
