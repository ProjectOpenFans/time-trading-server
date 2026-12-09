package agent

import (
	"encoding/json"
	"slices"
	"testing"
	"testing/fstest"
)

const (
	supportID  = "platform-support"
	policyID   = "platform-policy-guide"
	sceneFile  = "scenes/platform-support/agent.json"
	promptFile = "scenes/platform-support/system.md"
	skillFile  = "skills/platform-policy-guide/SKILL.md"
)

func catalogFiles(t *testing.T) fstest.MapFS {
	t.Helper()
	return fstest.MapFS{
		"runtime.json": {Data: []byte(`{
			"infra_prompt":"infra.md","tools":{"get_current_time":{"description":"clock"},"get_self_profile":{"description":"own profile"},"get_published_buy_request":{"description":"buyer materials"},
            "get_target_seller":{"description":"selected seller"},"preview_buy_pricing":{"description":"price preview"},"get_my_availability":{"description":"own calendar"},"publish_buy_request":{"description":"submit this draft"},"save_seller_profile":{"description":"save this preview"}},
			"skill_tool":{"description":"read","id_description":"id","already_loaded_message":"loaded","superseded_note":"latest"},
			"defaults":{"limits":{"max_llm_calls":10,"max_tool_calls":10}}}`)},
		"infra.md": {Data: []byte(testInfra)},
		sceneFile:  {Data: []byte(`{"id":"platform-support","system_prompt":"system.md","skills":["platform-policy-guide"],"tools":["get_current_time"],"input":{"type":"string"},"output":{"type":"string"}}`)},
		promptFile: {Data: []byte("Test scene")},
		skillFile:  {Data: []byte("---\nname: platform-policy-guide\ndescription: test policy\n---\n\nFirst rule.\n\nSecond rule.\n")},
	}
}

