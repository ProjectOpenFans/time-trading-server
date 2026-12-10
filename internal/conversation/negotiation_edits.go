package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/tradeprice"
)

func roomAmount(cents int64) string { return fmt.Sprintf("¥%d.%02d", cents/100, cents%100) }

func rateForTotal(minutes, total int64, rule string) (int64, string, error) {
	if minutes < tradeprice.MinMinutes || minutes > 1440 || total < 1 || total > tradeprice.MaxContractTotalCents {
		return 0, "", agent.ErrInvalidOutput
	}
	lower := tradeprice.Rate(minutes, total)
	if lower > 0 && tradeprice.Total(minutes, lower) == total {
		return lower, "", nil
	}
	upper := lower + 100
	if tradeprice.Total(minutes, upper) == total {
		return upper, "", nil
	}
	switch rule {
	case "at_most":
		if lower > 0 {
			return lower, "", nil
		}
		return 0, "这个时长按最低整元时价也会超过预算，可以缩短时长。", nil
	case "at_least":
		if tradeprice.Total(minutes, upper) > tradeprice.MaxContractTotalCents {
			return 0, "按这个时长和整元时价会超过平台总价上限，请调整时长或最低总价。", nil
		}
		return upper, "", nil
	case "", "exact":
		if lower == 0 {
			return 0, "最低可约总价是" + roomAmount(tradeprice.Total(minutes, upper)) + "，要按这个金额改吗？", nil
		}
		if tradeprice.Total(minutes, upper) > tradeprice.MaxContractTotalCents {
			return 0, "这个时长在平台范围内最接近的总价是" + roomAmount(tradeprice.Total(minutes, lower)) + "，要按这个金额改吗？", nil
		}
		return 0, fmt.Sprintf("这个时长按整元时价，可选总价 %s 或 %s。你要哪一个？", roomAmount(tradeprice.Total(minutes, lower)), roomAmount(tradeprice.Total(minutes, upper))), nil
	default:
		return 0, "", agent.ErrInvalidOutput
	}
}

func extractValue[T any](patch booking.DraftChanges, key string, target *T) error {
	raw, ok := patch[key]
	if !ok {
		return nil
	}
	delete(patch, key)
	if string(raw) == "null" || json.Unmarshal(raw, target) != nil {
		return agent.ErrInvalidOutput
	}
	return nil
}

func (s *Service) editedRoomTerms(ctx context.Context, tx *sql.Tx, b booking.Detail, terms booking.ContractTerms, out roomOutput, now time.Time) (booking.ContractTerms, string, bool, error) {
	patch := maps.Clone(out.Changes)
	start, end := terms.StartAt, terms.EndAt
	minutes := terms.DurationMinutes
	if err := extractValue(patch, "duration_minutes", &minutes); err != nil {
		return terms, "", false, err
	}
	if err := extractValue(patch, "start_at", &start); err != nil {
		return terms, "", false, err
	}
	if err := extractValue(patch, "end_at", &end); err != nil {
		return terms, "", false, err
	}
	validDuration := minutes >= tradeprice.MinMinutes && minutes <= 1440
	if validDuration && (out.Changes["duration_minutes"] != nil || (out.Changes["start_at"] != nil && out.Changes["end_at"] == nil)) {
		end = start.Add(time.Duration(minutes) * time.Minute)
	}
	var feedback string
	picker := out.OpenTimePicker
	slot := terms.Slot
	slot.StartAt, slot.EndAt = start.UTC(), end.UTC()
	if !validDuration || !slot.Valid(24*time.Hour) {
		picker = true
		feedback = "请选择连续 5 分钟到 24 小时的整分钟时段。"
	} else if slot != terms.Slot {
		err := s.bookings.CheckDraftSlot(ctx, tx, b, slot, now)
		if err != nil && roomDecisionFeedback(err) == "" {
			return terms, "", false, err
		}
		if picker || err != nil {
			picker = true
			feedback = "这段时间无法完整安排，请从时间轴重新选。"
		} else {
			patch["start_at"], _ = json.Marshal(slot.StartAt)
			patch["end_at"], _ = json.Marshal(slot.EndAt)
		}
	}
	if picker && patch["total_price_cents"] != nil && (minutes != terms.DurationMinutes || end.Sub(start) != terms.EndAt.Sub(terms.StartAt)) {
		delete(patch, "total_price_cents")
		feedback += "先确定时长，再按总价换算时价。"
	}
	if totalRaw := patch["total_price_cents"]; totalRaw != nil {
		var total int64
		if err := extractValue(patch, "total_price_cents", &total); err != nil {
			return terms, "", false, err
		}
		if patch["hourly_rate_cents"] != nil {
			return terms, "", false, agent.ErrInvalidOutput
		}
		minutes = terms.DurationMinutes
		if patch["end_at"] != nil {
			minutes = int64(end.Sub(start) / time.Minute)
		}
		rate, note, err := rateForTotal(minutes, total, out.TotalPriceRule)
		if err != nil {
			return terms, "", false, err
		}
		if note != "" {
			feedback += note
		} else {
			patch["hourly_rate_cents"], _ = json.Marshal(rate)
		}
	}
	if string(patch["location"]) == `""` || string(patch["meeting_mode"]) == `"online"` {
		patch["location"] = json.RawMessage("null")
	}
	proposed, err := terms.WithChanges(patch)
	if err != nil {
		return terms, "", false, agent.ErrInvalidOutput
	}
	return proposed, feedback, picker, nil
}

