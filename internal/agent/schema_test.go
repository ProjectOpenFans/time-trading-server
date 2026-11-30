package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestContractNamesAndInvalidSchemas(t *testing.T) {
	if name, err := GoName("get-api-id"); err != nil || name != "GetAPIID" {
		t.Fatal(name, err)
	}
	for _, schema := range []string{
		`{"type":"object","properties":{"foo_2":{"type":"string"},"foo2":{"type":"string"}}}`,
		`{"type":"object","required":["missing"]}`,
		`{"type":"object","properties":{"items":{"type":"array"}}}`,
		`{"type":"object","properties":{"size":{"type":"integer","minimum":9,"maximum":8}}}`,
		`{"type":"string","minItems":2}`,
		`{"type":"string","unexpected":true}`,
		`{"type":"string","minLength":null}`,
		`{"type":"object","properties":{"amount":{"type":"integer","minimum":"0"}}}`,
		`{"type":"object","properties":{"tag":{"type":"string"},"tag":{"type":"integer"}}}`,
	} {
		files := catalogFiles(t)
		changeConfig(t, files, sceneFile, map[string]any{"input": json.RawMessage(schema)})
		if _, err := LoadCatalogFromFS(files, NewRegistry(nil, nil)); err == nil {
			t.Errorf("accepted %s", schema)
		}
	}
	files := catalogFiles(t)
	for _, id := range []string{"agent-v2", "agent-v-2"} {
		config := *files[sceneFile]
		path := "scenes/" + id + "/agent.json"
		files[path] = &config
		changeConfig(t, files, path, map[string]any{"id": id})
		files["scenes/"+id+"/system.md"] = files[promptFile]
	}
	if _, err := LoadCatalogFromFS(files, NewRegistry(nil, nil)); err == nil || !strings.Contains(err.Error(), "AgentV2") {
		t.Fatal(err)
	}
}

func TestIntegerPrecision(t *testing.T) {
	schema := Schema{Type: "integer"}
	for raw, want := range map[string]string{"9007199254740993": "9007199254740993", "1.2e1": "12", "2.5": "", "9223372036854775808": "", "1e-100000000": "", "0e-100000000": "0"} {
		result, err := schema.normalize(json.RawMessage(raw), "value")
		if want == "" && err == nil || want != "" && (err != nil || string(result) != want) {
			t.Fatalf("%s: %s, %v", raw, result, err)
		}
	}
}
