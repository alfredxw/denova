package lore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

const loreItemsVersion = 3

const (
	LoadModeResident = "resident"
	LoadModeAuto     = "auto"
	LoadModeManual   = "manual"

	// ResidentLoreWarningBytes is guidance only and never blocks persistence.
	ResidentLoreWarningBytes = 32 * 1024
	// ResidentLoreSafetyMaxBytes bounds model-visible context assembly without
	// limiting what users may import or store in the lore library.
	ResidentLoreSafetyMaxBytes = 1024 * 1024

	IndexDefaultMaxBytes = 64 * 1024
	IndexDefaultLimit    = 10

	IndexMatchAny = "any"
	IndexMatchAll = "all"

	TypeSourceHeuristic = "heuristic"
	TypeSourceSemantic  = "semantic"
	TypeSourceManual    = "manual"
	TypeSourceLegacy    = "legacy"
)

// Item is a user-editable lore record. Fixed fields drive indexing and display;
// Content remains freeform Markdown.
type Item struct {
	ID               string            `json:"id"`
	Enabled          bool              `json:"enabled"`
	Type             string            `json:"type"`
	TypeSource       string            `json:"type_source"`
	Name             string            `json:"name"`
	Importance       string            `json:"importance"`
	Tags             []string          `json:"tags"`
	BriefDescription string            `json:"brief_description"`
	Keywords         []string          `json:"keywords"`
	LoadMode         string            `json:"load_mode"`
	IndexMemberships []IndexMembership `json:"index_memberships,omitempty"`
	Content          string            `json:"content"`
	// DetailFields records non-empty detail fields from the importing source
	// for detail-aware duplicate resolution; zero means unknown.
	DetailFields int        `json:"detail_fields,omitempty"`
	CreatedAt    string     `json:"created_at"`
	UpdatedAt    string     `json:"updated_at"`
	Image        *Image     `json:"image,omitempty"`
	Materials    *Materials `json:"materials,omitempty"`
	// ResolvedMaterials is a read projection, never persisted by Store.
	ResolvedMaterials []Material  `json:"resolved_materials,omitempty"`
	Provenance        *Provenance `json:"provenance,omitempty"`
}

type ItemInput struct {
	ID               string   `json:"id"`
	Enabled          *bool    `json:"enabled,omitempty"`
	Type             string   `json:"type"`
	TypeSource       string   `json:"type_source,omitempty"`
	Name             string   `json:"name"`
	Importance       string   `json:"importance"`
	Tags             []string `json:"tags"`
	BriefDescription string   `json:"brief_description"`
	Keywords         []string `json:"keywords"`
	LoadMode         string   `json:"load_mode"`
	// Omission preserves memberships on update; an explicit empty array clears them.
	IndexMemberships []IndexMembership `json:"index_memberships"`
	Content          string            `json:"content"`
	DetailFields     int               `json:"detail_fields,omitempty"`
	Image            *Image            `json:"image,omitempty"`
	Provenance       *Provenance       `json:"provenance,omitempty"`
	BaseRevision     string            `json:"base_revision,omitempty"`
}

// ReadResult preserves caller lookup order while reporting missing entries.
type ReadResult struct {
	Items   []Item
	Missing []string
}

// Provenance records an item's external origin without exposing it in
// model-visible lore markdown.
type Provenance struct {
	Kind           string `json:"kind"`
	SourceName     string `json:"source_name"`
	SourceRecordID string `json:"source_record_id"`
	SourceHash     string `json:"source_hash"`
}

// Image is the current visual asset attached to a lore item.
type Image struct {
	Schema        string `json:"schema"`
	ImagePath     string `json:"image_path"`
	ImageURL      string `json:"image_url,omitempty"` // Read projection for a remote cover; never a file path.
	MetaPath      string `json:"meta_path"`
	AltText       string `json:"alt_text,omitempty"`
	ImagePresetID string `json:"image_preset_id,omitempty"`
	ProfileID     string `json:"profile_id"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Size          string `json:"size,omitempty"`
	Quality       string `json:"quality,omitempty"`
	OutputFormat  string `json:"output_format,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	MIMEType      string `json:"mime_type,omitempty"`
	SizeBytes     int    `json:"size_bytes,omitempty"`
}

