package interactive

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"denova/internal/interactive/modulelib"
	"denova/internal/presetlayout"
)

const (
	gamePlanningTemplateVersion            = 1
	DefaultGamePlanningTemplateID          = "default"
	MaxGamePlanningTemplateSections        = 64
	maxGamePlanningSectionTitleBytes       = 256
	maxGamePlanningSectionDescriptionBytes = 16 * 1024
)

var ErrGamePlanningTemplateRevisionConflict = errors.New("planning template changed elsewhere; reload before saving")

// GamePlanningSection is one ordered planning concern. The ID is stable UI
// identity; only Title and Description are projected into model-visible Markdown.
type GamePlanningSection struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

// GamePlanningTemplate is a reusable outline for a story's current plan.
type GamePlanningTemplate struct {
	Version           int                   `json:"version"`
	ID                string                `json:"id"`
	Name              string                `json:"name"`
	Description       string                `json:"description"`
	Sections          []GamePlanningSection `json:"sections"`
	Path              string                `json:"path,omitempty"`
	Custom            bool                  `json:"custom"`
	BuiltinOverridden bool                  `json:"builtin_overridden,omitempty"`
	Invalid           bool                  `json:"invalid,omitempty"`
	Error             string                `json:"error,omitempty"`
	CreatedAt         string                `json:"created_at,omitempty"`
	UpdatedAt         string                `json:"updated_at,omitempty"`
	Revision          string                `json:"revision,omitempty"`
}

type GamePlanningTemplateLibrary struct {
	*modulelib.Library[GamePlanningTemplate]
	novaDir string
}

func NewGamePlanningTemplateLibrary(novaDir string) *GamePlanningTemplateLibrary {
	novaDir = strings.TrimSpace(novaDir)
	return &GamePlanningTemplateLibrary{
		novaDir: novaDir,
		Library: modulelib.New(modulelib.Spec[GamePlanningTemplate]{
			Dir:                   presetlayout.GamePlanning(novaDir),
			DefaultID:             DefaultGamePlanningTemplateID,
			TypeLabel:             "planning template",
			RevisionConflictErr:   ErrGamePlanningTemplateRevisionConflict,
			DisallowBuiltinCreate: true,
			Builtins:              builtinGamePlanningTemplates,
			GetMeta: func(t GamePlanningTemplate) modulelib.Meta {
				return modulelib.Meta{
					ID: t.ID, Path: t.Path, Custom: t.Custom, BuiltinOverridden: t.BuiltinOverridden,
					Invalid: t.Invalid, Error: t.Error, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, Revision: t.Revision,
				}
			},
			SetMeta: func(t *GamePlanningTemplate, m modulelib.Meta) {
				t.ID, t.Path, t.Custom, t.BuiltinOverridden = m.ID, m.Path, m.Custom, m.BuiltinOverridden
				t.Invalid, t.Error, t.CreatedAt, t.UpdatedAt, t.Revision = m.Invalid, m.Error, m.CreatedAt, m.UpdatedAt, m.Revision
			},
			NormalizeID:   NormalizeGamePlanningTemplateID,
			ValidateID:    validateGamePlanningTemplateID,
			NewID:         func(t GamePlanningTemplate) string { return newGamePlanningTemplateID(t.Name) },
			ValidateWrite: validateGamePlanningTemplateWriteBounds,
			Normalize:     normalizeGamePlanningTemplate,
			Validate:      validateGamePlanningTemplate,
			KeepBuiltin: func(current, builtin GamePlanningTemplate, _ int, _ func() bool) bool {
				return current.BuiltinOverridden || current.Version == builtin.Version
			},
		}),
	}
}

func NormalizeGamePlanningTemplateID(id string) string { return NormalizeStoryDirectorID(id) }

func IsBuiltinGamePlanningTemplateID(id string) bool {
	_, ok := builtinGamePlanningTemplateByID(NormalizeGamePlanningTemplateID(id))
	return ok
}

func validateGamePlanningTemplateID(id string) error {
	if strings.TrimSpace(id) == "" {
		return errors.New("planning template ID is required")
	}
	if id != NormalizeGamePlanningTemplateID(id) {
		return fmt.Errorf("planning template ID may contain only lowercase letters, digits, and hyphens: %s", id)
	}
	return nil
}

func normalizeGamePlanningTemplate(item GamePlanningTemplate) GamePlanningTemplate {
	item.Version = gamePlanningTemplateVersion
	item.ID = NormalizeGamePlanningTemplateID(item.ID)
	item.Name = strings.TrimSpace(item.Name)
	item.Description = strings.TrimSpace(item.Description)
	sections := make([]GamePlanningSection, 0, len(item.Sections))
	usedIDs := map[string]bool{}
	for index, section := range item.Sections {
		section.Title = strings.Join(strings.Fields(section.Title), " ")
		section.Description = strings.TrimSpace(section.Description)
		baseID := NormalizeGamePlanningTemplateID(section.ID)
		if baseID == "" {
			baseID = NormalizeGamePlanningTemplateID(section.Title)
		}
		if baseID == "" {
			baseID = fmt.Sprintf("section-%d", index+1)
		}
		section.ID = baseID
		for suffix := 2; usedIDs[section.ID]; suffix++ {
			section.ID = fmt.Sprintf("%s-%d", baseID, suffix)
		}
		usedIDs[section.ID] = true
		sections = append(sections, section)
	}
	item.Sections = sections
	return item
}

