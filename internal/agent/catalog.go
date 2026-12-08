package agent

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"time-trading-server/internal/llm"
)

var sceneIDPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

type callLimit int

func (l *callLimit) UnmarshalJSON(raw []byte) error {
	var n int
	if err := json.Unmarshal(raw, &n); err != nil || n < 1 || n > 50 {
		return fmt.Errorf("call limit must be an integer in 1..50")
	}
	*l = callLimit(n)
	return nil
}

type limits struct {
	MaxLLMCalls  callLimit `json:"max_llm_calls"`
	MaxToolCalls callLimit `json:"max_tool_calls"`
}

type skillToolConfig struct {
	Description          string `json:"description"`
	IDDescription        string `json:"id_description"`
	AlreadyLoadedMessage string `json:"already_loaded_message"`
	SupersededNote       string `json:"superseded_note"`
}

type runtimeConfig struct {
	InfraPrompt string `json:"infra_prompt"`
	Tools       map[string]struct {
		Description string `json:"description"`
	} `json:"tools"`
	SkillTool skillToolConfig `json:"skill_tool"`
	Defaults  struct {
		Limits limits `json:"limits"`
	} `json:"defaults"`
}

func (cfg runtimeConfig) validate(reg *Registry) error {
	s := cfg.SkillTool
	for _, value := range []string{s.Description, s.IDDescription, s.AlreadyLoadedMessage, s.SupersededNote} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("all skill_tool messages are required")
		}
	}
	if cfg.Defaults.Limits.MaxLLMCalls == 0 || cfg.Defaults.Limits.MaxToolCalls == 0 {
		return fmt.Errorf("both default call limits are required")
	}
	for name, tool := range cfg.Tools {
		if _, ok := reg.tools[name]; !ok || name == readSkill || strings.TrimSpace(tool.Description) == "" {
			return fmt.Errorf("unknown, reserved or undescribed tool %q", name)
		}
	}
	for name := range reg.tools {
		if _, ok := cfg.Tools[name]; !ok {
			return fmt.Errorf("missing tool description for %q", name)
		}
	}
	return nil
}

type Definition struct {
	ID     string `json:"id"`
	Input  Schema `json:"input"`
	Output Schema `json:"output"`
}

type sceneConfig struct {
	Definition
	SystemPrompt  string                     `json:"system_prompt"`
	EditorHistory bool                       `json:"editor_history,omitempty"`
	SingleTurn    bool                       `json:"single_turn,omitempty"`
	Skills        []string                   `json:"skills"`
	Tools         []string                   `json:"tools"`
	Model         string                     `json:"model"`
	ModelParams   map[string]json.RawMessage `json:"model_params"`
	Limits        limits                     `json:"limits"`
}

type scene struct {
	config         sceneConfig
	system         json.RawMessage
	snapshotSystem json.RawMessage
	userRequiredBy string
	tools          []llm.Tool
	functions      map[string]Tool
	skills         map[string]skill
}

type Catalog struct {
	scenes    map[string]*scene
	skillTool skillToolConfig
}

func LoadCatalog(reg *Registry) (*Catalog, error) { return LoadCatalogFromFS(assets, reg) }

func (c *Catalog) IDs() []string { return slices.Sorted(maps.Keys(c.scenes)) }

func (c *Catalog) Definition(id string) (Definition, error) {
	s, ok := c.scenes[id]
	if !ok {
		return Definition{}, ErrSceneNotFound
	}
	data, err := json.Marshal(s.config.Definition)
	if err != nil {
		return Definition{}, err
	}
	var def Definition
	err = json.Unmarshal(data, &def)
	return def, err
}

func (c *Catalog) AllowsAnonymous(id string) bool {
	s, ok := c.scenes[id]
	return ok && s.userRequiredBy == ""
}

func (c *Catalog) IsSingleTurn(id string) bool {
	s, ok := c.scenes[id]
	return ok && s.config.SingleTurn
}

func (c *Catalog) SystemPrompt(id string) (string, error) {
	return c.turnPrompt(id, false)
}

func (c *Catalog) SnapshotSystemPrompt(id string) (string, error) {
	return c.turnPrompt(id, true)
}

func (s *scene) turnSystem(withSnapshot bool) json.RawMessage {
	if withSnapshot && s.snapshotSystem != nil {
		return s.snapshotSystem
	}
	return s.system
}

func (c *Catalog) turnPrompt(id string, withSnapshot bool) (string, error) {
	s, ok := c.scenes[id]
	if !ok {
		return "", ErrSceneNotFound
	}
	var message struct{ Content string }
	err := json.Unmarshal(s.turnSystem(withSnapshot), &message)
	return message.Content, err
}

func readText(fsys fs.FS, dir, name string) (string, error) {
	if !fs.ValidPath(name) || name == "." {
		return "", fmt.Errorf("%s: invalid resource path %q", dir, name)
	}
	file := path.Join(dir, name)
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("%s: invalid UTF-8", file)
	}
	return string(data), nil
}

func loadJSON(fsys fs.FS, file string, dst any) error {
	data, err := fs.ReadFile(fsys, file)
	if err != nil {
		return err
	}
	if !utf8.Valid(data) || !bytes.HasPrefix(bytes.TrimSpace(data), []byte("{")) {
		return fmt.Errorf("%s: expected a UTF-8 JSON object", file)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("%s: trailing data", file)
	}
	return nil
}

