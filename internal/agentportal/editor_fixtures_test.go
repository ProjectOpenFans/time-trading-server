package agentportal

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"time-trading-server/internal/agent"
)

func TestEditorToolFixturesMatchRuntimeSchemas(t *testing.T) {
	params := agent.NewRegistry(nil, time.Now).ToolParameters()
	for _, name := range []string{"get_target_seller", "preview_buy_pricing", "get_my_availability"} {
		raw, err := os.ReadFile(filepath.Join("../agent", fixturePath(name)))
		if err != nil {
			t.Fatal(err)
		}
		doc := toolDoc{Name: name, definition: definition{Parameters: params[name]}}
		if err := json.Unmarshal(raw, &doc.fixtureFile); err != nil || len(doc.Samples) < 2 {
			t.Fatal(name, err)
		}
		for _, example := range doc.Samples {
			bank, err := indexSamples(doc)
			if err != nil {
				t.Fatal(name, err)
			}
			if err := bank.selectSamples([]string{example.Name}); err != nil {
				t.Fatal(example.Name, err)
			}
			match, err := bank.lookup(string(example.Arguments))
			if err != nil || match.Name != example.Name {
				t.Fatal(example, err)
			}
		}
	}
}

func TestSelfProfileFixturesMatchRuntimeSchema(t *testing.T) {
	const name = "get_self_profile"
	params := agent.NewRegistry(nil, time.Now).ToolParameters()
	raw, err := os.ReadFile(filepath.Join("../agent", fixturePath(name)))
	if err != nil {
		t.Fatal(err)
	}
	doc := toolDoc{Name: name, definition: definition{Parameters: params[name]}}
	if err := json.Unmarshal(raw, &doc.fixtureFile); err != nil || len(doc.Samples) < 2 {
		t.Fatal(name, err)
	}
	for _, example := range doc.Samples {
		bank, err := indexSamples(doc)
		if err != nil {
			t.Fatal(name, err)
		}
		if err := bank.selectSamples([]string{example.Name}); err != nil {
			t.Fatal(example.Name, err)
		}
		match, err := bank.lookup(string(example.Arguments))
		if err != nil || match.Name != example.Name {
			t.Fatal(example, err)
		}
	}
}
