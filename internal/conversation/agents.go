package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/sellerprofile"
)

func (s *Service) UseAgents(runtime *agent.Runtime) {
	s.PrepareReply = func(ctx context.Context, scene string, actor Actor, id int64, m Message) (ApplyReply, error) {
		state, history, err := s.replyHistory(ctx, actor, id, m.ID)
		if err != nil {
			return nil, err
		}
		if scene == Negotiation {
			return prepareNegotiation(ctx, runtime, actor, id, m, state, history)
		}
		identity := agent.Actor{UserID: actor.UserID}
		var agentID string
		var editor buyrequest.Editor
		var decode func(json.RawMessage) (ApplyReply, error)
		switch scene {
		case BuyRequest:
			agentID = "buy-request-editor"
			if len(state.cards) == 0 {
				return nil, ErrReadOnly
			}
			if err := json.Unmarshal(state.cards[0].Data, &editor); err != nil {
				return nil, err
			}
			if editor.Status == buyrequest.Published {
				return nil, ErrReadOnly
			}
			if state.directEditAfter >= m.ID {
				return state.textReply(actor, id, "这条消息之后你已手动编辑买单，已保留最新草稿。"), nil
			}
			ctx = agent.WithBuyerEditor(ctx, editor)
			decode = func(raw json.RawMessage) (ApplyReply, error) {
				return s.buyerReply(id, editor, raw, state.laterBuyerFields)
			}
		case TimeListing:
			agentID = "seller-profile-editor"
			if actor.UserID <= 0 {
				return state.textReply(actor, id, "请先登录，再编辑本人的公开标签和可交易时间。"), nil
			}
			if len(state.cards) == 0 {
				return state.textReply(actor, id, "请先完成首次上架，再回来编辑标签和可交易时间。"), nil
			}
			var seller sellerprofile.Editor
			if err := json.Unmarshal(state.cards[0].Data, &seller); err != nil {
				return nil, err
			}
			ctx = agent.WithSellerRecords(ctx, actor.UserID, seller.Current.Rules)
			decode = func(raw json.RawMessage) (ApplyReply, error) { return sellerReply(id, actor.UserID, raw) }
		default:
			return nil, nil
		}
		initial, err := runtime.StartHistory(ctx, agentID, identity)
		if err != nil {
			return nil, err
		}
		result, err := runtime.Run(ctx, agentID, identity, append(initial, history...), m.Text)
		if err != nil {
			return nil, err
		}
		apply, err := decode(result.Output.JSON)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
			if err := state.check(ctx, tx, actor, id); err != nil {
				return ReplyContent{}, err
			}
			if _, err := tx.ExecContext(ctx, "SAVEPOINT editor_reply"); err != nil {
				return ReplyContent{}, err
			}
			reply, err := apply(ctx, tx)
			if err != nil {
				text := editFeedback(err)
				if text == "" {
					return ReplyContent{}, err
				}
				if _, err := tx.ExecContext(ctx, "ROLLBACK TO editor_reply"); err != nil {
					return ReplyContent{}, err
				}
				reply = ReplyContent{Text: text}
			}
			_, err = tx.ExecContext(ctx, "RELEASE editor_reply")
			return reply, err
		}, nil
	}
}

func (state replyState) textReply(actor Actor, id int64, text string) ApplyReply {
	return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		return ReplyContent{Text: text}, state.check(ctx, tx, actor, id)
	}
}

func editFeedback(err error) string {
	var field buyrequest.FieldError
	if errors.As(err, &field) {
		switch field {
		case buyrequest.ErrPricing:
			return "这组价格无法按指定依据计算。请选定两项计算依据，金额精确到分，时长精确到整分钟。"
		case buyrequest.ErrWindows:
			return "请核对候选日期和起止时间，至少留出一段足够长的连续空档。"
		default:
			return "请核对合同字段 " + string(field) + " 后重试，本轮修改尚未写入。"
		}
	}
	return sellerFeedback(err)
}

func (s *Service) buyerReply(id int64, editor buyrequest.Editor, raw json.RawMessage, laterFields map[string]bool) (ApplyReply, error) {
	var out agent.BuyRequestEditorOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Reply) == "" {
		return nil, agent.ErrInvalidOutput
	}
	change, err := buyerChanges(out)
	if err != nil {
		return nil, err
	}
	keptManual := preserveManualEdits(&change, editor, laterFields)
	return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		content := ReplyContent{Text: out.Reply}
		if keptManual {
			content.Text = "已保留你随后在面板填写的内容，卡片显示按最新输入计算的草稿。"
		}
		if out.DraftChanges == nil && out.Pricing == nil && out.TimeSelection == nil {
			return content, nil
		}
		current, err := s.requests.EditConversation(ctx, tx, id, editor.BuyRequest, change)
		if err != nil {
			return content, err
		}
		content.StateUpdate = current.Update
		for _, item := range []struct {
			show bool
			kind string
			data any
		}{
			{out.Pricing != nil, "pricing", current.Pricing},
			{out.TimeSelection != nil, "time_selection", current.TimeSelection},
			{out.DraftChanges != nil, BuyRequest, current.BuyRequest},
		} {
			if item.show {
				card, err := makeCard(item.kind, item.data)
				if err != nil {
					return content, err
				}
				content.Cards = append(content.Cards, card)
			}
		}
		return content, nil
	}, nil
}
