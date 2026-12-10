package a2a

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/tradeprice"
)

type proposal struct {
	Details         string `json:"details"`
	DurationMinutes int64  `json:"duration_minutes"`
	HourlyRateCents *int64 `json:"hourly_rate_cents,omitempty"`
	LocationAddress string `json:"location_address,omitempty"`
	LocationMode    string `json:"location_mode"`
	StartAt         string `json:"start_at"`
	Title           string `json:"title"`
	TotalPriceCents *int64 `json:"total_price_cents,omitempty"`
}

type turnOutput struct {
	Assessment   string    `json:"assessment"`
	Choice       string    `json:"choice"`
	Contract     *proposal `json:"contract,omitempty"`
	Message      string    `json:"message,omitempty"`
	NoDealReason string    `json:"no_deal_reason,omitempty"`
}

type decision struct {
	choice   Action
	message  string
	contract *Contract
}

func joinActions(actions []Action) string {
	names := make([]string, len(actions))
	for i, action := range actions {
		names[i] = string(action)
	}
	return strings.Join(names, "、")
}

func decide(raw json.RawMessage, side Side, allowed []Action, table *Contract, slots []calendar.Slot) (decision, string, error) {
	var out turnOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return decision{}, "", err
	}
	choice := Action(strings.ToLower(strings.TrimSpace(out.Choice)))
	if !slices.Contains(allowed, choice) {
		return decision{}, fmt.Sprintf("choice是%q，这一轮可用的是%s。", out.Choice, joinActions(allowed)), nil
	}
	d := decision{
		choice:  choice,
		message: strings.TrimSpace(out.Message),
	}
	if strings.TrimSpace(out.Assessment) == "" {
		return decision{}, "assessment不能为空。", nil
	}
	if choice != NoDeal && (d.message == "" || out.NoDealReason != "") {
		return decision{}, "请给出公开message，省略no_deal_reason。", nil
	}
	switch choice {
	case Propose:
		if out.Contract == nil {
			return decision{}, "choice是propose时必须给出contract。", nil
		}
		contract, rejection := out.Contract.contract(side, slots)
		if rejection != "" {
			return decision{}, rejection, nil
		}
		if table != nil && contract.sameTerms(*table) {
			return decision{}, "这份contract和桌上的合同完全相同。要接受请用accept，只回话请用reply，要改请改动至少一项。", nil
		}
		d.contract = &contract
	case Accept:
		if out.Contract != nil {
			return decision{}, "choice是accept时不要带contract。accept接受的是桌上的合同原样；要改请用propose。", nil
		}
	case Reply:
		if out.Contract != nil {
			return decision{}, "choice是reply时不要带contract。要提合同请用propose。", nil
		}
	case NoDeal:
		if strings.TrimSpace(out.NoDealReason) == "" || out.Contract != nil || out.Message != "" {
			return decision{}, "choice是no_deal时必须给出no_deal_reason。", nil
		}
		d.message = ""
	}
	return d, "", nil
}

func (p proposal) contract(side Side, slots []calendar.Slot) (Contract, string) {
	title := strings.TrimSpace(p.Title)
	details := strings.TrimSpace(p.Details)
	if title == "" || details == "" {
		return Contract{}, "contract的title和details都不能为空。"
	}
	rate, total, rejection := price(p.DurationMinutes, p.HourlyRateCents, p.TotalPriceCents)
	if rejection != "" {
		return Contract{}, rejection
	}
	start, ok := parseStart(p.StartAt)
	if !ok {
		return Contract{}, fmt.Sprintf("start_at是%q，无法解析。请用RFC3339格式的北京时间，例如2026-12-05T14:00:00+08:00。", p.StartAt)
	}
	slot := calendar.Slot{StartAt: start, EndAt: start.Add(time.Duration(p.DurationMinutes) * time.Minute)}
	if !within(slots, slot) || !sameDay(slot) {
		return Contract{}, fmt.Sprintf("start_at是%s，加上时长%d分钟到%s，没有完整落在任何一个可落时段里。可落时段：%s。",
			start.In(beijing).Format("2006-01-02 15:04"), p.DurationMinutes, slot.EndAt.In(beijing).Format("2006-01-02 15:04"), describeSlots(slots))
	}
	mode := strings.ToLower(strings.TrimSpace(p.LocationMode))
	address := strings.TrimSpace(p.LocationAddress)
	switch mode {
	case "online":
		if address != "" {
			return Contract{}, "线上合同请省略地址。"
		}
	case "offline":
		if address == "" {
			return Contract{}, "location_mode是offline时必须给出location_address。"
		}
	default:
		return Contract{}, fmt.Sprintf("location_mode是%q，只能是online或offline。", p.LocationMode)
	}
	c := Contract{
		ProposedBy:      side,
		Title:           title,
		Details:         details,
		DurationMinutes: p.DurationMinutes,
		HourlyRateCents: rate,
		TotalPriceCents: total,
		Slot:            slot,
		LocationMode:    mode,
		LocationAddress: address,
	}
	if _, err := c.versionInput().ContractTerms(); err != nil {
		return Contract{}, "合同条款超出平台允许范围。"
	}
	return c, ""
}

func (c Contract) versionInput() booking.VersionInput {
	in := booking.VersionInput{Slot: c.Slot, Title: c.Title, Details: c.Details, HourlyRateCents: c.HourlyRateCents, MeetingMode: c.LocationMode, AttachmentFileIDs: []string{}}
	if c.LocationMode == "offline" {
		in.Location = &c.LocationAddress
	}
	return in
}

func sameDay(slot calendar.Slot) bool {
	return slot.StartAt.In(beijing).Format(time.DateOnly) == slot.EndAt.Add(-time.Nanosecond).In(beijing).Format(time.DateOnly)
}

func price(duration int64, rate, total *int64) (int64, int64, string) {
	if duration < tradeprice.MinMinutes || duration > 1440 {
		return 0, 0, "时长必须在5至1440整分钟之间。"
	}
	if (rate == nil) == (total == nil) {
		return 0, 0, "时价与总价恰好给一个。"
	}
	var hourly int64
	if rate != nil {
		hourly = *rate
	} else {
		if *total < 1 || *total > tradeprice.MaxContractTotalCents {
			return 0, 0, "总价超出范围。"
		}
		hourly = tradeprice.Rate(duration, *total)
	}
	amount := tradeprice.Total(duration, hourly)
	if amount < 1 || amount > tradeprice.MaxContractTotalCents {
		return 0, 0, "时价必须为正整数元，合同总价须在1到100000000分之间。"
	}
	return hourly, amount, ""
}

func parseStart(value string) (time.Time, bool) {
	t, ok := calendar.ParseTime(strings.TrimSpace(value))
	return t, ok && t.Equal(t.Truncate(time.Minute))
}

func within(slots []calendar.Slot, wanted calendar.Slot) bool {
	for _, slot := range slots {
		if !wanted.StartAt.Before(slot.StartAt) && !wanted.EndAt.After(slot.EndAt) {
			return true
		}
	}
	return false
}
