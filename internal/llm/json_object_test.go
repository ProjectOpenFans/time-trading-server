package llm

import "testing"

func TestJSONObjectWhitespaceAndEncoding(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{" \r\n{\"message\":\"你好\u00a0\"}\t", true},
		{"\u00a0{}", false},
		{"{}\u3000", false},
		{"{\"message\":\"\xff\"}", false},
	} {
		if got := ValidJSONObject([]byte(tc.raw)); got != tc.valid {
			t.Errorf("ValidJSONObject(%q) = %t, want %t", tc.raw, got, tc.valid)
		}
	}
}
