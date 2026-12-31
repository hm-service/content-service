package auth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiromuraki.dev/content-service/internal/namespace"
)

const validConfig = `[
  {"token": "token-a", "namespaces": ["our-space"], "actions": ["read"]},
  {"token": "token-b", "namespaces": ["our-space", "catalog"], "actions": ["read", "put"]}
]`

func TestParseAndAuthenticate(t *testing.T) {
	store, err := Parse([]byte(validConfig))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	reader := store.Authenticate("token-a")
	if reader == nil || reader.ID != "a70bf5" {
		t.Fatalf("reader = %+v", reader)
	}
	if !reader.Allows(namespace.Name("our-space"), ActionRead) {
		t.Fatal("reader is missing configured actions")
	}
	if reader.Allows(namespace.Name("our-space"), ActionPut) || reader.Allows(namespace.Name("catalog"), ActionRead) {
		t.Fatal("reader was granted actions outside its configuration")
	}
	writer := store.Authenticate("token-b")
	if writer == nil || !writer.Allows(namespace.Name("our-space"), ActionPut) || !writer.Allows(namespace.Name("catalog"), ActionRead) {
		t.Fatalf("writer = %+v", writer)
	}
	if store.Authenticate("wrong") != nil || store.Authenticate("") != nil {
		t.Fatal("invalid token authenticated")
	}
}

func TestSingleTokenIDAndExactAuthentication(t *testing.T) {
	store, err := Parse([]byte(`[{"token":"token-no-id","namespaces":["alpha","beta"],"actions":["read","put"]}]`))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	token := store.Authenticate("token-no-id")
	if token == nil {
		t.Fatal("token without an id did not authenticate")
	}
	if token.ID != "b65c33" {
		t.Fatalf("unexpected ID %q", token.ID)
	}
	for _, ns := range []namespace.Name{"alpha", "beta"} {
		if !token.Allows(ns, ActionRead) || !token.Allows(ns, ActionPut) {
			t.Fatalf("token does not allow read/put in %s", ns)
		}
	}
	if token.Allows(namespace.Name("gamma"), ActionRead) {
		t.Fatal("token allows an action or namespace outside its configuration")
	}
	for _, presented := range []string{"TOKEN-NO-ID", " token-no-id", "token-no-id "} {
		if store.Authenticate(presented) != nil {
			t.Fatalf("Authenticate(%q) matched a non-exact token", presented)
		}
	}
}

func TestParseRejectsInvalidConfigs(t *testing.T) {
	cases := map[string]string{
		"empty":                 `[]`,
		"null":                  `null`,
		"object":                `{}`,
		"top-level scalar":      `"tokens"`,
		"malformed":             `[`,
		"trailing":              `[] []`,
		"unknown field":         `[{"token":"a","namespaces":["x"],"actions":["read"],"extra":1}]`,
		"entry wrong type":      `["token"]`,
		"entry null":            `[null]`,
		"empty token":           `[{"token":"","namespaces":["x"],"actions":["read"]}]`,
		"missing token":         `[{"namespaces":["x"],"actions":["read"]}]`,
		"token wrong type":      `[{"token":1,"namespaces":["x"],"actions":["read"]}]`,
		"whitespace token":      `[{"token":"a b","namespaces":["x"],"actions":["read"]}]`,
		"tab token":             `[{"token":"a\tb","namespaces":["x"],"actions":["read"]}]`,
		"newline token":         `[{"token":"a\nb","namespaces":["x"],"actions":["read"]}]`,
		"carriage return token": `[{"token":"a\rb","namespaces":["x"],"actions":["read"]}]`,
		"duplicate token":       `[{"token":"a","namespaces":["x"],"actions":["read"]},{"token":"a","namespaces":["y"],"actions":["read"]}]`,
		"explicit id":           `[{"id":"one","token":"a","namespaces":["x"],"actions":["read"]}]`,
		"removed delete action": `[{"token":"a","namespaces":["x"],"actions":["read","delete"]}]`,
		"empty namespaces":      `[{"token":"a","namespaces":[],"actions":["read"]}]`,
		"missing namespaces":    `[{"token":"a","actions":["read"]}]`,
		"namespaces wrong type": `[{"token":"a","namespaces":"x","actions":["read"]}]`,
		"namespaces null":       `[{"token":"a","namespaces":null,"actions":["read"]}]`,
		"namespace wrong type":  `[{"token":"a","namespaces":[1],"actions":["read"]}]`,
		"invalid namespace":     `[{"token":"a","namespaces":["Bad_Name"],"actions":["read"]}]`,
		"duplicate namespace":   `[{"token":"a","namespaces":["x","x"],"actions":["read"]}]`,
		"empty actions":         `[{"token":"a","namespaces":["x"],"actions":[]}]`,
		"missing actions":       `[{"token":"a","namespaces":["x"]}]`,
		"actions wrong type":    `[{"token":"a","namespaces":["x"],"actions":"read"}]`,
		"actions null":          `[{"token":"a","namespaces":["x"],"actions":null}]`,
		"unknown action":        `[{"token":"a","namespaces":["x"],"actions":["write"]}]`,
		"wrong-case action":     `[{"token":"a","namespaces":["x"],"actions":["Read"]}]`,
		"padded action":         `[{"token":"a","namespaces":["x"],"actions":[" read"]}]`,
		"duplicate action":      `[{"token":"a","namespaces":["x"],"actions":["read","read"]}]`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if store, err := Parse([]byte(raw)); err == nil {
				t.Fatalf("Parse accepted %s: %+v", name, store)
			}
		})
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(validConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Load(dir)
	if err != nil || store.Authenticate("token-a") == nil {
		t.Fatalf("Load = (%v, %v)", store, err)
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Fatal("Load accepted a missing config file")
	}
	if _, err := Load(""); err == nil || !strings.Contains(err.Error(), "data directory") {
		t.Fatalf("Load(empty) = %v", err)
	}
}

func TestShortestUniqueTokenIDs(t *testing.T) {
	// Synthetic digests share six and seven hex digits, respectively.
	for _, order := range [][]byte{{0x10, 0x11, 0x20}, {0x20, 0x11, 0x10}} {
		entries := make([]Token, len(order)+1)
		for i, b := range order {
			entries[i].digest[3] = b
		}
		entries[len(order)].digest[0] = 0xff
		assignIDs(entries)
		for i, want := range []string{"00000010", "00000011", "0000002", "ff0000"} {
			if got := entries[i].ID; got != want {
				t.Errorf("ID = %q, want %q", got, want)
			}
		}
	}
}

func TestIDsIndependentOfConfigOrder(t *testing.T) {
	// The six-digit minimum applies even when a single digit would suffice.
	want := map[string]string{"reader": "3d0941", "two": "3fc4cc", "multi": "4bd77c"}
	for _, order := range [][]string{{"reader", "two", "multi"}, {"multi", "two", "reader"}, {"two", "multi", "reader"}} {
		var config []wireToken
		for _, raw := range order {
			config = append(config, wireToken{Token: raw, Namespaces: []string{"album"}, Actions: []string{"read"}})
		}
		data, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		store, err := Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		for raw, id := range want {
			tok := store.Authenticate(raw)
			if tok == nil || tok.ID != id {
				t.Errorf("expected ID %q for %q in order %v", id, raw, order)
			}
			if store.Authenticate(id) != nil {
				t.Error("ID accepted as credential")
			}
		}
		// delta and multi both have an ID prefix of 4.
		if store.Authenticate("delta") != nil {
			t.Error("unconfigured token with matching first digit authenticated")
		}
	}
}
