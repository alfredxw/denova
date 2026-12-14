package teller

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"denova/internal/interactive/modulelib"
	"denova/internal/presetlayout"
	"denova/internal/style"
)

const tellerVersion = 10

var ErrRevisionConflict = errors.New("narrative style changed elsewhere; reload before saving")

type Library struct{ *modulelib.Library[Definition] }

type Definition struct {
	Version           int           `json:"version"`
	ID                string        `json:"id"`
	Name              string        `json:"name"`
	Description       string        `json:"description"`
	StyleRefs         []string      `json:"style_refs,omitempty"`
	StyleRules        []StyleRule   `json:"style_rules,omitempty"`
	ContextPolicy     ContextPolicy `json:"context_policy"`
	Slots             []PromptSlot  `json:"slots"`
	Path              string        `json:"path,omitempty"`
	Custom            bool          `json:"custom"`
	BuiltinOverridden bool          `json:"builtin_overridden,omitempty"`
	Invalid           bool          `json:"invalid,omitempty"`
	Error             string        `json:"error,omitempty"`
	CreatedAt         string        `json:"created_at,omitempty"`
	UpdatedAt         string        `json:"updated_at,omitempty"`
	Revision          string        `json:"revision,omitempty"`
}

type ContextPolicy struct {
	Creator      string `json:"creator"`
	Lore         string `json:"lore"`
	RuntimeState string `json:"runtime_state"`
}

type PromptSlot struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Target  string `json:"target"`
	Enabled bool   `json:"enabled"`
	Content string `json:"content"`
}

// StyleRule maps a scene description to shared writing style references.
type StyleRule struct {
	Scene         string   `json:"scene"`
	StyleRefs     []string `json:"style_refs,omitempty"`
	StyleContents []string `json:"style_contents,omitempty"`
}

func NewLibrary(novaDir string) *Library {
	return &Library{
		Library: modulelib.New(modulelib.Spec[Definition]{
			Dir:                 presetlayout.NarrativeStyles(novaDir),
			TypeLabel:           "narrative style",
			RevisionConflictErr: ErrRevisionConflict,
			Builtins:            builtinTellerList,
			ValidateID:          validateTellerID,
			NewID:               func(Definition) string { return fmt.Sprintf("teller-%d", time.Now().UTC().UnixNano()) },
			Normalize:           Normalize,
			Validate:            validateTeller,
			KeepBuiltin: func(current, _ Definition, rawVersion int, _ func() bool) bool {
				return current.BuiltinOverridden || (current.Version == tellerVersion && rawVersion == tellerVersion)
			},
			Less: func(a, b Definition, _ map[string]int) bool {
				if (a.ID == "rhythm") != (b.ID == "rhythm") {
					return a.ID == "rhythm"
				}
				if a.Custom != b.Custom {
					return !a.Custom
				}
				return a.ID < b.ID
			},
		}),
	}
}

// PreparePortable validates a native narrative preset without saving it, so a
// host can assign a content digest after native normalization has completed.
func PreparePortable(value Definition) (Definition, error) {
	value = Normalize(value)
	return value, validateTeller(value)
}

func builtinTellerList() []Definition {
	list := make([]Definition, 0, len(builtinTellers))
	for _, d := range builtinTellers {
		list = append(list, d)
	}
	sort.Slice(list, func(i, j int) bool {
		if (list[i].ID == "rhythm") != (list[j].ID == "rhythm") {
			return list[i].ID == "rhythm"
		}
		return list[i].ID < list[j].ID
	})
	return list
}

func (t Definition) PromptForTargets(targets ...string) string {
	allowed := make(map[string]bool, len(targets))
	for _, target := range targets {
		allowed[target] = true
	}
	var sb strings.Builder
	for _, slot := range t.Slots {
		if !slot.Enabled || !allowed[slot.Target] || strings.TrimSpace(slot.Content) == "" {
			continue
		}
		fmt.Fprintf(&sb, "## %s（%s）\n\n%s\n\n", slot.Name, slot.Target, strings.TrimSpace(slot.Content))
	}
	return strings.TrimSpace(sb.String())
}

// Normalize canonicalizes one definition before persistence or comparison.
func Normalize(t Definition) Definition {
	t.Version = tellerVersion
	t.ID, t.Name, t.Description = strings.TrimSpace(t.ID), strings.TrimSpace(t.Name), strings.TrimSpace(t.Description)
	t.StyleRefs, t.StyleRules = normalizeStyleRefs(t.StyleRefs), NormalizeStyleRules(t.StyleRules)
	if strings.TrimSpace(t.ContextPolicy.Creator) == "" {
		t.ContextPolicy.Creator = "always"
	}
	if strings.TrimSpace(t.ContextPolicy.Lore) == "" {
		t.ContextPolicy.Lore = "relevant"
	}
	if strings.TrimSpace(t.ContextPolicy.RuntimeState) == "" {
		t.ContextPolicy.RuntimeState = "always"
	}
	t.Slots = normalizePromptSlots(t.Slots)
	return t
}

// NormalizeStyleRules canonicalizes and de-duplicates scene style references.
func NormalizeStyleRules(rules []StyleRule) []StyleRule {
	result := make([]StyleRule, 0, len(rules))
	for _, rule := range rules {
		scene := strings.TrimSpace(rule.Scene)
		if scene == "" {
			continue
		}
		refs := normalizeStyleRefs(rule.StyleRefs)
		contents, seen := make([]string, 0, len(rule.StyleContents)), map[string]bool{}
		for _, content := range rule.StyleContents {
			if content = strings.TrimSpace(content); content != "" && !seen[content] {
				seen[content] = true
				contents = append(contents, content)
			}
		}
		if len(refs) > 0 || len(contents) > 0 {
			result = append(result, StyleRule{Scene: scene, StyleRefs: refs, StyleContents: contents})
		}
	}
	return result
}

func normalizeStyleRefs(input []string) []string {
	refs, seen := make([]string, 0, len(input)), map[string]bool{}
	for _, ref := range input {
		if ref = style.NormalizeStoragePath(ref); ref != "" && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return refs
}

func normalizePromptSlots(slots []PromptSlot) []PromptSlot {
	result, seen := make([]PromptSlot, 0, len(slots)), map[string]bool{}
	for _, slot := range slots {
		if slot.ID = filterIDChars(slot.ID); slot.ID == "" {
			slot.ID = fmt.Sprintf("slot-%d", len(result)+1)
		}
		if seen[slot.ID] {
			continue
		}
		seen[slot.ID] = true
		if slot.Name = strings.TrimSpace(slot.Name); slot.Name == "" {
			slot.Name = slot.ID
		}
		slot.Target, slot.Content = strings.TrimSpace(slot.Target), strings.TrimSpace(slot.Content)
		result = append(result, slot)
	}
	return result
}

func validateTeller(t Definition) error {
	if err := validateTellerID(t.ID); err != nil {
		return err
	}
	if t.Name == "" {
		return errors.New("narrative style name is required")
	}
	if len(t.Slots) == 0 {
		return errors.New("narrative style requires at least one prompt slot")
	}
	for _, slot := range t.Slots {
		if slot.Target != "system" && slot.Target != "turn_context" {
			return fmt.Errorf("prompt slot %q uses unsupported target %q (allowed: system, turn_context)", slot.Name, slot.Target)
		}
	}
	return nil
}

func validateTellerID(id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("narrative style ID is required")
	}
	if filterIDChars(id) != id {
		return fmt.Errorf("narrative style ID contains invalid character: %s", id)
	}
	return nil
}

func filterIDChars(id string) string {
	var sb strings.Builder
	for _, r := range strings.TrimSpace(id) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}
