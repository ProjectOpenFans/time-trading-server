package agent

import (
	"bytes"
	"strings"
	"testing"
)

func TestCatalogRejectsEmptyInfraSectionBodies(t *testing.T) {
	for _, tc := range []struct {
		body     string
		location string
	}{
		{"GUARD", "infra.md:9:"},
		{"TOOLS", "infra.md:5:"},
		{"JSON", "infra.md:1:"},
	} {
		t.Run(tc.body, func(t *testing.T) {
			files := catalogFiles(t)
			files["infra.md"].Data = []byte(strings.Replace(testInfra, tc.body, " \t", 1))
			changeConfig(t, files, sceneFile, map[string]any{"tools": []string{}, "skills": []string{}})
			_, err := LoadCatalogFromFS(files, NewRegistry(nil, nil))
			if err == nil || !strings.Contains(err.Error(), tc.location) {
				t.Fatalf("empty block: got %v, want error at %s", err, tc.location)
			}
		})
	}
}

func TestInfraMarkerWhitespace(t *testing.T) {
	for _, marker := range []string{
		"<!--  section: foo bar -->",
		"<!--section: -->",
		"<!--\tsection tools -->",
		"text <!--section: tools-->",
		"<!--  section: tools --> extra",
	} {
		_, err := parseInfra("infra.md", testInfra+"\n"+marker)
		if err == nil || !strings.Contains(err.Error(), "infra.md:11:") {
			t.Errorf("malformed marker %q: %v", marker, err)
		}
	}
	const comment = "<!-- sectional note -->"
	source := strings.Replace(testInfra, "<!-- section: guardrails -->", "<!--section: guardrails-->", 1)
	sections, err := parseInfra("infra.md", source+"\n"+comment)
	if err != nil {
		t.Fatal(err)
	}
	last := sections[len(sections)-1]
	if last.name != "guardrails" || last.text != "GUARD\n"+comment {
		t.Fatalf("last section: %+v", last)
	}
}

func TestCatalogMarkdownLineEndings(t *testing.T) {
	files := catalogFiles(t)
	files["infra.md"].Data = []byte(strings.Replace(testInfra, "GUARD", "first guard\nsecond guard", 1))
	files[promptFile].Data = []byte("first line\n\nsecond line")
	reg := NewRegistry(nil, nil)
	lf, err := LoadCatalogFromFS(files, reg)
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range files {
		if strings.HasSuffix(name, ".md") {
			file.Data = bytes.ReplaceAll(file.Data, []byte("\n"), []byte("\r\n"))
		}
	}
	crlf, err := LoadCatalogFromFS(files, reg)
	if err != nil {
		t.Fatal(err)
	}
	a, b := lf.scenes[supportID], crlf.scenes[supportID]
	if !bytes.Equal(a.system, b.system) || a.skills[policyID].body != b.skills[policyID].body {
		t.Fatal("line endings changed the system message or skill body")
	}
	files["infra.md"].Data = []byte(strings.ReplaceAll(strings.Replace(testInfra, "GUARD", "first guard\n{{runtime:unknown}}", 1), "\n", "\r\n"))
	_, err = LoadCatalogFromFS(files, reg)
	if err == nil || !strings.Contains(err.Error(), "infra.md:11:") {
		t.Fatalf("CRLF template diagnostic: %v", err)
	}
}

func TestSceneModelOverride(t *testing.T) {
	for _, model := range []string{"", "model-v1", " \t\u3000"} {
		files := catalogFiles(t)
		changeConfig(t, files, sceneFile, map[string]any{"model": model})
		catalog, err := LoadCatalogFromFS(files, NewRegistry(nil, nil))
		if model != "" && strings.TrimSpace(model) == "" {
			if err == nil || !strings.Contains(err.Error(), "model") {
				t.Errorf("accepted blank scene model or missing diagnostic: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if got := catalog.scenes[supportID].config.Model; got != model {
			t.Errorf("model = %q, want %q", got, model)
		}
	}
}
