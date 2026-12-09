package conversation

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
)

func buyerGuidance(ctx context.Context, client *agent.Client, editor buyrequest.Editor, out agent.BuyRequestEditorOutput, change *buyrequest.EditorChanges, message string) (bool, error) {
	privateTurn := editor.Guidance != nil && editor.Guidance.Step == "private" && (out.Step != nil || out.DraftChanges != nil || out.TimeSelection != nil || out.Pricing != nil || out.PriceCeiling != nil)
	if !privateTurn && out.Step == nil && out.PriceCeiling == nil && out.ValuationRequest == nil {
		return false, nil
	}
	g := &buyrequest.GuidanceChange{}
	change.Guidance = g
	if out.SubjectState != nil {
		g.SubjectState = *out.SubjectState
	}
	if out.Step != nil {
		g.Step = *out.Step
	}
	if c := out.PriceCeiling; c != nil {
		g.PriceCeiling = buyrequest.PriceCeiling{HourlyRateCents: c.HourlyRateCents, TotalPriceCents: c.TotalPriceCents}
	}
	if privateTurn {
		limitPrivateAnswer(change, out, message)
		g.Step = "contract"
	}
	if out.ValuationRequest == nil || g.Step != "price" || editor.TargetUserID != nil || editor.Pricing.HourlyRateCents != nil || editor.Pricing.ExpectedTotalPriceCents != nil || change.Pricing.HourlyRateCents.Set || change.Pricing.ExpectedTotalPriceCents.Set {
		return false, nil
	}
	input := agent.NeedValuationInput{Request: *out.ValuationRequest}
	if editor.BuyerCity != "" {
		input.City = &editor.BuyerCity
	}
	quote, err := client.NeedValuation(ctx, input)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		log.Printf("open request valuation unavailable: %v", err)
		return true, nil
	}
	g.SuggestedRate = quote.HourlyRateCents()
	return true, nil
}

func limitPrivateAnswer(change *buyrequest.EditorChanges, out agent.BuyRequestEditorOutput, message string) {
	allowed := make(map[string]bool)
	if edits := out.ExplicitPublicEdits; edits != nil {
		for _, edit := range *edits {
			if quote := strings.TrimSpace(edit.Instruction); quote != "" && strings.Contains(message, quote) {
				allowed[edit.Field] = true
			}
		}
	}
	draft, price := &change.Draft, &change.Pricing
	for name, set := range map[string]*bool{
		"title": &draft.Title.Set, "details": &draft.Details.Set, "meeting_mode": &draft.MeetingMode.Set,
		"location": &draft.Location.Set, "attachment_file_ids": &draft.AttachmentFileIDs.Set, "time_windows": &draft.TimeWindows.Set,
		buyrequest.Duration: &price.DurationMinutes.Set, buyrequest.Rate: &price.HourlyRateCents.Set, buyrequest.Total: &price.ExpectedTotalPriceCents.Set,
	} {
		if !allowed[name] {
			*set = false
		}
	}
	price.Basis = nil
	change.ConfirmPricing = false
	change.ConfirmTime = false
}

func hourlyQuote(cents int64) string {
	digits := strconv.FormatInt(cents/100, 10)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	if cents%100 != 0 {
		digits += fmt.Sprintf(".%02d", cents%100)
	}
	return "¥" + digits + "/时"
}

func suggestionReply(p buyrequest.Pricing) string {
	if p.HourlyRateCents == nil {
		return "这单你想按多少出？直接给一个总预算也可以。"
	}
	text := fmt.Sprintf("建议时价先按 %s 填好了，你可以改。", hourlyQuote(*p.HourlyRateCents))
	if p.DurationMinutes == nil && p.ExpectedTotalPriceCents == nil {
		text += "你想约多久，或总共出多少？"
	}
	return text
}

func validAgentWindows(change buyrequest.EditorChanges, editor buyrequest.Editor, now time.Time) bool {
	if !change.Draft.TimeWindows.Set || change.Guidance == nil && editor.Guidance == nil {
		return true
	}
	if editor.TimeSelection.Target != nil && len(change.Draft.TimeWindows.Value) > 1 {
		return false
	}
	horizon := calendar.NextSevenDays(now)
	needed := editor.Pricing.DurationMinutes
	if change.Pricing.DurationMinutes.Set {
		needed = change.Pricing.DurationMinutes.Value
	}
	for _, w := range change.Draft.TimeWindows.Value {
		if w.StartAt.Before(calendar.CeilToMinute(now)) || w.EndAt.After(horizon.To) || !w.EndAt.After(w.StartAt) {
			return false
		}
		if target := editor.TimeSelection.Target; target != nil {
			ok := false
			for _, slot := range target.AvailableSlots {
				if !w.StartAt.Before(slot.StartAt) && !w.EndAt.After(slot.EndAt) && (needed == nil || w.EndAt.Sub(w.StartAt)/time.Minute >= time.Duration(*needed)) {
					ok = true
					break
				}
			}
			if !ok {
				return false
			}
		}
	}
	return true
}

func guideReply(e buyrequest.Editor) string {
	switch e.Guidance.Step {
	case "price":
		if e.Pricing.HourlyRateCents == nil {
			return "这单你想出多少？可以说时价，也可以直接给我总预算。"
		}
		if e.Pricing.RateSource == "seller" {
			return fmt.Sprintf("对方的报价是 %s，卡片里可以改。", hourlyQuote(*e.Pricing.HourlyRateCents))
		}
		return fmt.Sprintf("时价已填 %s。你想约多久，或总共出多少？", hourlyQuote(*e.Pricing.HourlyRateCents))
	case "time":
		if e.TargetUserID != nil {
			return "日历里是对方未来七天的空档。你方便哪一段？可以选，也可以直接说。"
		}
		return "未来七天你什么时候方便？可以在日历里选几段，也可以直接说。"
	case "place":
		if e.MeetingMode == "offline" && e.BuyerCity != "" {
			return "在" + e.BuyerCity + "哪一带见面方便？"
		}
		if e.MeetingMode == "offline" {
			return "你想在哪个城市、什么地方见面？"
		}
		return "想线上聊，还是约个具体的地方见面？"
	case "private":
		topic := e.Title
		if topic == "" {
			topic = "这次约见"
		}
		return "这段只有你和我能看，可以跳过。" + topic + "的时候，对方怎么做对你最有帮助？有其他在意的也可以告诉我。"
	default:
		return "委托草稿在右边。可以直接改，也可以跟我说，核对好再确认发出。"
	}
}