func LoadCatalogFromFS(fsys fs.FS, reg *Registry) (*Catalog, error) {
	if reg == nil {
		return nil, fmt.Errorf("missing agent registry")
	}
	var cfg runtimeConfig
	if err := loadJSON(fsys, "runtime.json", &cfg); err != nil {
		return nil, err
	}
	if err := cfg.validate(reg); err != nil {
		return nil, fmt.Errorf("runtime.json: %w", err)
	}
	source, err := readText(fsys, ".", cfg.InfraPrompt)
	if err != nil {
		return nil, err
	}
	infra, err := parseInfra(cfg.InfraPrompt, source)
	if err != nil {
		return nil, err
	}

	dirs, err := fs.ReadDir(fsys, "skills")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	skills := make(map[string]skill)
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		id := dir.Name()
		file := path.Join("skills", id, "SKILL.md")
		data, err := readText(fsys, ".", file)
		if err != nil {
			return nil, err
		}
		s, err := parseSkill(id, data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		skills[id] = s
	}
	dirs, err = fs.ReadDir(fsys, "scenes")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	catalog := &Catalog{scenes: make(map[string]*scene), skillTool: cfg.SkillTool}
	names := make(map[string]string)
	for _, dir := range dirs {
		if !dir.IsDir() {
			continue
		}
		id := dir.Name()
		s, err := loadScene(fsys, id, reg, cfg, infra, skills)
		if err != nil {
			return nil, fmt.Errorf("scenes/%s: %w", id, err)
		}
		name, err := GoName(id)
		if err != nil {
			return nil, fmt.Errorf("scenes/%s: %w", id, err)
		}
		if other, exists := names[name]; exists {
			return nil, fmt.Errorf("Agent %s 和 %s 会生成相同的 Go 方法 %s", other, id, name)
		}
		names[name] = id
		catalog.scenes[id] = s
	}
	return catalog, nil
}

func loadScene(fsys fs.FS, id string, reg *Registry, runtime runtimeConfig, infra []promptSection, skills map[string]skill) (*scene, error) {
	dir := path.Join("scenes", id)
	cfg := sceneConfig{Limits: runtime.Defaults.Limits}
	if err := loadJSON(fsys, path.Join(dir, "agent.json"), &cfg); err != nil {
		return nil, err
	}
	if cfg.ID != id || !sceneIDPattern.MatchString(id) {
		return nil, fmt.Errorf("invalid or mismatched scene ID %q", cfg.ID)
	}
	for _, entry := range []struct {
		name   string
		schema Schema
	}{{"input", cfg.Input}, {"output", cfg.Output}} {
		if err := entry.schema.checkRoot(entry.name); err != nil {
			return nil, fmt.Errorf("agent.json: %w", err)
		}
	}
	if strings.EqualFold(cfg.SystemPrompt, "agent.json") {
		return nil, fmt.Errorf("agent.json: 提示词文件与定义文件重名")
	}
	if err := llm.ValidateModel(cfg.Model); err != nil {
		return nil, err
	}
	if err := llm.ValidateExtraBody(cfg.ModelParams); err != nil {
		return nil, err
	}
	s := &scene{config: cfg, functions: make(map[string]Tool), skills: make(map[string]skill)}
	for _, name := range cfg.Tools {
		tool, ok := reg.tools[name]
		_, duplicate := s.functions[name]
		if !ok || duplicate || name == readSkill {
			return nil, fmt.Errorf("unknown, duplicate or reserved tool %q", name)
		}
		s.functions[name] = tool
		s.tools = append(s.tools, llm.Tool{Type: "function", Function: llm.Function{Name: name, Description: runtime.Tools[name].Description, Parameters: tool.Parameters}})
	}
	for _, id := range cfg.Skills {
		skill, ok := skills[id]
		_, duplicate := s.skills[id]
		if !ok || duplicate {
			return nil, fmt.Errorf("unknown or duplicate skill %q", id)
		}
		s.skills[id] = skill
	}
	if len(cfg.Skills) > 0 {
		s.tools = append(s.tools, llm.Tool{Type: "function", Function: SkillFunction(runtime.SkillTool.Description, runtime.SkillTool.IDDescription, cfg.Skills)})
	}
	source, err := readText(fsys, dir, cfg.SystemPrompt)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(source) == "" {
		return nil, fmt.Errorf("%s: empty system prompt", cfg.SystemPrompt)
	}
	prompt := normalizePrompt(source)
	if cfg.EditorHistory {
		if !slices.ContainsFunc(infra, func(section promptSection) bool { return section.name == "editor_history" }) {
			return nil, fmt.Errorf("editor_history requires an editor_history section in %s", runtime.InfraPrompt)
		}
		s.snapshotSystem, err = compileSystem(infra, prompt, cfg, skills)
		if err != nil {
			return nil, err
		}
	}
	cfg.EditorHistory = false
	s.system, err = compileSystem(infra, prompt, cfg, skills)
	if err != nil {
		return nil, err
	}
	for _, name := range cfg.Tools {
		if reg.tools[name].RequiresUser {
			s.userRequiredBy = name
			break
		}
	}
	return s, nil
}

func compileSystem(infra []promptSection, prompt string, cfg sceneConfig, skills map[string]skill) (json.RawMessage, error) {
	system, err := assemblePrompt(infra, prompt, cfg, skills)
	if err != nil {
		return nil, err
	}
	for _, part := range []struct {
		title  string
		schema Schema
	}{{"输入", cfg.Input}, {"输出", cfg.Output}} {
		if part.schema.Type == "object" || part.schema.Title != "" || part.schema.Description != "" || len(part.schema.Enum) > 0 || part.schema.MinLength != nil || part.schema.MaxLength != nil {
			data, err := json.Marshal(part.schema)
			if err != nil {
				return nil, err
			}
			system += "\n\n" + part.title + " JSON Schema\n" + string(data)
		}
	}
	return llm.NewSystemMessage(system), nil
}
