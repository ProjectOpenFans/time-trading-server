package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
	"time-trading-server/internal/calendar"
)

const draftPatch = "contract_draft_patch"

func (d *DraftContext) canonical() (string, error) {
	if d == nil {
		return "", nil
	}
	if d.BaseVersionNo < 1 || d.Changes == nil {
		return "", ErrInvalid
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return "", ErrInvalid
	}
	var value map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", ErrInvalid
	}
	raw, err = json.Marshal(value)
	return string(raw), err
}

func (d *DraftContext) terms(b booking.Detail) (booking.ContractTerms, error) {
	base := b.Contract.Versions[len(b.Contract.Versions)-1]
	if d == nil {
		return base.Terms, nil
	}
	if b.Status != booking.Negotiating {
		return booking.ContractTerms{}, booking.ErrInvalidBookingState
	}
	if d.BaseVersionNo != base.VersionNo {
		return booking.ContractTerms{}, booking.ErrVersionConflict
	}
	return base.Terms.WithChanges(d.Changes)
}

func (s *Service) negotiationDetail(ctx context.Context, tx *sql.Tx, actor Actor, id int64, at time.Time) (booking.Detail, error) {
	var bookingID int64
	if err := tx.QueryRowContext(ctx, "SELECT booking_id FROM booking_conversations WHERE conversation_id=?", id).Scan(&bookingID); err != nil {
		return booking.Detail{}, err
	}
	return s.bookings.ReadDetail(ctx, tx, actor.UserID, bookingID, at)
}

func prepareNegotiation(ctx context.Context, runtime *agent.Runtime, actor Actor, id int64, m Message, state replyState, history []json.RawMessage) (ApplyReply, error) {
	b := *state.booking
	if m.editorVersion != fmt.Sprintf("%d/%d", b.Revision, state.roomDraft.Revision) {
		return nil, ErrRetrySuperseded
	}
	s := state.service
	out, err := runRoomTurn(ctx, runtime, actor.UserID, history, state.roomFacts, m.Text)
	if err != nil {
		return nil, err
	}
	if out.RequestedDate != "" {
		queried := out.RequestedDate
		date, err := time.ParseInLocation(time.DateOnly, out.RequestedDate, roomZone)
		if err != nil {
			return nil, agent.ErrInvalidOutput
		}
		tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		slots, err := roomSlots(ctx, tx, b, calendar.Window{From: date, To: date.AddDate(0, 0, 1)}, state.at)
		tx.Rollback()
		if err != nil {
			return nil, err
		}
		state.roomFacts["queried_date"] = out.RequestedDate
		state.roomFacts["available_slots"] = append(state.roomFacts["available_slots"].([]calendar.Slot), slots...)
		out, err = runRoomTurn(ctx, runtime, actor.UserID, history, state.roomFacts, m.Text)
		if err != nil {
			return nil, err
		}
		if out.RequestedDate != "" {
			return nil, agent.ErrInvalidOutput
		}
		if out.OpenTimePicker {
			out.RequestedDate = queried
		}
	}
	return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		if err := state.check(ctx, tx, actor, id); err != nil {
			return ReplyContent{}, err
		}
		return s.applyRoomOutput(ctx, tx, b, state.roomDraft, m.Text, out)
	}, nil
}

func roomDecisionFeedback(err error) string {
	switch {
	case errors.Is(err, booking.ErrSlotUnavailable):
		return "这个时段已经不可约，请重新选一段。"
	case errors.Is(err, booking.ErrSellerCalendarConflict), errors.Is(err, booking.ErrBuyerCalendarConflict):
		return "这个时段与已有日程重叠，请选其他时间。"
	case errors.Is(err, booking.ErrOfferLimitReached):
		return "你已发过三次新版。可以查看当前版本、等待对方回应或取消交易。"
	case errors.Is(err, booking.ErrOfferUnchanged):
		return "草稿和当前正式版相同。"
	case errors.Is(err, booking.ErrForbidden):
		return "你已经接受这版，请等对方回应。"
	case errors.Is(err, booking.ErrInvalidBookingState), errors.Is(err, booking.ErrVersionConflict):
		return "交易有了新进展，请查看最新合同。"
	}
	return ""
}

