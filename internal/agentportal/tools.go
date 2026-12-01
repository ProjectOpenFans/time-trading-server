package agentportal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"time-trading-server/internal/agent"
)

var toolNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`)

type field struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

type sample struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Result    json.RawMessage `json:"result"`
}

type fixtureFile struct {
	Samples []sample `json:"samples"`
}

type definition struct {
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type proposalFile struct {
	definition
	fixtureFile
}

type proposalInput struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Fields      []field `json:"fields"`
	fixtureFile
	Revision string `json:"revision,omitempty"`
}

func (in proposalInput) document() (toolDoc, error) {
	if !validProposalName(in.Name) || strings.TrimSpace(in.Description) == "" {
		return toolDoc{}, invalid("请使用有效的工具名称并填写描述")
	}
	parameters, err := makeSchema(in.Fields)
	if err != nil {
		return toolDoc{}, err
	}
	return toolDoc{Name: in.Name, Proposed: true, Fields: in.Fields, definition: definition{in.Description, parameters}, fixtureFile: in.fixtureFile, Revision: in.Revision}, nil
}

type toolDoc struct {
	Name string `json:"name"`
	definition
	Proposed bool    `json:"proposed"`
	Fields   []field `json:"fields,omitempty"`
	fixtureFile
	Revision string `json:"revision"`
}

type property struct {
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
}

type objectSchema struct {
	Type                 string              `json:"type"`
	Properties           map[string]property `json:"properties"`
	Required             []string            `json:"required,omitempty"`
	AdditionalProperties bool                `json:"additionalProperties"`
}

func scalar(kind string) bool {
	switch kind {
	case "string", "boolean", "integer", "number":
		return true
	}
	return false
}

func makeSchema(fields []field) (json.RawMessage, error) {
	schema := objectSchema{Type: "object", Properties: map[string]property{}}
	for _, f := range fields {
		if strings.TrimSpace(f.Name) == "" || !scalar(f.Type) {
			return nil, invalid("请填写字段名并选择有效的字段类型")
		}
		if _, ok := schema.Properties[f.Name]; ok {
			return nil, invalid("入参字段重复 " + f.Name)
		}
		schema.Properties[f.Name] = property{f.Type, f.Description}
		if f.Required {
			schema.Required = append(schema.Required, f.Name)
		}
	}
	return json.Marshal(schema)
}

func schemaFields(schema objectSchema) []field {
	var fields []field
	for name, p := range schema.Properties {
		fields = append(fields, field{Name: name, Type: p.Type, Description: p.Description, Required: slices.Contains(schema.Required, name)})
	}
	slices.SortFunc(fields, func(a, b field) int { return strings.Compare(a.Name, b.Name) })
	return fields
}

func fixturePath(name string) string  { return path.Join("portal/fixtures", name+".json") }
func proposalPath(name string) string { return path.Join("portal/proposed-tools", name+".json") }

func validProposalName(name string) bool {
	return toolNamePattern.MatchString(name) && name != "read_skill" && name != "get_self_profile"
}

func (w *workspace) loadTools(s *inventory) error {
	for name, params := range agent.NewRegistry(nil, time.Now).ToolParameters() {
		doc := toolDoc{Name: name, definition: definition{Description: s.runtime.Tools[name].Description, Parameters: params}, fixtureFile: fixtureFile{Samples: []sample{}}}
		data, err := w.readFile(fixturePath(name))
		if err == nil {
			if err = json.Unmarshal(data, &doc.fixtureFile); err != nil {
				return invalid(fixturePath(name) + " · " + err.Error())
			}
			doc.Revision = version(data)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		s.Tools = append(s.Tools, doc)
	}
	entries, err := w.entries("portal/proposed-tools")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		filename := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(filename, ".json") || strings.HasPrefix(filename, ".") {
			continue
		}
		name := strings.TrimSuffix(filename, ".json")
		if !validProposalName(name) {
			return invalid("提案工具名称无效 " + name)
		}
		if _, exists := s.tool(name); exists {
			return conflict("提案与正式工具重名 " + name)
		}
		data, err := w.readFile(proposalPath(name))
		if err != nil {
			return err
		}
		var stored proposalFile
		if err := json.Unmarshal(data, &stored); err != nil {
			return invalid(filename + " · " + err.Error())
		}
		var schema objectSchema
		if err := json.Unmarshal(stored.Parameters, &schema); err != nil || schema.Type != "object" {
			return invalid(filename + " 的入参 Schema 无效")
		}
		doc := toolDoc{Name: name, definition: stored.definition, fixtureFile: stored.fixtureFile, Fields: schemaFields(schema), Proposed: true, Revision: version(data)}
		s.Tools = append(s.Tools, doc)
	}
	slices.SortFunc(s.Tools, func(a, b toolDoc) int { return strings.Compare(a.Name, b.Name) })
	return nil
}

type sampleBank struct {
	schema   agent.Schema
	proposed bool
	groups   map[string][]sample
	chosen   map[string]sample
}

func normalizedNumber(raw string) (json.Number, bool, error) {
	mantissa, exp, _ := strings.Cut(strings.ToLower(raw), "e")
	var power big.Int
	if exp != "" {
		if _, ok := power.SetString(exp, 10); !ok {
			return "", false, agent.ErrInvalidToolArgs
		}
	}
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(mantissa, "-"), ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0", true, nil
	}
	significand := strings.TrimRight(digits, "0")
	power.Add(&power, big.NewInt(int64(len(digits)-len(significand)-len(fraction))))
	if strings.HasPrefix(mantissa, "-") {
		significand = "-" + significand
	}
	return json.Number(significand + "e" + power.String()), power.Sign() >= 0, nil
}

func (b *sampleBank) key(raw string) (string, error) {
	if !b.proposed {
		args, err := b.schema.NormalizeToolArguments(raw)
		return string(args), err
	}
	values, err := agent.ToolArguments(raw)
	if err != nil {
		return "", agent.ErrInvalidToolArgs
	}
	for _, required := range b.schema.Required {
		if _, ok := values[required]; !ok {
			return "", fmt.Errorf("%w · 缺少字段 %s", agent.ErrInvalidToolArgs, required)
		}
	}
	normalized := make(map[string]any, len(values))
	for name, data := range values {
		p, ok := b.schema.Properties[name]
		if !ok {
			return "", fmt.Errorf("%w · 未声明的字段 %s", agent.ErrInvalidToolArgs, name)
		}
		var v any
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&v); err != nil {
			return "", agent.ErrInvalidToolArgs
		}
		valid := false
		switch x := v.(type) {
		case string:
			valid = p.Type == "string"
		case bool:
			valid = p.Type == "boolean"
		case json.Number:
			n, integer, err := normalizedNumber(string(x))
			valid = err == nil && (p.Type == "number" || p.Type == "integer" && integer)
			v = n
		}
		if !valid {
			return "", fmt.Errorf("%w · 字段 %s 需要 %s", agent.ErrInvalidToolArgs, name, p.Type)
		}
		normalized[name] = v
	}
	key, err := json.Marshal(normalized)
	return string(key), err
}

func indexSamples(doc toolDoc) (*sampleBank, error) {
	b := &sampleBank{proposed: doc.Proposed, groups: map[string][]sample{}, chosen: map[string]sample{}}
	if err := json.Unmarshal(doc.Parameters, &b.schema); err != nil || b.schema.Type != "object" {
		return nil, invalid("工具参数需要对象 Schema")
	}
	names := map[string]bool{}
	for _, example := range doc.Samples {
		if strings.TrimSpace(example.Name) == "" || names[example.Name] {
			return nil, invalid("样例名称不能为空或重复")
		}
		names[example.Name] = true
		key, err := b.key(string(example.Arguments))
		if err != nil {
			return nil, invalid("样例 " + example.Name + " · " + err.Error())
		}
		if !json.Valid(example.Result) {
			return nil, invalid("样例 " + example.Name + " 需要合法的 JSON 返回值")
		}
		b.groups[key] = append(b.groups[key], example)
	}
	return b, nil
}

func (b *sampleBank) selectSamples(names []string) error {
	selected := map[string]bool{}
	for _, name := range names {
		selected[name] = true
	}
	for key, group := range b.groups {
		for _, example := range group {
			if !selected[example.Name] {
				continue
			}
			if _, ok := b.chosen[key]; ok {
				return invalid("同一组入参只能选择一条样例")
			}
			b.chosen[key] = example
			delete(selected, example.Name)
		}
		if len(group) == 1 {
			b.chosen[key] = group[0]
		}
		if _, ok := b.chosen[key]; !ok {
			options := make([]string, 0, len(group))
			for _, example := range group {
				options = append(options, example.Name)
			}
			slices.Sort(options)
			return invalid("请为相同入参选择样例：" + strings.Join(options, "、"))
		}
	}
	if len(selected) > 0 {
		return invalid("选中的样例已不存在")
	}
	return nil
}

func (b *sampleBank) lookup(raw string) (sample, error) {
	key, err := b.key(raw)
	if err != nil {
		return sample{}, err
	}
	example, ok := b.chosen[key]
	if !ok {
		return sample{}, &problem{422, "fixture_not_found", "参数有效，但没有匹配的工具样例"}
	}
	return example, nil
}

func (b *sampleBank) run(_ context.Context, _ agent.Actor, raw string) (json.RawMessage, error) {
	example, err := b.lookup(raw)
	return example.Result, err
}

func (w *workspace) saveTool(s *inventory, oldName string, doc toolDoc, create, proposed bool) error {
	old, exists := s.tool(oldName)
	if create && exists {
		return conflict("工具名称已存在")
	}
	if !create && (!exists || old.Proposed != proposed) {
		return absentResource("工具", doc.Revision)
	}
	if err := compareRevision(doc.Revision, old.Revision); err != nil {
		return err
	}
	var payload any = doc.fixtureFile
	target := fixturePath(oldName)
	if proposed {
		if _, ok := s.tool(doc.Name); ok && doc.Name != oldName {
			return conflict("工具名称已存在")
		}
		target = proposalPath(doc.Name)
		payload = proposalFile{doc.definition, doc.fixtureFile}
	} else {
		doc.Parameters = old.Parameters
	}
	if _, err := indexSamples(doc); err != nil {
		return err
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	rename := proposed && !create && doc.Name != oldName
	if old.Revision != "" {
		source := target
		if rename {
			source = proposalPath(oldName)
		}
		if err := w.checkRevision(doc.Revision, source); err != nil {
			return err
		}
	}
	if err = w.writeFile(target, append(data, '\n'), create || rename || old.Revision == ""); err != nil {
		return err
	}
	if rename {
		if err = w.root.Remove(proposalPath(oldName)); err != nil {
			if rollback := w.root.Remove(target); rollback != nil {
				return errors.Join(err, rollback)
			}
			return err
		}
	}
	return nil
}
