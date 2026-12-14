// Package character imports third-party character cards into Denova's native
// lore and interactive-opening formats.
package character

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
)

const (
	tavernCardCoverPath          = assetstore.CoverPath
	interactiveOpeningPresetPath = "setting/interactive-openings.json"
)

var pngSignature = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}

type Service struct{ workspace string }

func NewService(workspace string) *Service { return &Service{workspace: workspace} }

type ImportResult struct {
	ProjectID            string                   `json:"project_id,omitempty"`
	Name                 string                   `json:"name"`
	TargetPath           string                   `json:"target_path"`
	EntryCount           int                      `json:"entry_count"`
	ItemCount            int                      `json:"item_count"`
	ItemIDs              []string                 `json:"item_ids"`
	CoverPath            string                   `json:"cover_path,omitempty"`
	OpeningPresetPath    string                   `json:"opening_preset_path,omitempty"`
	OpeningPresetCount   int                      `json:"opening_preset_count"`
	UserPlaceholderFound bool                     `json:"user_placeholder_found"`
	UserCharacterName    string                   `json:"user_character_name,omitempty"`
	Workspace            string                   `json:"workspace,omitempty"`
	BookMeta             *book.BookMeta           `json:"book_meta,omitempty"`
	Compatibility        CompatibilityReport      `json:"compatibility"`
	Message              string                   `json:"message"`
	ResidentLoreBytes    int                      `json:"resident_lore_bytes"`
	ClassificationMode   string                   `json:"classification_mode"`
	ClassificationCounts map[string]int           `json:"classification_counts"`
	UncertainTypeCount   int                      `json:"uncertain_type_count"`
	Overridden           []string                 `json:"overridden,omitempty"`
	Skipped              []string                 `json:"skipped,omitempty"`
	PendingOverrides     []ImportDuplicatePreview `json:"pending_overrides,omitempty"`
	ReviewPlanID         string                   `json:"review_plan_id,omitempty"`
	ReviewChanged        bool                     `json:"review_changed,omitempty"`
}

type ImportDuplicatePreview struct {
	Name            string `json:"name"`
	ExistingPreview string `json:"existing_preview"`
	IncomingPreview string `json:"incoming_preview"`
	Suggested       string `json:"suggested"`
	ExistingID      string `json:"existing_id"`
	ExistingVersion string `json:"existing_version"`
}

type Preview struct {
	Name                  string              `json:"name"`
	EntryCount            int                 `json:"entry_count"`
	Tags                  []string            `json:"tags"`
	OpeningPresetCount    int                 `json:"opening_preset_count"`
	UserPlaceholderFound  bool                `json:"user_placeholder_found"`
	WillImportCover       bool                `json:"will_import_cover"`
	Compatibility         CompatibilityReport `json:"compatibility"`
	EnabledEntryCount     int                 `json:"enabled_entry_count"`
	DisabledEntryCount    int                 `json:"disabled_entry_count"`
	ResidentEntryCount    int                 `json:"resident_entry_count"`
	ResidentEntryBytes    int                 `json:"resident_entry_bytes"`
	ResidentLoreBytes     int                 `json:"resident_lore_bytes"`
	AutoEntryCount        int                 `json:"auto_entry_count"`
	RemovedRuntimeCount   int                 `json:"removed_runtime_entry_count"`
	SanitizedMixedCount   int                 `json:"sanitized_mixed_entry_count"`
	OpeningTruncatedCount int                 `json:"opening_truncated_count"`
	ResidentLoreWarning   bool                `json:"resident_lore_warning"`
	ResidentLoreWarningKB int                 `json:"resident_lore_warning_threshold_kb"`
	ClassificationMode    string              `json:"classification_mode"`
	ClassificationCounts  map[string]int      `json:"classification_counts"`
	UncertainTypeCount    int                 `json:"uncertain_type_count"`
}

type CompatibilityReport struct {
	Capabilities        []string `json:"capabilities"`
	SanitizedRuntime    []string `json:"sanitized_runtime"`
	DiscardedExtensions []string `json:"discarded_extensions"`
	Warnings            []string `json:"warnings"`
	IgnoredLoadingRules bool     `json:"ignored_loading_rules"`
}

