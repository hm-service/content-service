package auth

import "testing"

func TestParseRejectsUnicodeWhitespaceInToken(t *testing.T) {
	for _, escaped := range []string{`\u00a0`, `\u2003`, `\u3000`} {
		raw := `[{"token":"abc` + escaped + `def","namespaces":["x"],"actions":["read"]}]`
		if store, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("Parse accepted token containing %s: %+v", escaped, store)
		}
	}
}
