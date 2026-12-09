package trademanagement

import (
	"context"

	"time-trading-server/internal/calendar"
)

func openMatchingFeedback(ctx context.Context, db calendar.Executor, id int64, outcome *Outcome) error {
	var technical, price, declined, blocked, noSlots int
	err := db.QueryRowContext(ctx, `SELECT
		count(*) FILTER (WHERE state IN ('failed','a2a_failed','negotiating')) +
		  coalesce((SELECT state='failed' OR claim IS NOT NULL FROM matching_scans WHERE buy_request_id=?1 AND seller_id IS NULL
		    AND (state IN ('done','failed') OR claim IS NOT NULL) ORDER BY due_at DESC LIMIT 1),0) +
		  EXISTS(SELECT 1 FROM matching_scans WHERE buy_request_id=?1 AND seller_id IS NOT NULL AND (state='failed' OR claim IS NOT NULL)),
		count(*) FILTER (WHERE state='price'),count(*) FILTER (WHERE state='declined'),
		count(*) FILTER (WHERE state='blocked'),count(*) FILTER (WHERE state IN ('no_slots','lost_slots'))
		FROM matching_candidates WHERE buy_request_id=?1`, id).Scan(&technical, &price, &declined, &blocked, &noSlots)
	if err != nil {
		return err
	}
	var blocker, suggestion string
	switch {
	case technical > 0:
		outcome.Reason = "a2a_failed"
		blocker, suggestion = "系统未能在匹配期限内完成全部匹配或协商。", "可以保留原条件，稍后再发一份委托。"
	case price > 0:
		outcome.Reason = "no_deal"
		blocker, suggestion = "协商中出现了不同的总价，截止时仍未谈定合同。", "可以调整出价或时长，再发一份委托。"
	case declined > 0:
		outcome.Reason = "no_deal"
		blocker, suggestion = "经纪人已开始协商，截止时仍未谈定合同。", "可以写明最想完成的事，以及哪些条件可以商量。"
	case blocked > 0:
		blocker, suggestion = "在有共同空档的人选中，未找到符合这次委托条件的人。", "可以区分必须满足的条件和可以商量的偏好，再发一份委托。"
	case noSlots > 0:
		blocker, suggestion = "所选时段内没有双方都可用的连续空档。", "可以再增加一个可约时段。"
	default:
		blocker, suggestion = "截至匹配结束，这份委托还没有找到人选。", "可以增加可选日期，再发一份委托。"
	}
	outcome.Blocker, outcome.Suggestion = &blocker, &suggestion
	return nil
}
