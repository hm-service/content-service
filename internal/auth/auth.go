// Package auth loads API tokens and authorizes requests by namespace.
package auth

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"hiromuraki.dev/content-service/internal/namespace"
)

// Action is one operation a token may perform.
type Action string

const (
	ActionRead Action = "read"
	ActionPut  Action = "put"
)

// ParseAction returns the action for an exact lowercase name.
func ParseAction(raw string) (Action, bool) {
	switch Action(raw) {
	case ActionRead, ActionPut:
		return Action(raw), true
	default:
		return "", false
	}
}

// Token is one authenticated caller. The presented token is never retained;
// only its SHA-256 digest is kept.
type Token struct {
	ID         string
	namespaces map[namespace.Name]struct{}
	actions    map[Action]struct{}
	digest     [sha256.Size]byte
}

// Allows reports whether the token may request action for namespace ns.
func (t *Token) Allows(ns namespace.Name, action Action) bool {
	if _, ok := t.namespaces[ns]; !ok {
		return false
	}
	_, ok := t.actions[action]
	return ok
}

// Store is an immutable set of tokens loaded at startup.
type Store struct {
	entries []Token
}

type wireToken struct {
	Token      string   `json:"token"`
	Namespaces []string `json:"namespaces"`
	Actions    []string `json:"actions"`
}

// Load reads the token configuration from DATA_DIR/config.json.
func Load(dataDir string) (*Store, error) {
	if dataDir == "" {
		return nil, errors.New("data directory must not be empty")
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("read auth config: %w", err)
	}
	return Parse(data)
}

// Parse validates a JSON token configuration. Unknown fields and trailing
// values are rejected so typos cannot silently widen access.
func Parse(data []byte) (*Store, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var raw []wireToken
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse auth config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, errors.New("parse auth config: unexpected trailing content")
	}
	if len(raw) == 0 {
		return nil, errors.New("auth config must contain at least one token")
	}

	store := &Store{entries: make([]Token, 0, len(raw))}
	seenTokens := make(map[[sha256.Size]byte]struct{}, len(raw))
	for i, item := range raw {
		label := fmt.Sprintf("auth config entry %d", i)
		if item.Token == "" {
			return nil, fmt.Errorf("%s: token must not be empty", label)
		}
		if strings.ContainsFunc(item.Token, unicode.IsSpace) {
			return nil, fmt.Errorf("%s: token must not contain whitespace", label)
		}
		digest := sha256.Sum256([]byte(item.Token))
		if _, duplicate := seenTokens[digest]; duplicate {
			return nil, fmt.Errorf("%s: token is duplicated", label)
		}
		seenTokens[digest] = struct{}{}
		if len(item.Namespaces) == 0 {
			return nil, fmt.Errorf("%s: namespaces must not be empty", label)
		}
		namespaces := make(map[namespace.Name]struct{}, len(item.Namespaces))
		for _, rawName := range item.Namespaces {
			ns, ok := namespace.Parse(rawName)
			if !ok {
				return nil, fmt.Errorf("%s: invalid namespace %q", label, rawName)
			}
			if _, duplicate := namespaces[ns]; duplicate {
				return nil, fmt.Errorf("%s: namespace %q is duplicated", label, rawName)
			}
			namespaces[ns] = struct{}{}
		}
		if len(item.Actions) == 0 {
			return nil, fmt.Errorf("%s: actions must not be empty", label)
		}
		actions := make(map[Action]struct{}, len(item.Actions))
		for _, rawAction := range item.Actions {
			action, ok := ParseAction(rawAction)
			if !ok {
				return nil, fmt.Errorf("%s: invalid action %q", label, rawAction)
			}
			if _, duplicate := actions[action]; duplicate {
				return nil, fmt.Errorf("%s: action %q is duplicated", label, rawAction)
			}
			actions[action] = struct{}{}
		}
		store.entries = append(store.entries, Token{
			namespaces: namespaces,
			actions:    actions,
			digest:     digest,
		})
	}
	assignIDs(store.entries)
	return store, nil
}

const minTokenIDLength = 6

// In sorted order only adjacent digests can have the longest shared prefix.
// Parse already rejected duplicates, so each pair differs in at least one digit.
func assignIDs(entries []Token) {
	for i := range entries {
		entries[i].ID = hex.EncodeToString(entries[i].digest[:])
	}
	slices.SortFunc(entries, func(a, b Token) int { return strings.Compare(a.ID, b.ID) })
	previous := 0
	for i := range entries {
		current := entries[i].ID
		next := 0
		if i+1 < len(entries) {
			neighbor := entries[i+1].ID
			for current[next] == neighbor[next] {
				next++
			}
		}
		entries[i].ID = current[:max(minTokenIDLength, 1+max(previous, next))]
		previous = next
	}
}

// Authenticate returns the matching token, or nil. Every entry is compared;
// the loop does not exit early, so lookup time does not reveal the match index.
func (s *Store) Authenticate(presented string) *Token {
	if s == nil || presented == "" {
		return nil
	}
	digest := sha256.Sum256([]byte(presented))
	matched := -1
	for i := range s.entries {
		if subtle.ConstantTimeCompare(digest[:], s.entries[i].digest[:]) == 1 {
			matched = i
		}
	}
	if matched < 0 {
		return nil
	}
	return &s.entries[matched]
}