func validateGamePlanningTemplateWriteBounds(item GamePlanningTemplate) error {
	if len([]byte(strings.TrimSpace(item.Name))) > 256 {
		return errors.New("planning template name exceeds 256 bytes")
	}
	if len([]byte(strings.TrimSpace(item.Description))) > 1024 {
		return errors.New("planning template description exceeds 1024 bytes")
	}
	if len(item.Sections) > MaxGamePlanningTemplateSections {
		return fmt.Errorf("planning template may contain at most %d sections", MaxGamePlanningTemplateSections)
	}
	for _, section := range item.Sections {
		if len([]byte(strings.TrimSpace(section.Title))) > maxGamePlanningSectionTitleBytes {
			return fmt.Errorf("planning section title exceeds %d bytes", maxGamePlanningSectionTitleBytes)
		}
		if len([]byte(strings.TrimSpace(section.Description))) > maxGamePlanningSectionDescriptionBytes {
			return fmt.Errorf("planning section description exceeds %d bytes", maxGamePlanningSectionDescriptionBytes)
		}
	}
	return nil
}

func validateGamePlanningTemplate(item GamePlanningTemplate) error {
	if err := validateGamePlanningTemplateID(item.ID); err != nil {
		return err
	}
	if err := validateGamePlanningTemplateWriteBounds(item); err != nil {
		return err
	}
	if strings.TrimSpace(item.Name) == "" {
		return errors.New("planning template name is required")
	}
	if len(item.Sections) == 0 {
		return errors.New("planning template requires at least one section")
	}
	seenTitles := map[string]bool{}
	for _, section := range item.Sections {
		if strings.TrimSpace(section.Title) == "" {
			return errors.New("planning section title is required")
		}
		key := strings.ToLower(strings.TrimSpace(section.Title))
		if seenTitles[key] {
			return fmt.Errorf("planning section titles must be unique: %s", section.Title)
		}
		seenTitles[key] = true
	}
	if len([]byte(RenderGamePlanningTemplateMarkdown(item))) > StoryContextMaxBytes {
		return fmt.Errorf("rendered planning template exceeds %d bytes", StoryContextMaxBytes)
	}
	return nil
}

func newGamePlanningTemplateID(name string) string {
	base := NormalizeGamePlanningTemplateID(name)
	if base == "" || IsBuiltinGamePlanningTemplateID(base) {
		base = "planning-template"
	}
	return fmt.Sprintf("%s-%d", base, time.Now().UTC().Unix())
}

// RenderGamePlanningTemplateMarkdown projects structured sections into Markdown.
func RenderGamePlanningTemplateMarkdown(item GamePlanningTemplate) string {
	item = normalizeGamePlanningTemplate(item)
	var sb strings.Builder
	for index, section := range item.Sections {
		if index > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "## %s", section.Title)
		if section.Description != "" {
			sb.WriteString("\n\n")
			sb.WriteString(section.Description)
		}
	}
	return strings.TrimSpace(sb.String())
}

// GamePlanningGuideMarkdown projects the selected outline and story-owned
// optional event material into stable English model context.
func GamePlanningGuideMarkdown(item GamePlanningTemplate, eventPackages []EventPackage, limitBytes int) string {
	item = normalizeGamePlanningTemplate(item)
	if len(item.Sections) == 0 {
		item = DefaultGamePlanningTemplate()
	}
	var sb strings.Builder
	sb.WriteString("### Planning document template\n\n")
	sb.WriteString("Use the ordered outline below as a mutable adventure blueprint for the current branch. Preserve every ATX H2 heading so routine turns can update section bodies independently. Plan future direction, setups, entrances, exits, event windows, likely responses, and payoffs; give the active arc and next few candidate scenes more detail than distant material. Use committed history, Actor State, Lore, and user intent only as constraints, never as content to summarize. Remove completed or invalid material instead of archiving it here. Do not duplicate exact state values or action-choice labels. Section descriptions are planning guidance, not established canon or a fixed plot.\n\n")
	sb.WriteString(RenderGamePlanningTemplateMarkdown(item))
	for _, pkg := range eventPackages {
		if !pkg.Enabled {
			continue
		}
		for _, card := range pkg.Events {
			if !card.Enabled || strings.TrimSpace(card.DescriptionMarkdown) == "" {
				continue
			}
			fmt.Fprintf(&sb, "\n\n### Optional event material: %s / %s\n\n%s", strings.TrimSpace(pkg.Name), strings.TrimSpace(card.TypeName), strings.TrimSpace(card.DescriptionMarkdown))
		}
	}
	return trimBytes(strings.TrimSpace(sb.String()), limitBytes)
}

func DefaultGamePlanningTemplate() GamePlanningTemplate {
	item, _ := builtinGamePlanningTemplateByID(DefaultGamePlanningTemplateID)
	return item
}
