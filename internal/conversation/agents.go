package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
	"time-trading-server/internal/files"
	"time-trading-server/internal/profile"
	"time-trading-server/internal/sellerprofile"
)

func (s *Service) UseAgents(runtime *agent.Runtime) {
	s.roomAgent = runtime
	s.explainAction = func(ctx context.Context, actor Actor, facts string) (agent.EditorActionReplyOutput, error) {
		var output agent.EditorActionReplyOutput
		result, err := runtime.Run(ctx, "editor-action-reply", agent.Actor{UserID: actor.UserID}, nil, facts)
		if err != nil {
			return output, err
		}
		err = json.Unmarshal(result.Output.JSON, &output)
		return output, err
	}
	s.PrepareReply = func(ctx context.Context, scene string, actor Actor, id int64, m Message) (ApplyReply, error) {
		state, history, err := s.readReplyInputs(ctx, actor, id, m.ID)
		if err != nil {
			return nil, err
		}
		if scene == Negotiation {
			return prepareNegotiation(ctx, runtime, actor, id, m, state, history)
		}
		identity := agent.Actor{UserID: actor.UserID}
		var agentID, commandName string
		var editor buyrequest.Editor
		var decode func(json.RawMessage) (ApplyReply, error)
		switch scene {
		case BuyRequest:
			agentID = "buy-request-editor"
			commandName = agent.PublishBuyRequest
			if len(state.cards) == 0 {
				return nil, ErrReadOnly
			}
			if err := json.Unmarshal(state.cards[0].Data, &editor); err != nil {
				return nil, err
			}
			if editor.Status == buyrequest.Published {
				return state.textReply(actor, id, "这张买单已发出，沿用发出时的内容。"), nil
			}
			if state.directEditAfter >= m.ID {
				return state.textReply(actor, id, "这条消息之后你已手动编辑买单，已保留最新草稿。"), nil
			}
			ctx = agent.WithBuyerEditor(ctx, editor)
			decode = func(raw json.RawMessage) (ApplyReply, error) {
				return s.buyerReply(ctx, runtime.ForActor(identity), id, editor, raw, state, m)
			}
		case TimeListing:
			agentID = "seller-profile-editor"
			commandName = agent.SaveSellerProfile
			if actor.UserID <= 0 {
				return state.textReply(actor, id, "请先登录，再编辑你的上架资料。"), nil
			}
			if len(state.cards) == 0 {
				return state.textReply(actor, id, "请先完成首次上架，再回来编辑资料和可交易时间。"), nil
			}
			var seller sellerprofile.Editor
			if err := json.Unmarshal(state.cards[0].Data, &seller); err != nil {
				return nil, err
			}
			ctx = agent.WithSellerRecords(ctx, actor.UserID, seller.Current.Rules)
			decode = func(raw json.RawMessage) (ApplyReply, error) {
				return sellerReply(id, actor.UserID, raw, state, seller, m.editorVersion != state.version)
			}
		default:
			return nil, nil
		}
		result, command, err := runEditorTurn(ctx, runtime, agentID, commandName, identity, history, state.snapshot, m.Text)
		if err != nil {
			return nil, err
		}
		intent := confirmationFor(m.Text, commandName, state.awaiting)
		permitted := intent == requestedConfirmation
		if command.Requested && permitted && (state.version != m.editorVersion || state.latestID != m.ID) {
			return state.textReply(actor, id, "这条消息之后资料或对话有了更新，请核对当前面板后再提交。"), nil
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
				name := "edit_draft"
				if scene == TimeListing {
					name = "edit_seller_preview"
				}
				if failed, ok := failedAction(name, err); ok {
					reply.outcome = &failed
				}
			} else if command.Requested && !permitted {
				reply.Text, reply.awaiting = clarifyCommand(commandName, intent, editor)
			} else if command.Requested {
				reply, err = s.finishCommand(ctx, tx, id, state.viewer, commandName, reply)
				if err != nil {
					return ReplyContent{}, err
				}
			}
			_, err = tx.ExecContext(ctx, "RELEASE editor_reply")
			return reply, err
		}, nil
	}
}