func changeConfig(t *testing.T, files fstest.MapFS, path string, changes map[string]any) {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(files[path].Data, &cfg); err != nil {
		t.Fatal(err)
	}
	for k, v := range changes {
		cfg[k] = v
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	files[path] = &fstest.MapFile{Data: data}
}

func TestSceneCatalog(t *testing.T) {
	catalog, err := LoadCatalogFromFS(catalogFiles(t), NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	s := catalog.scenes[supportID]
	if s == nil || s.config.Output.Type != "string" || s.config.Limits != (limits{10, 10}) || len(s.tools) != 2 {
		t.Fatalf("scene = %+v", s)
	}
	if s.tools[0].Function.Name != "get_current_time" || s.tools[1].Function.Name != readSkill {
		t.Fatal(s.tools)
	}
	var schema struct {
		Properties map[string]struct {
			Description string
			Enum        []string
		}
		Required             []string
		AdditionalProperties bool
	}
	if err := json.Unmarshal(s.tools[1].Function.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	if schema.Properties["id"].Description != catalog.skillTool.IDDescription || !slices.Equal(schema.Properties["id"].Enum, []string{policyID}) || !slices.Equal(schema.Required, []string{"id"}) || schema.AdditionalProperties {
		t.Fatal(schema)
	}
	if text := s.skills[policyID].body; text != "First rule.\n\nSecond rule." {
		t.Fatal(text)
	}
}

func TestEmbeddedCatalogLoads(t *testing.T) {
	if _, err := LoadCatalog(NewRegistry(nil, nil)); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogRejectsInvalidConfig(t *testing.T) {
	reg := NewRegistry(nil, nil)
	for _, tc := range []struct {
		file, key string
		value     any
	}{
		{"runtime.json", "unused", true}, {"runtime.json", "infra_prompt", "missing"}, {"runtime.json", "infra_prompt", "../infra.md"},
		{"runtime.json", "skill_tool", map[string]string{"description": " "}},
		{"runtime.json", "tools", nil}, {"runtime.json", "tools", map[string]any{"get_current_time": map[string]any{"description": " "}}},
		{"runtime.json", "tools", map[string]any{"get_current_time": map[string]string{"description": "ok"}, "other": map[string]string{"description": "extra"}}},
		{"runtime.json", "tools", map[string]any{"get_current_time": map[string]string{"description": "ok"}, "read_skill": map[string]string{"description": "reserved"}}},
		{"runtime.json", "defaults", map[string]any{"limits": map[string]int{"max_llm_calls": 51, "max_tool_calls": 3}}},
		{"runtime.json", "defaults", map[string]any{"limits": map[string]int{"max_llm_calls": 0, "max_tool_calls": 3}}},
		{"runtime.json", "defaults", map[string]any{"limits": map[string]int{"max_llm_calls": 3}}},
		{sceneFile, "unknown", true}, {sceneFile, "id", "other"}, {sceneFile, "system_prompt", "../platform-support/system.md"},
		{sceneFile, "system_prompt", "/system.md"}, {sceneFile, "system_prompt", "sub/../system.md"}, {sceneFile, "system_prompt", "."},
		{sceneFile, "skills", []string{"missing"}}, {sceneFile, "skills", []string{policyID, policyID}},
		{sceneFile, "tools", []string{readSkill}}, {sceneFile, "tools", []string{"missing"}}, {sceneFile, "tools", []string{"get_current_time", "get_current_time"}},
		{sceneFile, "output", map[string]string{"type": "xml"}}, {sceneFile, "output", nil}, {sceneFile, "model_params", map[string]any{"stream": true}},
		{sceneFile, "limits", map[string]int{"max_tool_calls": 0}}, {sceneFile, "limits", map[string]int{"max_llm_calls": -1}},
		{sceneFile, "limits", map[string]any{"max_tool_calls": nil}},
	} {
		t.Run(tc.file+"/"+tc.key, func(t *testing.T) {
			files := catalogFiles(t)
			changeConfig(t, files, tc.file, map[string]any{tc.key: tc.value})
			if _, err := LoadCatalogFromFS(files, reg); err == nil {
				t.Fatalf("accepted %s = %#v", tc.key, tc.value)
			}
		})
	}
	for _, key := range []string{"description", "id_description", "already_loaded_message", "superseded_note"} {
		files := catalogFiles(t)
		doc := map[string]string{"description": "a", "id_description": "b", "already_loaded_message": "c", "superseded_note": "d"}
		doc[key] = " "
		changeConfig(t, files, "runtime.json", map[string]any{"skill_tool": doc})
		if _, err := LoadCatalogFromFS(files, reg); err == nil {
			t.Errorf("accepted blank %s", key)
		}
	}
	for _, file := range []string{"runtime.json", "infra.md", sceneFile, promptFile, skillFile} {
		files := catalogFiles(t)
		delete(files, file)
		if _, err := LoadCatalogFromFS(files, reg); err == nil {
			t.Errorf("accepted missing %s", file)
		}
	}
	for _, file := range []string{"runtime.json", sceneFile} {
		for _, data := range []string{"null", "[]", string(catalogFiles(t)[file].Data) + "{}"} {
			files := catalogFiles(t)
			files[file].Data = []byte(data)
			if _, err := LoadCatalogFromFS(files, reg); err == nil {
				t.Errorf("accepted malformed %s", file)
			}
		}
	}
	files := catalogFiles(t)
	files["skills/unused/SKILL.md"] = &fstest.MapFile{Data: []byte("bad unused skill")}
	if _, err := LoadCatalogFromFS(files, reg); err == nil {
		t.Error("accepted invalid unreferenced skill")
	}
	files = catalogFiles(t)
	files["scenes/platform-support/sub/file.md"] = &fstest.MapFile{}
	changeConfig(t, files, sceneFile, map[string]any{"system_prompt": "sub"})
	if _, err := LoadCatalogFromFS(files, reg); err == nil {
		t.Error("used a directory as a system prompt")
	}
	files = catalogFiles(t)
	files["scenes/Bad_ID/agent.json"] = files[sceneFile]
	changeConfig(t, files, "scenes/Bad_ID/agent.json", map[string]any{"id": "Bad_ID"})
	files["scenes/Bad_ID/system.md"] = files[promptFile]
	if _, err := LoadCatalogFromFS(files, reg); err == nil {
		t.Error("accepted invalid scene slug")
	}
}

func TestSkillFreeCatalogAndPartialLimits(t *testing.T) {
	files := catalogFiles(t)
	delete(files, skillFile)
	changeConfig(t, files, sceneFile, map[string]any{
		"skills": []string{}, "tools": []string{}, "limits": map[string]int{"max_llm_calls": 1},
	})
	catalog, err := LoadCatalogFromFS(files, NewRegistry(nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	s := catalog.scenes[supportID]
	if len(s.tools) != 0 || s.config.Limits != (limits{1, 10}) {
		t.Fatalf("tools %v, limits %+v", s.tools, s.config.Limits)
	}
}

func TestSkillFrontmatter(t *testing.T) {
	for _, source := range []string{"body", "---\nname: test", "---\nname: test\ndescription: ok\nextra: true\n---\nbody", "---\nname: other\ndescription: ok\n---\nbody", "---\nname: test\ndescription: ''\n---\nbody", "---\nname: test\ndescription: ok\n---\n  "} {
		if _, err := parseSkill("test", source); err == nil {
			t.Errorf("accepted %q", source)
		}
	}
	s, err := parseSkill("test", "---\r\nname: test\r\ndescription: >-\r\n  one\r\n  two\r\n---\r\nbody\r\n---\r\nstill body")
	if err != nil || s.Description != "one two" || s.body != "body\n---\nstill body" {
		t.Fatalf("%+v, %v", s, err)
	}
}
