package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const testInfra = "<!-- section: json_output -->\nJSON\n<!-- section: scene -->\n{{runtime:scene_prompt}}\n<!-- section: tools -->\nTOOLS\n<!-- section: skills -->\n{{runtime:available_skills}}\n<!-- section: guardrails -->\nGUARD"

func TestPromptSectionOrderAndActivation(t *testing.T) {
	sections, err := parseInfra("infra.md", testInfra)
	if err != nil {
		t.Fatal(err)
	}
	skills := map[string]skill{"b": {Name: "b", Description: "<one>&two", body: "PRIVATE"}, "a": {Name: "a", Description: "other", body: "SECRET"}}
	for _, tc := range []struct {
		tools, skills       []string
		format, start       string
		hasTools, hasSkills bool
	}{
		{nil, nil, "string", "SCENE", false, false}, {[]string{"clock"}, nil, "string", "SCENE", true, false},
		{nil, []string{"b", "a"}, "string", "SCENE", true, true}, {nil, nil, "object", "JSON\n\nSCENE", false, false},
	} {
		var cfg sceneConfig
		cfg.Tools, cfg.Skills, cfg.Output.Type = tc.tools, tc.skills, tc.format
		got, err := assemblePrompt(sections, "SCENE", cfg, skills)
		if err != nil || !strings.HasPrefix(got, tc.start+"\n\n") || !strings.HasSuffix(got, "\n\nGUARD") || strings.Contains(got, "TOOLS") != tc.hasTools || strings.Contains(got, "<available_skills>") != tc.hasSkills {
			t.Fatalf("prompt=%q err=%v", got, err)
		}
		if tc.hasSkills && (!strings.Contains(got, "&lt;one&gt;&amp;two") || strings.Index(got, "<name>b</name>") >= strings.Index(got, "<name>a</name>") || strings.Contains(got, "PRIVATE") || strings.Contains(got, "SECRET")) {
			t.Fatal(got)
		}
	}
}

func TestTemplateDiagnostics(t *testing.T) {
	for _, tc := range []struct{ old, new, line string }{
		{"JSON", "{{runtime:scene_prompt}}", "2"}, {"{{runtime:scene_prompt}}", "x", "3"}, {"{{runtime:available_skills}}", "x", "7"},
		{"{{runtime:scene_prompt}}", "{{runtime:scene_prompt}}\n{{runtime:scene_prompt}}", "5"},
		{"TOOLS", "{{ctx:get_self_profile}}", "6"}, {"JSON", "{{", "2"}, {"JSON", "{{if x}}", "2"},
		{"JSON", "{{.User}}", "2"}, {"JSON", `{{ctx "a"}}`, "2"}, {"JSON", "{{range:items}}", "2"},
		{"<!-- section: guardrails -->", "<!-- section: unknown -->", "9"},
		{"<!-- section: guardrails -->", "<!-- section: tools -->", "9"},
		{"<!-- section: guardrails -->\nGUARD", "last", "9"},
		{"<!-- section: json_output -->", "outside\n<!-- section: json_output -->", "1"},
	} {
		source := strings.Replace(testInfra, tc.old, tc.new, 1)
		_, err := parseInfra("infra.md", source)
		if err == nil || !strings.Contains(err.Error(), "infra.md:"+tc.line+":") {
			t.Errorf("%q: %v (want line %s)", tc.new, err, tc.line)
		}
	}
	reg := NewRegistry(nil, nil)
	reg.providers["another"] = func(context.Context, Actor) (json.RawMessage, string, error) { panic("preload during catalog load") }
	prompt, preloads, err := compileScenePrompt(promptFile, "{{ctx:another}}\n{{ctx:get_self_profile}} {{ctx:another}}", reg)
	if err != nil || !slices.Equal(preloads, []string{"another", "get_self_profile"}) || prompt != "preloaded_context.another\npreloaded_context.get_self_profile preloaded_context.another" {
		t.Fatalf("%q %v %v", prompt, preloads, err)
	}
	for _, value := range []string{"{{ctx:unknown}}", "{{runtime:scene_prompt}}", "{{ctx:a | x}}", "{{ctx:GET}}", "{{.User}}", "{{ctx:get_self_profile", "{{if .User}}"} {
		_, _, err := compileScenePrompt(promptFile, "first\nsecond\n"+value, reg)
		if err == nil || !strings.Contains(err.Error(), promptFile+":3:") {
			t.Errorf("%s: %v", value, err)
		}
	}
}
