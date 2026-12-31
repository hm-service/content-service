package namespace

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	valid := []string{"a", "0", "our-space", "a1-b2", "a-b-c", "x" + strings.Repeat("y", 62)}
	for _, raw := range valid {
		got, ok := Parse(raw)
		if !ok || got.String() != raw {
			t.Errorf("Parse(%q) = (%q, %v), want valid", raw, got, ok)
		}
	}
	invalid := []string{
		"", "-a", "a-", "-", "A", "a_b", "a.b", "a/b", "a\\b", "a b", "中文",
		"a\nb", "a--\n", strings.Repeat("x", 64),
	}
	for _, raw := range invalid {
		if got, ok := Parse(raw); ok {
			t.Errorf("Parse(%q) = %q, want invalid", raw, got)
		}
	}
}
