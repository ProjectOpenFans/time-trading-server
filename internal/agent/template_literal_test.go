package agent

import (
	"strings"
	"testing"
)

func TestCatalogPreservesNestedJSONExamples(t *testing.T) {
	const example = `{"result":{"answer":"ok"}}`
	const literal = `{{literal}}`
	files := catalogFiles(t)
	files["infra.md"].Data = []byte(strings.Replace(testInfra, "JSON", "JSON "+example, 1))
	files[promptFile].Data = []byte(example + " " + literal + " " + example)
	changeConfig(t, files, sceneFile, map[string]any{"output": map[string]string{"type": "object"}})
	catalog, err := LoadCatalogFromFS(files, NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	prompt := contentOf(t, catalog.scenes[supportID].system)
	if !strings.Contains(prompt, "JSON "+example) || !strings.Contains(prompt, example+" "+literal+" "+example) {
		t.Fatalf("compiled prompt lost literal JSON or braces: %s", prompt)
	}
}
