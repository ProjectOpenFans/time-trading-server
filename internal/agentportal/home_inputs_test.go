package agentportal

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"time-trading-server/internal/agent"
)

func TestHomeTrialInputExamplesMatchSceneContracts(t *testing.T) {
	p := openPortal(t, filepath.Join("..", "agent"), nil)
	var workspace inventory
	raw := api(t, p, "GET", "/api/workspace", nil, 200)
	if err := json.Unmarshal(raw, &workspace); err != nil {
		t.Fatal(err)
	}
	catalog, err := agent.LoadCatalog(agent.NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, scene := range []string{"buy-inspiration", "sell-inspiration", "listing-intake"} {
		def, err := catalog.Definition(scene)
		if err != nil || !catalog.AllowsAnonymous(scene) || !catalog.IsSingleTurn(scene) {
			t.Fatal(scene, err)
		}
		samples := workspace.InputExamples[scene]
		if len(samples) < 2 {
			t.Fatal("missing trial inputs", scene)
		}
		for _, sample := range samples {
			if _, err := def.Input.NormalizeToolArguments(string(sample.Input)); err != nil || sample.Title == "" {
				t.Fatal(scene, sample.Title, err)
			}
		}
	}
}