func runEditorTurn(ctx context.Context, runtime *agent.Runtime, scene, commandName string, actor agent.Actor, history []json.RawMessage, snapshot json.RawMessage, message string) (agent.RunResult, *agent.EditorCommand, error) {
	for attempt := 0; ; attempt++ {
		turn, command := agent.WithEditorCommand(ctx, commandName, actor)
		result, err := runtime.RunWithSnapshot(turn, scene, actor, history, snapshot, message, nil)
		var issue *agent.ContractError
		if attempt == 1 || !errors.As(err, &issue) || !errors.Is(err, agent.ErrInvalidOutput) {
			return result, command, err
		}
		var facts map[string]json.RawMessage
		if jsonErr := json.Unmarshal(snapshot, &facts); jsonErr != nil {
			return result, command, jsonErr
		}
		facts["output_correction"], _ = json.Marshal("上一份结构化回复未写入。请保持本轮用户意图，按输出契约纠正字段位置或类型：" + issue.Error())
		snapshot, err = json.Marshal(facts)
		if err != nil {
			return result, command, err
		}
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
			return "请补充总预算，或给出时价和时长来计算总价。金额精确到分，时长用整分钟。"
		case buyrequest.ErrTitle:
			return "请给买单起个标题。"
		case buyrequest.ErrDetails:
			return "请补充这次想交流的内容。"
		case buyrequest.ErrWindows:
			return "请核对候选日期和起止时间，至少留出一段足够长的连续空档。"
		case buyrequest.ErrLocation:
			return "线下见面还需要具体地点，你想约在哪里？"
		case buyrequest.ErrMeetingMode:
			return "这次想线上交流，还是线下见面？"
		case buyrequest.ErrAttachments:
			return "请从当前合同或已选的文件中指定附件，或先上传需要的文件。"
		case buyrequest.ErrTarget:
			return "请在面板中 @ 选择本次想约的卖家。"
		case buyrequest.ErrHourlyRate:
			return "请告诉我每小时的报价。金额可以精确到分。"
		case buyrequest.ErrDuration:
			return "请告诉我预计需要多少分钟。"
		case buyrequest.ErrExpectedTotalPrice:
			return "请告诉我这次的总预算。"
		}
	}
	if errors.Is(err, ErrEditorVersion) {
		return "面板刚有更新，请核对最新内容后再确认。"
	}
	if errors.Is(err, files.ErrInvalid) {
		return "请重新选择已上传且用途匹配的文件。"
	}
	if errors.Is(err, profile.ErrInvalidRequest) {
		return "请核对昵称、城市、性别和头像后重试。"
	}
	var listingField profile.ListingFieldError
	if errors.As(err, &listingField) {
		switch listingField {
		case profile.ErrListingRate:
			return "请填写有效的期望时价。"
		case profile.ErrListingBio:
			return "简介最多 20 个字，请缩短后再试。"
		case profile.ErrListingPreferences:
			return "请将接单偏好写成非空的短句。"
		case profile.ErrListingAttachments:
			return "请从已选作品中指定要保留的文件。"
		}
	}
	return sellerFeedback(err)
}

