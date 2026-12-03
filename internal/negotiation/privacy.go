package negotiation

import (
	"encoding/json"
	"strings"
	"unicode"
)

const quotedHan = 12

func plain(text string) []rune {
	out := make([]rune, 0, len(text))
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, r)
		}
	}
	return out
}

func hanCount(text []rune) int {
	n := 0
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			n++
		}
	}
	return n
}

func collectText(value any, into *strings.Builder) {
	switch v := value.(type) {
	case string:
		into.WriteString(v)
		into.WriteByte('\n')
	case []any:
		for _, item := range v {
			collectText(item, into)
		}
	case map[string]any:
		for _, item := range v {
			collectText(item, into)
		}
	}
}

func textOf(raws ...json.RawMessage) string {
	var b strings.Builder
	for _, raw := range raws {
		var value any
		if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
			continue
		}
		collectText(value, &b)
	}
	return b.String()
}

func quotedPrivate(text, private, public string) string {
	said := plain(text)
	kept := string(plain(private))
	known := string(plain(public))
	for i := 0; i+quotedHan <= len(said); i++ {
		j := i + quotedHan
		if !strings.Contains(kept, string(said[i:j])) {
			continue
		}
		for j < len(said) && strings.Contains(kept, string(said[i:j+1])) {
			j++
		}
		if hanCount(said[i:j]) >= quotedHan && !strings.Contains(known, string(said[i:j])) {
			return string(said[i:j])
		}
	}
	return ""
}

func (c Contract) text() string {
	return c.Title + "\n" + c.Details + "\n" + c.LocationAddress
}

func (s *session) public() string {
	var b strings.Builder
	b.WriteString(textOf(s.subject.Request, s.subject.Buyer, s.subject.Seller))
	b.WriteString(s.subject.Angle)
	b.WriteByte('\n')
	for _, turn := range s.turns {
		b.WriteString(turn.Message)
		b.WriteByte('\n')
		if turn.Contract != nil {
			b.WriteString(turn.Contract.text())
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func (s *session) quoted(side Side, d decision) string {
	text := d.message
	if d.contract != nil {
		text += "\n" + d.contract.text()
	}
	return quotedPrivate(text, textOf(s.subject.private(side)), s.public())
}
