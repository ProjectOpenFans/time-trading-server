package negotiation

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestQuotedPrivate(t *testing.T) {
	private := `{"卖家亲口交代过的话":"一个小时常常刚进入状态就结束了，所以我更愿意接长一点的。最近在看一些老手工布料的资料。","其他":["约Suning Yang聊过一次"]}`
	public := `{"bio":"做过环保服装品牌，更愿意接长一点的单子"}`
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"整句照搬", "她觉得一个小时常常刚进入状态就结束了，想约长一点。", true},
		{"标点不同也算", "一个小时，常常刚进入状态，就结束了", true},
		{"自己的话", "一小时对她来说偏短，九十分钟更合适。", false},
		{"短的重合不算", "她最近在看资料，时间上周日更好。", false},
		{"名字不算字数", "约Suning Yang聊过一次的那种安排可以。", false},
	}
	for _, c := range cases {
		got := quotedPrivate(c.text, textOf(json.RawMessage(private)), textOf(json.RawMessage(public)))
		if (got != "") != c.want {
			t.Errorf("%s：得到 %q", c.name, got)
		}
	}
	if got := quotedPrivate("做过环保服装品牌更愿意接长一点的单子", "做过环保服装品牌更愿意接长一点的单子", textOf(json.RawMessage(public))); got != "" {
		t.Errorf("公开材料里有的不算：得到 %q", got)
	}
}

func TestQuotingPrivateWordsRerunsTheTurn(t *testing.T) {
	subject := streetPortrait()
	subject.BuyerPrivate = json.RawMessage(`{"下单对话":"我就想趁周末光线好的时候认真拍一次人像别的都无所谓"}`)
	quoting := `{"assessment":"开价","choice":"propose","message":"他说就想趁周末光线好的时候认真拍一次人像别的都无所谓。","contract":{"title":"周远带练街头人像","details":"带拍90分钟","duration_minutes":90,"hourly_rate_cents":60000,"start_at":"` + startAt + `","location_mode":"offline","location_address":"断桥"}}`
	var inputs []string
	calls := 0
	n := Negotiator{Run: func(_ context.Context, side Side, _ []json.RawMessage, input string) (BrokerReply, error) {
		calls++
		inputs = append(inputs, input)
		switch calls {
		case 1:
			return BrokerReply{Output: json.RawMessage(quoting)}, nil
		case 2:
			return BrokerReply{Output: json.RawMessage(proposeJSON(60000, startAt))}, nil
		default:
			return BrokerReply{Output: json.RawMessage(acceptJSON)}, nil
		}
	}}
	result, err := n.Negotiate(context.Background(), subject)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != Agreed || calls != 3 {
		t.Fatalf("outcome %s after %d calls", result.Outcome, calls)
	}
	if !strings.Contains(inputs[1], "照搬了客户私下说的原话") {
		t.Fatalf("重跑的输入里没有拒收原因：%s", inputs[1])
	}
	if got := result.Turns[0].Internal.Rejections; len(got) != 1 {
		t.Fatalf("rejections %v", got)
	}
}
