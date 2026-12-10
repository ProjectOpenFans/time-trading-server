package a2a

import (
	"fmt"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
)

var beijing = time.FixedZone("北京时间", 8*60*60)

var weekdays = [...]string{"周日", "周一", "周二", "周三", "周四", "周五", "周六"}

func allowedActions(table *Contract, side Side, ownLeft, theirLeft int) []Action {
	theirs := table != nil && table.ProposedBy != side
	switch {
	case theirLeft == 0 && theirs:
		return []Action{Accept, NoDeal}
	case theirLeft == 0:
		return []Action{NoDeal}
	case ownLeft == 0 && theirs:
		return []Action{Propose, Accept, NoDeal}
	case ownLeft == 0 && table == nil:
		return []Action{Propose, NoDeal}
	case table == nil:
		return []Action{Propose, Reply, NoDeal}
	case theirs:
		return []Action{Propose, Accept, Reply, NoDeal}
	default:
		return []Action{Propose, Reply, NoDeal}
	}
}

type turnFacts struct {
	Number                int      `json:"number"`
	OwnTurnsLeft          int      `json:"own_turns_left"`
	CounterpartyTurnsLeft int      `json:"counterparty_turns_left"`
	AllowedActions        []Action `json:"allowed_actions"`
}

type slotView struct {
	EndAt   string `json:"end_at"`
	Minutes int64  `json:"minutes"`
	StartAt string `json:"start_at"`
	Weekday string `json:"weekday"`
}

type brief struct {
	PublicExcerpts []string      `json:"public_excerpts,omitempty"`
	Now            string        `json:"now"`
	Request        publicRequest `json:"request"`
	Buyer          publicPerson  `json:"buyer"`
	Seller         publicPerson  `json:"seller"`
	Slots          []slotView    `json:"slots"`
	ClientPrivate  any           `json:"client_private"`
}

type tableView struct {
	ProposedBy      string `json:"proposed_by"`
	Title           string `json:"title"`
	Details         string `json:"details"`
	DurationMinutes int64  `json:"duration_minutes"`
	HourlyRateCents int64  `json:"hourly_rate_cents"`
	TotalPriceCents int64  `json:"total_price_cents"`
	StartAt         string `json:"start_at"`
	EndAt           string `json:"end_at"`
	LocationMode    string `json:"location_mode"`
	LocationAddress string `json:"location_address,omitempty"`
}

type turnInput struct {
	Side                Side       `json:"side"`
	Turn                turnFacts  `json:"turn"`
	Brief               *brief     `json:"brief,omitempty"`
	CounterpartyMessage string     `json:"counterparty_message,omitempty"`
	CurrentContract     *tableView `json:"current_contract,omitempty"`
	Changes             *[]string  `json:"changes,omitempty"`
	Rejection           string     `json:"rejection,omitempty"`
}

func formatTime(t time.Time) string {
	return t.In(beijing).Format(time.RFC3339)
}

func describeSlot(slot calendar.Slot) string {
	start := slot.StartAt.In(beijing)
	end := slot.EndAt.In(beijing)
	if start.Format(time.DateOnly) == end.Format(time.DateOnly) {
		return fmt.Sprintf("%s %s %s到%s", start.Format(time.DateOnly), weekdays[start.Weekday()], start.Format("15:04"), end.Format("15:04"))
	}
	return fmt.Sprintf("%s %s到%s %s", start.Format("2006-01-02 15:04"), weekdays[start.Weekday()], end.Format("2006-01-02 15:04"), weekdays[end.Weekday()])
}

func describeSlots(slots []calendar.Slot) string {
	if len(slots) == 0 {
		return "现在没有可落的时间段"
	}
	parts := make([]string, len(slots))
	for i, slot := range slots {
		parts[i] = describeSlot(slot)
	}
	return strings.Join(parts, "；")
}

func viewSlots(slots []calendar.Slot) []slotView {
	views := make([]slotView, len(slots))
	for i, slot := range slots {
		views[i] = slotView{
			StartAt: formatTime(slot.StartAt),
			EndAt:   formatTime(slot.EndAt),
			Weekday: weekdays[slot.StartAt.In(beijing).Weekday()],
			Minutes: int64(slot.EndAt.Sub(slot.StartAt) / time.Minute),
		}
	}
	return views
}

func (c Case) brief(side Side, slots []calendar.Slot) *brief {
	now := c.Now.In(beijing)
	return &brief{
		PublicExcerpts: c.PublicExcerpts,
		Now:            now.Format("2006-01-02 15:04 ") + weekdays[now.Weekday()],
		Request:        c.Request.inBeijing(),
		Buyer:          c.Buyer,
		Seller:         c.Seller,
		Slots:          viewSlots(slots),
		ClientPrivate:  c.private(side),
	}
}

func viewTable(table *Contract, side Side) *tableView {
	if table == nil {
		return nil
	}
	proposedBy := "counterparty"
	if table.ProposedBy == side {
		proposedBy = "you"
	}
	return &tableView{
		ProposedBy:      proposedBy,
		Title:           table.Title,
		Details:         table.Details,
		DurationMinutes: table.DurationMinutes,
		HourlyRateCents: table.HourlyRateCents,
		TotalPriceCents: table.TotalPriceCents,
		StartAt:         formatTime(table.StartAt),
		EndAt:           formatTime(table.EndAt),
		LocationMode:    table.LocationMode,
		LocationAddress: table.LocationAddress,
	}
}

func describeChanges(previous *Contract, current Contract) []string {
	changes := []string{}
	if previous == nil {
		return changes
	}
	for _, field := range []struct {
		name     string
		old, new int64
	}{
		{"duration_minutes", previous.DurationMinutes, current.DurationMinutes},
		{"hourly_rate_cents", previous.HourlyRateCents, current.HourlyRateCents},
		{"total_price_cents", previous.TotalPriceCents, current.TotalPriceCents},
	} {
		if field.old != field.new {
			changes = append(changes, fmt.Sprintf("%s: %d → %d", field.name, field.old, field.new))
		}
	}
	for _, field := range []struct {
		name     string
		old, new string
	}{
		{"start_at", formatTime(previous.StartAt), formatTime(current.StartAt)},
		{"end_at", formatTime(previous.EndAt), formatTime(current.EndAt)},
		{"location_mode", previous.LocationMode, current.LocationMode},
		{"location_address", previous.LocationAddress, current.LocationAddress},
	} {
		if field.old != field.new {
			changes = append(changes, fmt.Sprintf("%s: %s → %s", field.name, orNone(field.old), orNone(field.new)))
		}
	}
	for _, field := range []struct {
		name    string
		changed bool
	}{
		{"details", previous.Details != current.Details},
		{"title", previous.Title != current.Title},
	} {
		if field.changed {
			changes = append(changes, field.name+": 变了")
		} else {
			changes = append(changes, field.name+": 没变")
		}
	}
	return changes
}

func orNone(value string) string {
	if value == "" {
		return "无"
	}
	return value
}