func (s *Service) buyerReply(ctx context.Context, client *agent.Client, id int64, editor buyrequest.Editor, raw json.RawMessage, state replyState, message Message) (ApplyReply, error) {
	var out agent.BuyRequestEditorOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	if strings.TrimSpace(out.Reply) == "" {
		return nil, agent.ErrInvalidOutput
	}
	if out.Step != nil && *out.Step == "none" {
		return func(context.Context, *sql.Tx) (ReplyContent, error) { return ReplyContent{Text: out.Reply}, nil }, nil
	}
	change, err := buyerChanges(out)
	if err != nil {
		return nil, err
	}
	quote, err := s.buyerGuidance(ctx, client, editor, out, &change, message.Text)
	if err != nil {
		return nil, err
	}
	if change.Draft.AttachmentFileIDs.Set && !state.permitsFiles(change.Draft.AttachmentFileIDs.Value, files.Trade, files.IDs(editor.Attachments)) {
		return func(context.Context, *sql.Tx) (ReplyContent, error) { return ReplyContent{}, buyrequest.ErrAttachments }, nil
	}
	pricingUnclear := change.ConfirmPricing && confirmationFor(message.Text, "confirm_pricing", state.awaiting) != requestedConfirmation
	timeUnclear := change.ConfirmTime && confirmationFor(message.Text, "confirm_time", state.awaiting) != requestedConfirmation
	change.ConfirmPricing = change.ConfirmPricing && !pricingUnclear
	change.ConfirmTime = change.ConfirmTime && !timeUnclear
	if (change.ConfirmTime || change.ConfirmPricing) && state.version != message.editorVersion {
		return func(context.Context, *sql.Tx) (ReplyContent, error) { return ReplyContent{}, ErrEditorVersion }, nil
	}
	keptManual := preserveManualEdits(&change, editor, state.laterBuyerFields)
	if change.Guidance != nil && len(state.laterBuyerFields) > 0 {
		if state.laterBuyerFields["private_notes"] || state.laterBuyerFields["price_ceiling"] {
			change.Guidance.PriceCeiling = buyrequest.PriceCeiling{}
		}
		if state.laterBuyerFields[buyrequest.Rate] || state.laterBuyerFields[buyrequest.Total] || state.laterBuyerFields["target_user_id"] {
			change.Guidance.SuggestedRate = nil
			quote = nil
		}
	}
	return func(ctx context.Context, tx *sql.Tx) (ReplyContent, error) {
		content := ReplyContent{Text: out.Reply}
		if out.AwaitingConfirmation != nil {
			content.awaiting = *out.AwaitingConfirmation
		}
		if pricingUnclear || timeUnclear {
			content.Text = "草稿已保留。你想确认价格还是候选时间？"
			content.awaiting = ""
		}
		if keptManual {
			content.Text = "已保留你随后在面板填写的内容，卡片显示按最新输入计算的草稿。"
		}
		validWindows := validAgentWindows(change, editor, state.at)
		if !validWindows {
			change.Draft.TimeWindows.Set = false
			change.ConfirmTime = false
			if change.Guidance == nil || change.Guidance.Step != "subject" && change.Guidance.Step != "price" {
				if change.Guidance != nil {
					change.Guidance.Step = "time"
				}
				content.Text = "这段时间现在选不了。可以在未来七天的日历里选一段足够长的时间，也可以告诉我另一个时间。"
			}
		}
		if change.Guidance == nil && out.DraftChanges == nil && out.Pricing == nil && out.TimeSelection == nil {
			return content, nil
		}
		current, err := s.requests.EditConversation(ctx, tx, id, editor.BuyRequest, change)
		if err != nil {
			return content, err
		}
		content.StateUpdate = current.Update
		step := ""
		if change.Guidance != nil && change.Guidance.Step != "" && current.Guidance != nil {
			step = current.Guidance.Step
			if out.Step != nil && *out.Step != step && validWindows && !keptManual && !pricingUnclear && !timeUnclear {
				content.Text = guideReply(current.Editor)
				content.awaiting = ""
			}
		}
		if step == "price" && !keptManual && (quote != nil || (editor.Pricing.RateSource == "seller" && current.Pricing.HourlyRateCents == nil)) {
			content.Text = suggestionReply(current.Pricing, quote, current.Title)
		}
		for _, item := range []struct {
			show bool
			kind string
			data any
		}{
			{step == "price" || (step == "" && out.Pricing != nil), "pricing", current.Pricing},
			{step == "time" || (step == "" && out.TimeSelection != nil), "time_selection", current.TimeSelection},
			{step == "contract" || (step == "" && out.DraftChanges != nil), BuyRequest, current.BuyRequest},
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