func roomActionAuthorized(text, action string) bool {
	text = roomQuotation.ReplaceAllString(text, "")
	if text == "" || containsPhrase(text, "？", "?", "吗", "能不能", "行不行", "可不可以", "是否", "如果", "假如", "等我", "对方说", "她说", "他说", "“", "「", "别发", "不要发", "不发", "别接受", "不接受", "不要接受", "不想接受", "不想发", "暂不", "不同意", "不签", "不打算", "先别", "还没决定") {
		return false
	}
	switch action {
	case "send":
		return confirmationFor(text, agent.PublishBuyRequest, "") == requestedConfirmation || strings.HasSuffix(strings.TrimSpace(text), "发送")
	case "accept":
		return containsPhrase(text, "接受", "我签", "签下", "确认签", "签了吧", "同意这", "同意合同", "同意原版")
	case "discard":
		return containsPhrase(text, "不改了", "放弃", "丢弃", "撤销改动", "撤回修改", "不要改动", "恢复原版")
	}
	return false
}

var roomQuotation = regexp.MustCompile(`“[^”]*”|「[^」]*」|‘[^’]*’|"[^"]*"|'[^']*'`)
var namedRoomVersion = regexp.MustCompile(`第\s*([1-9][0-9]*|[一二三四五六七])\s*版`)
var chineseRoomVersions = map[string]int{"一": 1, "二": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7}
var roomDay = regexp.MustCompile(`今天|明天|后天|(?:周|星期|礼拜)[一二三四五六日天]|[0-9]{1,2}[月/-][0-9]{1,2}|[0-9]{1,2}[日号]`)
var roomClock = regexp.MustCompile(`[0-9]{1,2}[:：][0-9]{2}|[0-9零〇一二两三四五六七八九十]{1,3}\s*[点时]`)

func namesSellerStart(message string) bool {
	return roomDay.MatchString(message) && roomClock.MatchString(message) &&
		containsPhrase(message, "改到", "改成", "换到", "换成", "安排在", "定在", "挪到", "我可以", "我能接") &&
		!containsPhrase(message, "没空", "没法", "不行", "去不了", "不确定", "能不能", "吗", "？", "?")
}

func roomIsDiscussion(message string) bool {
	text := strings.TrimSpace(roomQuotation.ReplaceAllString(message, ""))
	return strings.HasPrefix(text, "如果") || strings.HasPrefix(text, "假如") ||
		containsPhrase(text, "行不行", "会接吗", "觉得呢", "能不能", "能否", "可以吗", "靠谱吗", "会同意吗", "会不会")
}

func refersToOlderVersion(text string, current int) bool {
	if containsPhrase(text, "上一版", "上一个版本", "旧版") {
		return true
	}
	for _, named := range namedRoomVersion.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(named[1])
		if err != nil {
			n = chineseRoomVersions[named[1]]
		}
		if n != current {
			return true
		}
	}
	return false
}