type Collection struct {
	Version    int        `json:"version"`
	Categories []Category `json:"categories"`
	Items      []Item     `json:"items"`
	Assets     []Asset    `json:"assets,omitempty"`
	IndexGuide IndexGuide `json:"index_guide"`
}

type Operation struct {
	Op   string    `json:"op"`
	ID   string    `json:"id,omitempty"`
	Item ItemInput `json:"item,omitempty"`
}

type ApplyResult struct {
	Message    string   `json:"message"`
	Items      []Item   `json:"items"`
	Created    []Item   `json:"created"`
	Updated    []Item   `json:"updated"`
	DeletedIDs []string `json:"deleted_ids"`
}

type Store struct {
	workspace  string
	mutationMu *sync.Mutex
}

// NameAllocator claims unique, normalized lore names for transactional imports.
type NameAllocator struct {
	used map[string]bool
}

// IndexOptions controls model-visible lore index rendering.
type IndexOptions struct {
	GroupNames      []string
	Keywords        []string
	Match           string
	Types           []string
	LoadModes       []string
	Limit           int
	Offset          int
	Paginate        bool
	MaxBytes        int
	ExcludeResident bool
	OmitTitle       bool
}

var (
	ErrRevisionConflict  = errors.New("资料已被其他操作更新，请重新加载后再保存")
	ErrNameRequiredForID = errors.New("lore name must contain a letter or digit to generate an ID")
	loreMutationLocks    sync.Map
)

func (item *Item) UnmarshalJSON(data []byte) error {
	type loreItemAlias Item
	raw := struct {
		Enabled *bool `json:"enabled"`
		*loreItemAlias
	}{loreItemAlias: (*loreItemAlias)(item)}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if matRaw, ok := fields["materials"]; ok && string(matRaw) == "null" {
		return errors.New("materials must be an object, not null")
	}
	item.Enabled = raw.Enabled == nil || *raw.Enabled
	return nil
}

// Lore names reserve double brackets because Game Agent plans use [[name]]
// as an explicit, human-readable reference to a Lore item.
func validateLoreReferenceName(name string) error {
	if strings.Contains(name, "[[") || strings.Contains(name, "]]") {
		return fmt.Errorf("资料名称不能包含引用保留符号 [[ 或 ]] / Lore names cannot contain reserved reference markers [[ or ]]")
	}
	return nil
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

func prefixRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		runes = runes[:limit]
	}
	return string(runes)
}

func formatLoreItemMarkdown(item Item, includeContent, fenceContent bool) string {
	var sb strings.Builder
	if fenceContent {
		fmt.Fprintf(&sb, "## %s (%s / %s / %s)\nID: %s\n", item.Name, item.Type, item.Importance, item.LoadMode, item.ID)
	} else {
		fmt.Fprintf(&sb, "## %s (%s / %s / %s)\n\n", item.Name, item.Type, item.Importance, item.LoadMode)
		if item.ID != "" {
			fmt.Fprintf(&sb, "ID: %s\n", item.ID)
		}
	}
	if len(item.Tags) > 0 {
		fmt.Fprintf(&sb, "Tags: %s\n", strings.Join(item.Tags, ", "))
	}
	if item.BriefDescription != "" {
		fmt.Fprintf(&sb, "Brief: %s\n", item.BriefDescription)
	}
	if includeContent {
		if content := strings.TrimSpace(item.Content); content != "" {
			if fenceContent {
				fmt.Fprintf(&sb, "\n```markdown\n%s\n```\n", content)
			} else {
				sb.WriteString("\n")
				sb.WriteString(content)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

// ReferenceMarkdown renders one complete lore item for Agent context and tool results.
func ReferenceMarkdown(item Item) string {
	return formatLoreItemMarkdown(item, true, true)
}