type ImportOptions struct {
	UserCharacterName  string
	ClassificationMode string
	ClassifyLore       lore.SemanticClassifier
}

type tavernCardData struct {
	Name                    string               `json:"name"`
	Description             string               `json:"description"`
	Personality             string               `json:"personality"`
	Scenario                string               `json:"scenario"`
	FirstMes                string               `json:"first_mes"`
	MesExample              string               `json:"mes_example"`
	CreatorNotes            string               `json:"creator_notes"`
	SystemPrompt            string               `json:"system_prompt"`
	PostHistoryInstructions string               `json:"post_history_instructions"`
	Creator                 string               `json:"creator"`
	CharacterVersion        string               `json:"character_version"`
	Extensions              map[string]any       `json:"extensions"`
	Tags                    []string             `json:"tags"`
	AlternateGreetings      []string             `json:"alternate_greetings"`
	CharacterBook           *tavernCharacterBook `json:"character_book"`
}

type tavernCard struct {
	tavernCardData
	Spec           string          `json:"spec"`
	SpecVersion    string          `json:"spec_version"`
	CreatorComment string          `json:"creatorcomment"`
	Avatar         string          `json:"avatar"`
	Talkativeness  any             `json:"talkativeness"`
	Fav            any             `json:"fav"`
	CreateDate     any             `json:"create_date"`
	Data           *tavernCardData `json:"data"`
}

type tavernCharacterBook struct {
	Name    string            `json:"name"`
	Entries []tavernBookEntry `json:"entries"`
}

type tavernBookEntry struct {
	ID                  int      `json:"id"`
	Keys                []string `json:"keys"`
	SecondaryKeys       []string `json:"secondary_keys"`
	Comment             string   `json:"comment"`
	Content             string   `json:"content"`
	Constant            bool     `json:"constant"`
	Selective           bool     `json:"selective"`
	Enabled             *bool    `json:"enabled"`
	Position            any      `json:"position"`
	InsertionOrder      int      `json:"insertion_order"`
	SelectiveLogic      any      `json:"selectiveLogic"`
	Probability         any      `json:"probability"`
	UseProbability      bool     `json:"useProbability"`
	Group               string   `json:"group"`
	Depth               any      `json:"depth"`
	Role                any      `json:"role"`
	PreventRecursion    bool     `json:"preventRecursion"`
	DelayUntilRecursion bool     `json:"delayUntilRecursion"`
	Sticky              any      `json:"sticky"`
	Cooldown            any      `json:"cooldown"`
	Vectorized          any      `json:"vectorized"`
}

type normalizedTavernCard struct {
	tavernCardData
	Spec, SpecVersion, CreatorComment, Avatar string
	Talkativeness, Fav, CreateDate            any
	Warnings                                  []string
	IsPNG, HasUserPlaceholder                 bool
}

func tavernBookEntryTitle(entry tavernBookEntry, index int) string {
	return firstNonEmpty(entry.Comment, strings.Join(entry.Keys, "、"), fmt.Sprintf("条目 %d", index+1))
}

func dedupeTrimmed(existing []string, values ...string) []string {
	seen := make(map[string]bool, len(existing)+len(values))
	out := make([]string, 0, len(existing)+len(values))
	for _, v := range existing {
		seen[v] = true
		out = append(out, v)
	}
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func normalizeCardText(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"))
}

func characterBookEntryCount(book *tavernCharacterBook) int {
	if book == nil {
		return 0
	}
	return len(book.Entries)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func truncateStringBytes(text string, maxBytes int) string {
	if maxBytes <= 0 || len(text) <= maxBytes {
		if maxBytes <= 0 {
			return ""
		}
		return text
	}
	end := 0
	for i, r := range text {
		if next := i + utf8.RuneLen(r); next <= maxBytes {
			end = next
		} else {
			break
		}
	}
	return text[:end]
}