func (s *Service) applyRoomOutput(ctx context.Context, tx *sql.Tx, b booking.Detail, d booking.RoomDraft, message string, out roomOutput) (ReplyContent, error) {
	content := ReplyContent{Text: out.Reply}
	now := s.now()
	if b.Status != booking.Negotiating {
		if len(out.Changes) > 0 || out.Action != "" || out.OpenTimePicker {
			content.Text = "合同已定稿，可以查看最终条款和付款期限。"
		}
		return content, nil
	}
	if out.Action != "" && !roomActionAuthorized(message, out.Action) {
		out.Action = ""
		if len(out.Changes) == 0 {
			content.Text = "如果要办理，请明确告诉我是发出草稿、接受正式版，还是放弃改动。"
		}
	}
	if out.Action == "discard" {
		_, err := s.bookings.WriteRoomDraft(ctx, tx, b, booking.DraftEdit{ExpectedRevision: &d.Revision, BaseVersionNo: b.Contract.CurrentVersionNo, Changes: booking.DraftChanges{}}, now)
		if err == nil {
			content.Text = "已放弃你的未发改动，当前显示最新正式合同。"
		}
		return content, err
	}
	if out.Action == "accept" {
		if refersToOlderVersion(message, b.Contract.CurrentVersionNo) {
			return ReplyContent{Text: fmt.Sprintf("现在可签署的是第 %d 版。请先核对这版条款。", b.Contract.CurrentVersionNo)}, nil
		}
		if (len(d.Changes) > 0 || len(out.Changes) > 0) && !containsPhrase(message, "原版", "原来那版", "对方那版", "对方的版本", "正式版", "最新版本", "对方发的") {
			return ReplyContent{Text: "你还有未发的改动。你是想发出自己的草稿，还是接受对方原来那一版？"}, nil
		}
		out.Changes = nil
		out.OpenTimePicker = false
	}
	if d.Stale && (out.Action == "send" || len(out.Changes) > 0) {
		return ReplyContent{Text: "对方已经发来新版。你的旧草稿还在，请在面板核对要带入的改动。"}, nil
	}
	if len(out.Changes) > 0 && roomIsDiscussion(message) {
		return ReplyContent{Text: "这次只讨论可行性。确定要改时，请告诉我采用哪项条款。"}, nil
	}
	base := b.Contract.Versions[len(b.Contract.Versions)-1].Terms
	terms := base
	var err error
	if !d.Stale && len(d.Changes) > 0 {
		terms, err = base.WithChanges(d.Changes)
		if err != nil {
			return content, err
		}
	}
	var priceNote string
	if len(out.Changes) > 0 {
		if out.Changes["total_price_cents"] != nil {
			upper := containsPhrase(message, "不超过", "最多", "控制在", "至多", "上限")
			lower := containsPhrase(message, "不少于", "至少", "不低于", "下限")
			exact := containsPhrase(message, "正好", "恰好", "刚好")
			switch {
			case upper && !lower && !exact:
				out.TotalPriceRule = "at_most"
			case lower && !upper && !exact:
				out.TotalPriceRule = "at_least"
			case exact && !upper && !lower:
				out.TotalPriceRule = "exact"
			}
		}
		proposed, feedback, picker, err := s.editedRoomTerms(ctx, tx, b, terms, out, now)
		if err != nil {
			return content, err
		}
		patch, err := booking.DraftDifference(terms.VersionInput, proposed.VersionInput)
		if err != nil {
			return content, err
		}
		if len(patch) > 0 {
			changes, err := booking.DraftDifference(base.VersionInput, proposed.VersionInput)
			if err != nil {
				return content, err
			}
			d, err = s.bookings.WriteRoomDraft(ctx, tx, b, booking.DraftEdit{ExpectedRevision: &d.Revision, BaseVersionNo: b.Contract.CurrentVersionNo, Changes: changes}, now)
			if err != nil {
				return content, err
			}
			card, err := makeCard(draftPatch, DraftContext{BaseVersionNo: d.BaseVersionNo, Changes: patch})
			if err != nil {
				return content, err
			}
			content.Cards = append(content.Cards, card)
			terms = proposed
		}
		if feedback != "" {
			content.Text = feedback
			if len(patch) > 0 {
				content.Text = "已把其余改动存入你的草稿。" + feedback
			}
			out.Action = ""
		} else if raw := out.Changes["total_price_cents"]; raw != nil {
			var target int64
			if json.Unmarshal(raw, &target) == nil && target != proposed.TotalPriceCents {
				priceNote = fmt.Sprintf("按整元时价 %s/时，总价 %s。", roomAmount(proposed.HourlyRateCents), roomAmount(proposed.TotalPriceCents))
				content.Text = priceNote + "这项改动在你的私有草稿里。"
			}
		}
		out.OpenTimePicker = picker
	}
	if out.OpenTimePicker {
		if out.Action == "send" {
			content.Text = "请先从时间轴选定完整时段，再发出草稿。"
			if len(content.Cards) > 0 {
				content.Text = "其他改动已存入你的草稿。" + content.Text
			}
		}
		picker := map[string]any{"booking_id": b.ID, "seller_id": b.Seller.ID, "base_version_no": b.Contract.CurrentVersionNo}
		if out.RequestedDate != "" {
			picker["date"] = out.RequestedDate
		} else if raw := out.Changes["start_at"]; raw != nil {
			var start time.Time
			if json.Unmarshal(raw, &start) == nil {
				picker["date"] = start.In(roomZone).Format(time.DateOnly)
			}
		}
		card, err := makeCard("contract_time_picker", picker)
		if err != nil {
			return content, err
		}
		content.Cards = append(content.Cards, card)
		return content, nil
	}
	if out.Action == "" {
		return content, nil
	}
	if out.Action == "send" && len(d.Changes) == 0 {
		content.Text = "你还没有未发的改动。"
		return content, nil
	}
	if out.Action == "accept" && b.Role == booking.Buyer && b.Contract.Versions[len(b.Contract.Versions)-1].AcceptedAt.Seller != nil {
		current, err := s.bookings.ReadDetail(ctx, tx, b.Buyer.ID, b.ID, now)
		if err != nil {
			return content, err
		}
		if current.NextDeadline == nil || !now.Before(current.NextDeadline.At) {
			return ReplyContent{Text: "这一版的签署期限已过，请刷新交易状态。"}, nil
		}
		for _, action := range current.Actions {
			if action.Name == "accept_version" && !action.Enabled {
				return ReplyContent{Text: "这个时段已有日程冲突，请先改约时间。"}, nil
			}
		}
		card, err := makeCard("contract_payment_confirmation", map[string]any{"booking_id": b.ID, "expected_revision": b.Revision, "version_no": b.Contract.CurrentVersionNo, "total_price_cents": base.TotalPriceCents})
		if err != nil {
			return content, err
		}
		content.Cards = append(content.Cards, card)
		content.Text = "请核对「接受并付款」。点确认后签署这版，点「再想想」可以继续谈。"
		return content, nil
	}
	if _, err = tx.ExecContext(ctx, "SAVEPOINT room_action"); err != nil {
		return content, err
	}
	err = s.bookings.ApplyRoomAction(ctx, tx, b, out.Action, terms.VersionInput, now)
	if err != nil {
		feedback := roomDecisionFeedback(err)
		if feedback == "" {
			return content, err
		}
		if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO room_action"); rollbackErr != nil {
			return content, rollbackErr
		}
		content.Text = feedback
		if errors.Is(err, booking.ErrSlotUnavailable) || errors.Is(err, booking.ErrSellerCalendarConflict) || errors.Is(err, booking.ErrBuyerCalendarConflict) {
			card, cardErr := makeCard("contract_time_picker", map[string]any{"booking_id": b.ID, "seller_id": b.Seller.ID, "base_version_no": b.Contract.CurrentVersionNo, "date": terms.StartAt.In(roomZone).Format(time.DateOnly)})
			if cardErr != nil {
				return content, cardErr
			}
			content.Cards = append(content.Cards, card)
		}
	} else if out.Action == "send" {
		version := b.Contract.CurrentVersionNo + 1
		if err := terms.ResolveFiles(ctx, tx, b.RoleUserID(), b.ID); err != nil {
			return content, err
		}
		card, err := roomVersionCard(b.ID, version, "sent_version", b.Role, terms)
		if err != nil {
			return content, err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM booking_room_reports WHERE conversation_id=? AND version_no=?", b.NegotiationConversationID, version); err != nil {
			return content, err
		}
		content.Cards = []Card{card}
		content.Text = fmt.Sprintf("第 %d 版已发出，你已接受这一版，现在等对方回应。", version) + priceNote
	} else if baseVersion := b.Contract.Versions[len(b.Contract.Versions)-1]; b.Role == booking.Seller && baseVersion.AcceptedAt.Buyer != nil {
		content.Text = "你已接受，合同已定稿，现在等买家付款。"
	} else {
		content.Text = "你已接受这一版，现在等对方回应。"
	}
	_, err = tx.ExecContext(ctx, "RELEASE room_action")
	return content, err
}
