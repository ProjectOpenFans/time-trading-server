package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"strings"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/auth"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/calendar"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

var actionIssues = map[string]error{
	"editor_version_conflict":    ErrEditorVersion,
	"unauthorized":               auth.ErrUnauthorized,
	"buyer_login_required":       buyrequest.ErrUnauthorized,
	"listing_required":           profile.ErrListingRequired,
	"target_user_id":             buyrequest.ErrTarget,
	"title":                      buyrequest.ErrTitle,
	"details":                    buyrequest.ErrDetails,
	"attachments":                buyrequest.ErrAttachments,
	"duration_minutes":           buyrequest.ErrDuration,
	"expected_total_price_cents": buyrequest.ErrExpectedTotalPrice,
	"hourly_rate_cents":          buyrequest.ErrHourlyRate,
	"pricing":                    buyrequest.ErrPricing,
	"time_windows":               buyrequest.ErrWindows,
	"meeting_mode":               buyrequest.ErrMeetingMode,
	"location":                   buyrequest.ErrLocation,
	"profile":                    profile.ErrInvalidRequest,
	"trading_preferences":        profile.ErrListingPreferences,
	"bio":                        profile.ErrListingBio,
	"expected_hourly_rate_cents": profile.ErrListingRate,
	"attachment_file_ids":        profile.ErrListingAttachments,
	"invalid_file":               files.ErrInvalid,
	"tags":                       sellerprofile.ErrTags,
	"private_tag":                sellerprofile.ErrPreference,
	"weekly_scope_required":      sellerprofile.ErrWeeklyScope,
	"invalid_availability":       calendar.ErrInvalidRequest,
	"date_overrides":             calendar.ErrInvalidDateOverride,
	"availability_conflict":      calendar.ErrAvailabilityConflict,
	"availability_not_found":     calendar.ErrAvailabilityNotFound,
}

func (o actionOutcome) failure() error {
	if len(o.Bookings) > 0 {
		return &calendar.BoundBookingsError{Bookings: o.Bookings}
	}
	return actionIssues[o.Issue]
}

func failedAction(name string, err error) (actionOutcome, bool) {
	var bound *calendar.BoundBookingsError
	if errors.As(err, &bound) {
		return actionOutcome{Action: name, Result: "failed", Issue: "calendar_slot_bound", Bookings: bound.Bookings}, true
	}
	for code, issue := range actionIssues {
		if errors.Is(err, issue) {
			return actionOutcome{Action: name, Result: "failed", Issue: code}, true
		}
	}
	return actionOutcome{}, false
}

func (o actionOutcome) feedback() string {
	if o.Issue != "" {
		err := o.failure()
		if len(o.Bookings) > 0 {
			return "这个时段已关联预约，请保留预约所需的时间，再保存资料。"
		}
		switch {
		case errors.Is(err, auth.ErrUnauthorized), errors.Is(err, buyrequest.ErrUnauthorized):
			return "草稿还在，请先登录再提交。"
		case errors.Is(err, ErrEditorVersion):
			return "资料刚有变化，请核对最新面板后再确认。"
		case errors.Is(err, profile.ErrListingRequired):
			return "请先完成首次上架，再编辑上架资料。"
		case errors.Is(err, calendar.ErrAvailabilityConflict):
			return "这段时间与已有排班重叠，请调整暂存时段后再保存。"
		}
		if text := editFeedback(err); text != "" {
			return text
		}
		return "这次操作未完成，请核对面板后重试。"
	}
	if o.update == nil {
		switch o.Result {
		case "previewed":
			return "资料预览与操作前一致。"
		case "updated":
			return "这些内容已在当前买单草稿中。"
		}
	}
	switch o.Action {
	case agent.PublishBuyRequest:
		return "买单已发出，可以在我的买单中查看。"
	case agent.SaveSellerProfile:
		return "资料已保存，新的上架设置已生效。"
	case "edit_seller_preview":
		return "资料预览已更新，保存后生效。"
	case "confirm_pricing":
		return "已确认当前价格。"
	case "confirm_time":
		return "已确认选中的候选时段。"
	case "edit_pricing":
		return "价格已更新，当前金额可在草稿中查看。"
	default:
		return "买单草稿已更新。"
	}
}

func (s *Service) explainCommitted(ctx context.Context, actor Actor, id int64, result SendResult, outcome actionOutcome) SendResult {
	if s.explainAction == nil || result.Reply == nil {
		return result
	}
	panel := result.PinnedCards
	switch outcome.After.(type) {
	case buyrequest.Editor, buyrequest.BuyRequest, sellerprofile.Editor:
		panel = nil
	}
	facts, err := json.Marshal(struct {
		actionOutcome
		Submitted json.RawMessage `json:"submitted_fields,omitempty"`
		Changes   any             `json:"changes,omitempty"`
		Guidance  string          `json:"guidance"`
		UserText  string          `json:"user_text,omitempty"`
		Panel     []Card          `json:"panel,omitempty"`
	}{outcome, outcome.submitted, outcome.update, result.Reply.Text, result.Message.Text, panel})
	if err != nil {
		return result
	}
	response, err := s.explainAction(ctx, actor, string(facts))
	if err != nil || strings.TrimSpace(response.Reply) == "" {
		return result
	}
	reply := *result.Reply
	reply.Text = response.Reply
	var awaiting, version string
	if response.AwaitingConfirmation != nil && len(result.PinnedCards) > 0 && outcome.Result != "published" {
		value := *response.AwaitingConfirmation
		switch result.PinnedCards[0].Type {
		case BuyRequest:
			if value == "confirm_pricing" || value == "confirm_time" || value == agent.PublishBuyRequest {
				awaiting = value
			}
		case "seller_profile":
			if value == agent.SaveSellerProfile {
				awaiting = value
			}
		}
		if awaiting != "" {
			version, err = turnVersion(result.PinnedCards)
			if err != nil {
				return result
			}
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result
	}
	defer tx.Rollback()
	updated, err := tx.ExecContext(ctx, "UPDATE conversation_messages SET text=?,awaiting_confirmation=nullif(?,''),editor_version=nullif(?,'') WHERE conversation_id=? AND id=? AND reply_to_id=?", reply.Text, awaiting, version, id, reply.ID, result.Message.ID)
	if err != nil {
		return result
	}
	n, err := updated.RowsAffected()
	if err != nil {
		return result
	}
	if n == 0 {
		updated, err = tx.ExecContext(ctx, `UPDATE seller_save_receipts SET result=json_set(result,'$.reply.text',?) WHERE conversation_id=? AND user_id=? AND json_extract(result,'$.reply.id')=?`, reply.Text, id, actor.UserID, reply.ID)
		if err != nil {
			return result
		}
		if n, err = updated.RowsAffected(); err != nil || n == 0 {
			return result
		}
	}
	if err := tx.Commit(); err != nil {
		log.Printf("conversation %d explain action: %v", id, err)
		return result
	}
	result.Reply = &reply
	return result
}

func insertBrokerReply(ctx context.Context, tx *sql.Tx, id, inputID int64, content ReplyContent) (Message, error) {
	var brokerID int64
	if err := tx.QueryRowContext(ctx, "SELECT id FROM conversation_participants WHERE conversation_id=? AND kind='broker'", id).Scan(&brokerID); err != nil {
		return Message{}, err
	}
	return insertMessage(ctx, tx, id, brokerID, messageOrigin{replyTo: &inputID}, content)
}
