package conversation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"unicode/utf8"

	"time-trading-server/internal/agent"
	"time-trading-server/internal/booking"
)

type roomOutput struct {
	Reply          string               `json:"reply"`
	Changes        booking.DraftChanges `json:"changes,omitempty"`
	Action         string               `json:"action,omitempty"`
	OpenTimePicker bool                 `json:"open_time_picker,omitempty"`
	RequestedDate  string               `json:"requested_date,omitempty"`
	TotalPriceRule string               `json:"total_price_rule,omitempty"`
}

func roomOutputIssue(out roomOutput, facts map[string]any, message string) string {
	if strings.TrimSpace(out.Reply) == "" {
		return "给用户一句完整回复。"
	}
	if facts["event"] != "message" {
		if len(out.Changes) > 0 || out.Action != "" || out.OpenTimePicker || out.RequestedDate != "" {
			return "版本解读只输出 reply。"
		}
		if containsPhrase(out.Reply, "定下来了", "已成交", "成交了", "谈成了", "你已经同意", "你已经答应", "你答应过") {
			return "这一版刚提出。请用「谈出第几版」，让步主语是经纪人。"
		}
		limit := 150
		if facts["event"] == "new_version" {
			limit = 140
			if diff, ok := facts["compare_changes"].(map[string]any); ok && len(diff) >= 3 {
				limit = 170
			}
		} else if fmt.Sprint(facts["role"]) == "seller" {
			limit = 170
		}
		if utf8.RuneCountInString(out.Reply) > limit {
			return fmt.Sprintf("压缩到 %d 字以内。保留关键数字、每项实质变化和一个明确建议。只用一次对比，每句话最多 30 个字。", limit-20)
		}
	} else if facts["status"] == "waiting" && out.Action == "accept" {
		return "用户已接受这一版，现在等对方，回复里解释即可。"
	} else if roomIsDiscussion(message) && (len(out.Changes) > 0 || out.Action != "") {
		return "用户在问可行性。回答对方可能怎样回应或改价有什么代价，只输出 reply，草稿仍是原样。"
	} else if out.OpenTimePicker && fmt.Sprint(facts["role"]) == "seller" && namesSellerStart(message) && facts["status"] != "final" {
		return "这是卖家本人给出的明确开始时间。在原话和 today 上算出 start_at 和 end_at，时长沿用草稿，写入 changes。即使那天没有公开空档也可以提议。实际日程冲突由服务端核验。"
	} else if strings.Contains(message, "附件") && len(out.Changes) == 0 && out.Action == "" && utf8.RuneCountInString(out.Reply) > 80 {
		return "只回答用户这次问的附件操作，告诉用户在合同面板的附件栏办理，省去价格、谈判过程和签署建议。"
	} else if len(out.Changes) > 0 && utf8.RuneCountInString(out.Reply) > 90 {
		return "用两句话说明这次具体改动、其影响和草稿状态，共 85 字以内。"
	}
	if out.Action != "" && utf8.RuneCountInString(out.Reply) > 80 {
		return "办事回复一到两句，控制在 65 字以内。"
	}
	return ""
}

func runRoomTurn(ctx context.Context, runtime *agent.Runtime, actor int64, history []json.RawMessage, facts map[string]any, message string) (roomOutput, error) {
	input := maps.Clone(facts)
	if facts["event"] == "message" {
		if roomIsDiscussion(message) {
			input["turn_guidance"] = "这一轮是询问可行性或讨论条件，请给判断和理由。"
		} else if fmt.Sprint(facts["role"]) == "seller" && namesSellerStart(message) {
			input["turn_guidance"] = "卖家本人指定了日期和开始时间。公开空档只表示已经上架的时间，卖家可以提出新的时段，发版时才会开放。"
		}
	}
	var output roomOutput
	var issue string
	for attempt := 0; attempt < 3; attempt++ {
		snapshot, err := json.Marshal(input)
		if err != nil {
			return output, err
		}
		res, err := runtime.RunWithSnapshot(ctx, "booking-negotiation", agent.Actor{UserID: actor}, history, snapshot, message, nil)
		if err != nil {
			if !errors.Is(err, agent.ErrInvalidOutput) {
				return output, err
			}
			issue = "按输出契约重写，只给本轮需要的字段。"
			input["output_correction"] = issue
			continue
		}
		output = roomOutput{}
		if err = json.Unmarshal(res.Output.JSON, &output); err != nil {
			return output, err
		}
		if facts["event"] == "message" && facts["status"] == "final" && (output.Action != "" || len(output.Changes) > 0 || output.OpenTimePicker || output.RequestedDate != "") {
			return roomOutput{Reply: "这版合同已定稿，双方可以在合同面板查看付款金额和截止时间。"}, nil
		}
		if output.Action == "accept" && facts["event"] == "message" && facts["status"] == "pending_me" && len(output.Changes) == 0 && facts["counterparty_accepted"] == false {
			output.Reply = "好，这就接受这一版，接下来等对方回应。"
		}
		if output.Action == "send" && len(output.Changes) > 0 {
			draft, _ := facts["private_draft"].(map[string]any)
			changed := false
			for key, value := range output.Changes {
				existing, err := json.Marshal(draft[key])
				if err != nil || !bytes.Equal(existing, value) {
					changed = true
					break
				}
			}
			if !changed {
				output.Changes = nil
				output.TotalPriceRule = ""
			}
		}
		issue = roomOutputIssue(output, facts, message)
		if issue == "" {
			return output, nil
		}
		if attempt == 2 && facts["event"] == "message" && roomIsDiscussion(message) && (len(output.Changes) > 0 || output.Action != "") {
			if facts["counterparty_accepted"] == true {
				return roomOutput{Reply: "可以继续谈。对方已经接受当前条款，改了发新版后，需要对方再签一次。"}, nil
			}
			return roomOutput{Reply: "还可以继续谈，对方是否会接受要等明确回应。你的草稿保留原样。"}, nil
		}
		input["previous_answer"] = output
		input["output_correction"] = fmt.Sprintf("%s 上次回复为 %d 字。", issue, utf8.RuneCountInString(output.Reply))
	}
	return roomOutput{}, fmt.Errorf("%w: %s", agent.ErrInvalidOutput, issue)
}
