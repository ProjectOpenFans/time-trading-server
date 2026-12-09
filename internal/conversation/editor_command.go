package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"strings"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/buyrequest"
)

func (s *Service) finishCommand(ctx context.Context, tx *sql.Tx, id int64, self Participant, name string, content ReplyContent) (ReplyContent, error) {
	if _, err := tx.ExecContext(ctx, "SAVEPOINT editor_command"); err != nil {
		return content, err
	}
	var out actionOutcome
	var err error
	switch name {
	case agent.PublishBuyRequest:
		draft, readErr := buyrequest.ConversationDraft(ctx, tx, id, self.UserID, self.guestHash)
		if readErr != nil {
			return content, readErr
		}
		editor, readErr := s.requests.ReadEditor(ctx, tx, id, draft, s.now())
		if readErr != nil {
			return content, readErr
		}
		out = actionOutcome{Action: name, Result: "published"}
		out.After, out.update, err = s.requests.PublishConversation(ctx, tx, self.UserID, editor)
	case agent.SaveSellerProfile:
		out, err = sellerAction(ctx, tx, id, self, ActionInput{Action: name, Data: json.RawMessage(`{}`)})
	default:
		return content, ErrInvalid
	}
	if err != nil {
		var handled bool
		out, handled = failedAction(name, err)
		if !handled {
			return content, err
		}
		if _, err := tx.ExecContext(ctx, "ROLLBACK TO editor_command"); err != nil {
			return content, err
		}
	}
	if _, err := tx.ExecContext(ctx, "RELEASE editor_command"); err != nil {
		return content, err
	}
	if out.update != nil {
		if content.StateUpdate != nil {
			maps.Copy(out.update.Changes, content.StateUpdate.Changes)
		}
		content.StateUpdate = out.update
	} else {
		out.update = content.StateUpdate
	}
	card, err := makeCard("action_result", out)
	if err != nil {
		return content, err
	}
	content.Cards = append(content.Cards, card)
	content.Text = out.feedback()
	if out.Result == "failed" && content.StateUpdate != nil {
		content.Text = "本轮修改已保留。" + content.Text
	}
	content.outcome = &out
	return content, nil
}

func containsPhrase(text string, phrases ...string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

type confirmationIntent int

const (
	unclearConfirmation confirmationIntent = iota
	requestedConfirmation
	declinedConfirmation
	askedAboutConfirmation
)

func confirmationFor(text, command, pending string) confirmationIntent {
	turn := strings.ToLower(strings.Trim(strings.TrimSpace(text), "。！!，、. "))
	switch turn {
	case "好", "好的", "行", "可以", "是", "是的", "对", "嗯", "确认", "确认吧", "确定", "同意", "没问题", "就这样", "按这个来", "ok", "yes":
		if command == pending {
			return requestedConfirmation
		}
		return unclearConfirmation
	}
	var verbs []string
	switch command {
	case agent.PublishBuyRequest:
		if turn == "发" {
			return requestedConfirmation
		}
		verbs = []string{"发出", "发布", "发单", "发吧", "发给", "发一下", "帮我发", "直接发", "现在发", "要发", "别发", "不发", "并发", "就发", "能发", "可以发", "提交", "下单", "publish", "send"}
	case agent.SaveSellerProfile:
		if turn == "存" {
			return requestedConfirmation
		}
		verbs = []string{"保存", "存档", "存下", "存好", "存一下", "存吧", "提交", "生效", "上架", "save"}
	default:
		verbs = []string{"确认", "确定", "就按", "定了", "认可", "同意", "没问题", "confirm"}
	}
	intent := unclearConfirmation
	clauses := strings.FieldsFunc(turn, func(r rune) bool { return strings.ContainsRune("，,。；;！!\n", r) })
	for _, clause := range clauses {
		if !containsPhrase(clause, verbs...) {
			continue
		}
		switch {
		case containsPhrase(clause, "不要", "不用", "还不", "别", "暂不", "先不", "不发", "不存", "不保存", "不提交", "不确认", "don't", "do not"):
			intent = declinedConfirmation
		case containsPhrase(clause, "？", "?", "吗", "是否", "能否", "怎么", "如何", "能不能", "可不可以") || containsPhrase(clause, "能发", "可以发"):
			intent = askedAboutConfirmation
		case containsPhrase(clause, "如果", "等我"):
			intent = unclearConfirmation
		default:
			intent = requestedConfirmation
		}
	}
	return intent
}

func clarifyCommand(name string, intent confirmationIntent, editor buyrequest.Editor) (string, string) {
	if name == agent.PublishBuyRequest {
		if intent == declinedConfirmation {
			return "买单仍是草稿，你可以继续调整。", ""
		}
		if intent == askedAboutConfirmation {
			if editor.PublishCheck.RequiresLogin {
				return "需要先登录才能发出这张买单。", ""
			}
			if field := editor.PublishCheck.InvalidField; field != "" {
				return "这张买单还缺少发布条件。" + editFeedback(field), ""
			}
			return "这张买单已经可以发出。要按当前内容发出吗？", name
		}
		return "你想确认价格、候选时间，还是现在发出买单？", ""
	}
	if intent == askedAboutConfirmation {
		return "要保存当前的资料预览吗？", name
	}
	return "修改还在资料预览里。要保存时告诉我。", ""
}
