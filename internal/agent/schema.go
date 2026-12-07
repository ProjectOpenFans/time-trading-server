package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

type Schema struct {
	Type                 string            `json:"type"`
	Title                string            `json:"title,omitempty"`
	Description          string            `json:"description,omitempty"`
	Enum                 []string          `json:"enum,omitempty"`
	Properties           map[string]Schema `json:"properties,omitempty"`
	Required             []string          `json:"required,omitempty"`
	AdditionalProperties *bool             `json:"additionalProperties,omitempty"`
	Items                *Schema           `json:"items,omitempty"`
	Minimum              *json.Number      `json:"minimum,omitempty"`
	Maximum              *json.Number      `json:"maximum,omitempty"`
	MinLength            *int              `json:"minLength,omitempty"`
	MaxLength            *int              `json:"maxLength,omitempty"`
	MinItems             *int              `json:"minItems,omitempty"`
	MaxItems             *int              `json:"maxItems,omitempty"`
}

var bindingNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*([_-][a-z0-9]+)*$`)

func (s *Schema) UnmarshalJSON(data []byte) error {
	fields, err := ToolArguments(string(data))
	if err != nil {
		return fmt.Errorf("Schema 需要字段名唯一的 JSON 对象")
	}
	for key, raw := range fields {
		if bytes.Equal(raw, []byte("null")) {
			return fmt.Errorf("Schema.%s 不能为 null", key)
		}
		switch key {
		case "properties":
			if _, err := ToolArguments(string(raw)); err != nil {
				return fmt.Errorf("Schema.properties 需要字段名唯一的 JSON 对象")
			}
		case "enum":
			var values []*string
			if raw[0] != '[' || json.Unmarshal(raw, &values) != nil || slices.Contains(values, nil) {
				return fmt.Errorf("Schema.enum 需要字符串数组")
			}
		case "minimum", "maximum":
			if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
				return fmt.Errorf("Schema.%s 需要 JSON 数值", key)
			}
		case "type", "title", "description", "required", "additionalProperties", "items", "minLength", "maxLength", "minItems", "maxItems":
		default:
			return fmt.Errorf("不支持的 Schema 属性 %q", key)
		}
	}
	type fieldsOnly Schema
	return json.Unmarshal(data, (*fieldsOnly)(s))
}

func GoName(name string) (string, error) {
	if !bindingNamePattern.MatchString(name) {
		return "", fmt.Errorf("名称 %q 需要以小写字母开头，使用字母、数字及分词符", name)
	}
	var result strings.Builder
	for _, part := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == '_' }) {
		switch part {
		case "id", "api", "url", "http", "https", "json", "llm", "ip", "sql", "xml", "uuid", "ui", "ai":
			result.WriteString(strings.ToUpper(part))
		default:
			result.WriteString(strings.ToUpper(part[:1]) + part[1:])
		}
	}
	return result.String(), nil
}

func (s Schema) checkRoot(path string) error {
	if s.Type != "string" && s.Type != "object" {
		return fmt.Errorf("%s 需要 string 或 object 类型", path)
	}
	if err := s.check(path); err != nil {
		return err
	}
	for _, value := range s.Enum {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s.enum: 顶层文本可选值不能为空或纯空白", path)
		}
	}
	return nil
}

func (s Schema) check(path string) error {
	if s.Type != "object" && (s.Properties != nil || s.Required != nil || s.AdditionalProperties != nil) ||
		s.Type != "array" && (s.Items != nil || s.MinItems != nil || s.MaxItems != nil) ||
		s.Type != "string" && (s.Enum != nil || s.MinLength != nil || s.MaxLength != nil) ||
		s.Type != "number" && s.Type != "integer" && (s.Minimum != nil || s.Maximum != nil) {
		return fmt.Errorf("%s: 字段约束与类型 %q 不匹配", path, s.Type)
	}
	switch s.Type {
	case "object":
		names := make(map[string]string)
		for _, key := range slices.Sorted(maps.Keys(s.Properties)) {
			name, err := GoName(key)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			if other, exists := names[name]; exists {
				return fmt.Errorf("%s: 字段 %s 和 %s 会生成相同的 Go 名 %s", path, other, key, name)
			}
			names[name] = key
			if err := s.Properties[key].check(path + "." + key); err != nil {
				return err
			}
		}
		for i, key := range s.Required {
			if _, exists := s.Properties[key]; !exists || slices.Contains(s.Required[:i], key) {
				return fmt.Errorf("%s.required: 未定义或重复的字段 %q", path, key)
			}
		}
	case "array":
		if s.Items == nil {
			return fmt.Errorf("%s.items: 需要指定列表元素类型", path)
		}
		if err := s.Items.check(path + "[]"); err != nil {
			return err
		}
		return checkLengths(path, s.MinItems, s.MaxItems)
	case "string":
		if err := checkLengths(path, s.MinLength, s.MaxLength); err != nil {
			return err
		}
		if s.Enum != nil {
			if len(s.Enum) == 0 {
				return fmt.Errorf("%s.enum: 至少需要一个可选值", path)
			}
			for i, item := range s.Enum {
				if slices.Contains(s.Enum[:i], item) {
					return fmt.Errorf("%s.enum: 重复的可选值 %q", path, item)
				}
				if err := withinLength(path+".enum", utf8.RuneCountInString(item), s.MinLength, s.MaxLength); err != nil {
					return err
				}
			}
		}
	case "integer", "number":
		for _, bound := range []*json.Number{s.Minimum, s.Maximum} {
			if bound != nil && decimal(*bound) == nil {
				return fmt.Errorf("%s: 数值范围无效", path)
			}
		}
		if s.Minimum != nil && s.Maximum != nil && decimal(*s.Minimum).Cmp(decimal(*s.Maximum)) > 0 {
			return fmt.Errorf("%s: 最小值大于最大值", path)
		}
	case "boolean":
	default:
		return fmt.Errorf("%s: 不支持类型 %q", path, s.Type)
	}
	return nil
}

func checkLengths(path string, min, max *int) error {
	if min != nil && *min < 0 || max != nil && *max < 0 || min != nil && max != nil && *min > *max {
		return fmt.Errorf("%s: 长度范围无效", path)
	}
	return nil
}

func decimal(n json.Number) *big.Rat {
	value, err := n.Float64()
	if err != nil {
		return nil
	}
	if value == 0 {
		mantissa, _, _ := strings.Cut(strings.ToLower(n.String()), "e")
		if strings.ContainsAny(mantissa, "123456789") {
			return nil
		}
		return new(big.Rat)
	}
	r, _ := new(big.Rat).SetString(n.String())
	return r
}

func (s Schema) normalize(raw json.RawMessage, path string) (json.RawMessage, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, fmt.Errorf("%s: 需要有效的 JSON", path)
	}
	return s.value(bytes.TrimSpace(raw), path)
}

func (s Schema) NormalizeToolArguments(raw string) (json.RawMessage, error) {
	args, err := s.normalize(json.RawMessage(raw), "arguments")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidToolArgs, err)
	}
	return args, nil
}

func (s Schema) value(raw json.RawMessage, path string) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	switch s.Type {
	case "object":
		fields, err := ToolArguments(string(raw))
		if err != nil {
			break
		}
		for _, name := range s.Required {
			if _, exists := fields[name]; !exists {
				return nil, fmt.Errorf("%s.%s: 缺少必填字段", path, name)
			}
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			prop, ok := s.Properties[key]
			if !ok {
				if s.AdditionalProperties != nil && !*s.AdditionalProperties {
					return nil, fmt.Errorf("%s.%s: 未声明的字段", path, key)
				}
				continue
			}
			fields[key], err = prop.value(fields[key], path+"."+key)
			if err != nil {
				return nil, err
			}
		}
		return json.Marshal(fields)
	case "array":
		var items []json.RawMessage
		if raw[0] != '[' || json.Unmarshal(raw, &items) != nil {
			break
		}
		if err := withinLength(path, len(items), s.MinItems, s.MaxItems); err != nil {
			return nil, err
		}
		for i, item := range items {
			value, err := s.Items.value(item, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			items[i] = value
		}
		return json.Marshal(items)
	case "string":
		var value string
		if raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
			break
		}
		return raw, s.checkString(path, value)
	case "boolean":
		if bytes.Equal(raw, []byte("true")) || bytes.Equal(raw, []byte("false")) {
			return raw, nil
		}
	case "integer", "number":
		if raw[0] != '-' && (raw[0] < '0' || raw[0] > '9') {
			break
		}
		n := decimal(json.Number(raw))
		if n == nil || s.Type == "integer" && (!n.IsInt() || !n.Num().IsInt64()) {
			break
		}
		if s.Minimum != nil && n.Cmp(decimal(*s.Minimum)) < 0 {
			return nil, fmt.Errorf("%s: 最小值为 %s", path, *s.Minimum)
		}
		if s.Maximum != nil && n.Cmp(decimal(*s.Maximum)) > 0 {
			return nil, fmt.Errorf("%s: 最大值为 %s", path, *s.Maximum)
		}
		if s.Type == "integer" {
			return json.RawMessage(n.Num().String()), nil
		}
		return raw, nil
	}
	return nil, fmt.Errorf("%s: 需要 %s 类型", path, s.Type)
}

func (s Schema) checkString(path, value string) error {
	if err := withinLength(path, utf8.RuneCountInString(value), s.MinLength, s.MaxLength); err != nil {
		return err
	}
	if len(s.Enum) > 0 && !slices.Contains(s.Enum, value) {
		return fmt.Errorf("%s: 值不在允许范围内", path)
	}
	return nil
}

func withinLength(path string, n int, min, max *int) error {
	if min != nil && n < *min {
		return fmt.Errorf("%s: 长度至少为 %d", path, *min)
	}
	if max != nil && n > *max {
		return fmt.Errorf("%s: 长度最多为 %d", path, *max)
	}
	return nil
}
