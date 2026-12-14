package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"denova/internal/portablepath"
)

type GameCreationDefaults struct {
	NarrativeStyleID   *string                `json:"narrative_style_id,omitempty" toml:"narrative_style_id,omitempty"`
	ImagePresetID      *string                `json:"image_preset_id,omitempty" toml:"image_preset_id,omitempty"`
	PlanningTemplateID *string                `json:"planning_template_id,omitempty" toml:"planning_template_id,omitempty"`
	ActorStateID       *string                `json:"actor_state_id,omitempty" toml:"actor_state_id,omitempty"`
	RuleSystemID       *string                `json:"rule_system_id,omitempty" toml:"rule_system_id,omitempty"`
	EventPackageIDs    *[]string              `json:"event_package_ids,omitempty" toml:"event_package_ids,omitempty"`
	DefaultBackground  *GameDefaultBackground `json:"default_background,omitempty" toml:"default_background,omitempty"`
}

type GameDefaultBackground struct {
	Mode    string `json:"mode" toml:"mode"`
	ItemID  string `json:"item_id,omitempty" toml:"item_id,omitempty"`
	AssetID string `json:"asset_id,omitempty" toml:"asset_id,omitempty"`
}

func (d *GameCreationDefaults) Validate() error {
	if d == nil {
		return nil
	}
	for _, id := range []*string{d.NarrativeStyleID, d.ImagePresetID, d.PlanningTemplateID, d.ActorStateID, d.RuleSystemID} {
		if id != nil && *id != "" && portablepath.ValidateComponent(*id) != nil {
			return fmt.Errorf("invalid game default resource ID")
		}
	}
	if d.PlanningTemplateID != nil && *d.PlanningTemplateID == "" {
		return fmt.Errorf("game planning default requires a resource ID")
	}
	if d.EventPackageIDs != nil {
		if len(*d.EventPackageIDs) > 256 {
			return fmt.Errorf("too many default event packages")
		}
		for i, id := range *d.EventPackageIDs {
			if portablepath.ValidateComponent(id) != nil || slices.Contains((*d.EventPackageIDs)[:i], id) {
				return fmt.Errorf("invalid or duplicate default event package ID")
			}
		}
	}
	if bg := d.DefaultBackground; bg != nil {
		switch bg.Mode {
		case "none":
			if bg.ItemID != "" || bg.AssetID != "" {
				return fmt.Errorf("empty default background cannot reference an image")
			}
		case "image":
			if portablepath.ValidateComponent(bg.ItemID) != nil || portablepath.ValidateComponent(bg.AssetID) != nil {
				return fmt.Errorf("default background requires a Lore item and image")
			}
		default:
			return fmt.Errorf("invalid default background mode")
		}
	}
	return nil
}

func (d *GameCreationDefaults) Select(fields []string) (*GameCreationDefaults, error) {
	selected := &GameCreationDefaults{}
	if len(fields) == 0 {
		return selected, nil
	}
	if d == nil {
		return nil, fmt.Errorf("package has no available game defaults")
	}
	dv, sv := reflect.ValueOf(d).Elem(), reflect.ValueOf(selected).Elem()
	for _, field := range fields {
		found := false
		for i := range dv.NumField() {
			if tag, _, _ := strings.Cut(dv.Type().Field(i).Tag.Get("json"), ","); tag == field {
				if !dv.Field(i).IsNil() {
					sv.Field(i).Set(dv.Field(i))
					found = true
				}
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("game default %q is unavailable", field)
		}
	}
	return selected, nil
}

type GameCreationPreferences struct {
	Resources                GameCreationDefaults     `json:"resources" toml:"resources"`
	Protagonist              *GameCreationProtagonist `json:"protagonist,omitempty" toml:"protagonist,omitempty"`
	DisabledModules          []string                 `json:"disabled_modules" toml:"disabled_modules"`
	CustomAgentID            string                   `json:"custom_agent_id" toml:"custom_agent_id"`
	PlanningEnabled          bool                     `json:"planning_enabled" toml:"planning_enabled"`
	ReplyTargetChars         int                      `json:"reply_target_chars" toml:"reply_target_chars"`
	ChoiceCount              int                      `json:"choice_count" toml:"choice_count"`
	ImageMode                string                   `json:"image_mode" toml:"image_mode"`
	ImageIntervalTurns       int                      `json:"image_interval_turns" toml:"image_interval_turns"`
	ImagePresetID            string                   `json:"image_preset_id" toml:"image_preset_id"`
	DifficultyShift          int                      `json:"difficulty_shift" toml:"difficulty_shift"`
	RollModifier             int                      `json:"roll_modifier" toml:"roll_modifier"`
	RuleStateConsumptionMode string                   `json:"rule_state_consumption_mode" toml:"rule_state_consumption_mode"`
	RuleVisibilityMode       string                   `json:"rule_visibility_mode" toml:"rule_visibility_mode"`
	StateSchemaMode          string                   `json:"state_schema_mode" toml:"state_schema_mode"`
	Background               bool                     `json:"background" toml:"background"`
	Characters               bool                     `json:"characters" toml:"characters"`
	BackgroundFocus          *GameCreationImageFocus  `json:"background_focus,omitempty" toml:"background_focus,omitempty"`
}

type GameCreationProtagonist struct {
	Mode             string `json:"mode" toml:"mode"`
	Name             string `json:"name,omitempty" toml:"name,omitempty"`
	Profile          string `json:"profile,omitempty" toml:"profile,omitempty"`
	SourceLoreItemID string `json:"source_lore_item_id,omitempty" toml:"source_lore_item_id,omitempty"`
}

type GameCreationImageFocus struct {
	X float64 `json:"x" toml:"x"`
	Y float64 `json:"y" toml:"y"`
}
