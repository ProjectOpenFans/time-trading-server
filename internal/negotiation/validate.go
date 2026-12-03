package negotiation

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/calendar"
)

type proposal struct {
	Details         string `json:"details"`
	DurationMinutes int64  `json:"duration_minutes"`
	HourlyRateCents *int64 `json:"hourly_rate_cents"`
	LocationAddress string `json:"location_address"`
	LocationMode    string `json:"location_mode"`
	StartAt         string `json:"start_at"`
	Title           string `json:"title"`
	TotalPriceCents *int64 `json:"total_price_cents"`
}

type turnOutput struct {
	Assessment   string    `json:"assessment"`
	Choice       string    `json:"choice"`
	Contract     *proposal `json:"contract"`
	Message      string    `json:"message"`
	NoDealReason string    `json:"no_deal_reason"`
}

type decision struct {
	choice       Action
	message      string
	contract     *Contract
	assessment   string
	noDealReason string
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
		choice:       choice,
		message:      strings.TrimSpace(out.Message),
		assessment:   strings.TrimSpace(out.Assessment),
		noDealReason: strings.TrimSpace(out.NoDealReason),
	}
	switch choice {
	case Propose:
		if out.Contract == nil {
			return decision{}, "choice是propose时必须给出contract。", nil
		}
		if d.message == "" {
			return decision{}, "choice是propose时必须给出message。", nil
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
		if d.message == "" {
			return decision{}, "choice是reply时必须给出message。", nil
		}
	case NoDeal:
		if d.noDealReason == "" {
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
	if !within(slots, slot) {
		return Contract{}, fmt.Sprintf("start_at是%s，加上时长%d分钟到%s，没有完整落在任何一个可落时段里。可落时段：%s。",
			start.In(beijing).Format("2006-01-02 15:04"), p.DurationMinutes, slot.EndAt.In(beijing).Format("2006-01-02 15:04"), describeSlots(slots))
	}
	mode := strings.ToLower(strings.TrimSpace(p.LocationMode))
	address := strings.TrimSpace(p.LocationAddress)
	switch mode {
	case "online":
		address = ""
	case "offline":
		if address == "" {
			return Contract{}, "location_mode是offline时必须给出location_address。"
		}
	default:
		return Contract{}, fmt.Sprintf("location_mode是%q，只能是online或offline。", p.LocationMode)
	}
	return Contract{
		ProposedBy:      side,
		Title:           title,
		Details:         details,
		DurationMinutes: p.DurationMinutes,
		HourlyRateCents: rate,
		TotalPriceCents: total,
		Slot:            slot,
		LocationMode:    mode,
		LocationAddress: address,
	}, ""
}

func totalFor(rate, duration int64) int64 {
	return (rate*duration + 30) / 60
}

func price(duration int64, rate, total *int64) (int64, int64, string) {
	if duration < 1 || duration > 24*60 {
		return 0, 0, fmt.Sprintf("duration_minutes是%d，必须在1到1440之间。", duration)
	}
	for _, field := range []struct {
		name  string
		value *int64
	}{{"hourly_rate_cents", rate}, {"total_price_cents", total}} {
		if field.value != nil && (*field.value < 1 || *field.value > maxCents) {
			return 0, 0, fmt.Sprintf("%s是%d，必须在1到%d之间（单位是分）。", field.name, *field.value, maxCents)
		}
	}
	if rate == nil && total == nil {
		return 0, 0, "hourly_rate_cents和total_price_cents至少给一个。"
	}
	if rate != nil && *rate%100 != 0 {
		return 0, 0, fmt.Sprintf("hourly_rate_cents是%d，时价必须是整数元，也就是100的整数倍。", *rate)
	}
	if rate != nil {
		computed := totalFor(*rate, duration)
		if total != nil && (*total-computed > 1 || computed-*total > 1) {
			return 0, 0, fmt.Sprintf("时价%d分、时长%d分钟算出的总价是%d分，和给的total_price_cents %d对不上。时价和总价只给一个，另一个由系统计算。", *rate, duration, computed, *total)
		}
		return *rate, computed, ""
	}
	derived := *total * 60 / duration / 100 * 100
	if derived < 100 {
		return 0, 0, fmt.Sprintf("total_price_cents是%d、时长%d分钟，折不出每小时1元以上的整数元时价。", *total, duration)
	}
	return derived, totalFor(derived, duration), ""
}

var startLayouts = []string{time.RFC3339, "2006-01-02T15:04Z07:00", "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02 15:04"}

func parseStart(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	for _, layout := range startLayouts {
		if t, err := time.ParseInLocation(layout, value, beijing); err == nil {
			return t.Truncate(time.Minute), true
		}
	}
	return time.Time{}, false
}

func within(slots []calendar.Slot, wanted calendar.Slot) bool {
	for _, slot := range slots {
		if !wanted.StartAt.Before(slot.StartAt) && !wanted.EndAt.After(slot.EndAt) {
			return true
		}
	}
	return false
}
