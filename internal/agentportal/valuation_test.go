package agentportal

import (
	"encoding/json"
	"testing"
	"time-trading-server/internal/agent"
	"time-trading-server/internal/discovery"
)

func TestValuationTrialDisplaysCalculatedPrice(t *testing.T) {
	scores := `{"level":3,"proof":1,"scarcity":1,"stakes":2,"skills":0,"brand":1,"reach":0,"charm":1,"city":-2}`
	person := trialValuation("hourly-valuation", `{"tags":["产品经理5年"]}`, json.RawMessage(`{"scores":`+scores+`,"explanation":"可请教产品工作。","tag_suggestions":[]}`))
	p, ok := person.(discovery.Valuation)
	if !ok || p.SuggestedHourlyRateCents != 49000 {
		t.Fatal(person)
	}
	req := `{"request":"约一位产品经理模拟面试","candidates":[{"user_id":7,"city":"上海","bio":"产品经理","tags":["产品经理5年"],"hourly_rate_cents":85000}]}`
	need := trialValuation("need-valuation", req, json.RawMessage(`{"scores":`+scores+`,"matches":[{"user_id":7,"fit":"full","basis":"identity"}]}`))
	n, ok := need.(agent.NeedQuote)
	if !ok || n.IndependentHourlyRateCents != 49000 || n.SuggestedHourlyRateCents != 85000 {
		t.Fatal(need)
	}
}
