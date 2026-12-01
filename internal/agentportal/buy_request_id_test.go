package agentportal

import (
	"encoding/json"
	"errors"
	"testing"

	"time-trading-server/internal/agent"
)

func TestPublishedBuyRequestFixtureIntegerIDs(t *testing.T) {
	const tool = "get_published_buy_request"
	doc := toolDoc{
		Name: tool, definition: definition{Parameters: agent.NewRegistry(nil, nil).ToolParameters()[tool]},
		fixtureFile: fixtureFile{Samples: []sample{
			{"第一份", json.RawMessage(`{"id":1}`), json.RawMessage(`{}`)},
			{"大整数", json.RawMessage(`{"id":9223372036854775807}`), json.RawMessage(`{}`)},
		}},
	}
	bank, err := indexSamples(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := bank.selectSamples(nil); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]string{"1": "第一份", "1.0": "第一份", "1e0": "第一份", "9.223372036854775807e18": "大整数"} {
		got, err := bank.lookup(`{"id":` + raw + `}`)
		if err != nil || got.Name != want {
			t.Errorf("ID %s: got %q, %v", raw, got.Name, err)
		}
	}
	for _, raw := range []string{"0", "-1", "1.0000000000000000001", "9223372036854775808", `"1"`, "null"} {
		if _, err := bank.lookup(`{"id":` + raw + `}`); !errors.Is(err, agent.ErrInvalidToolArgs) {
			t.Errorf("ID %s: got %v, want invalid arguments", raw, err)
		}
	}
	doc.Samples[0].Arguments = json.RawMessage(`{"id":0}`)
	if _, err := indexSamples(doc); err == nil {
		t.Fatal("indexed a sample with an invalid ID")
	}
}
