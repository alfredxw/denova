package interactive

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"

	"denova/internal/book"
	"denova/internal/book/lore"
)

var (
	ErrDefaultBackground = errors.New("default background must be an enabled associated local image")
	ErrDefaultAmbient    = errors.New("default ambient must be an enabled associated local audio file")
)

type StoryPresentationSettings struct {
	Background        bool                  `json:"background"`
	DefaultBackground *PresentationMaterial `json:"default_background,omitempty"`
	Characters        bool                  `json:"characters"`
	Ambient           bool                  `json:"ambient"`
	DefaultAmbient    *PresentationMaterial `json:"default_ambient,omitempty"`
}

func NormalizeStoryPresentationSettings(settings *StoryPresentationSettings) *StoryPresentationSettings {
	if settings == nil {
		return &StoryPresentationSettings{Background: true, Characters: true}
	}
	cp := *settings
	if settings.DefaultBackground != nil {
		bg := settings.DefaultBackground.clone()
		cp.DefaultBackground = &bg
	}
	if settings.DefaultAmbient != nil {
		amb := settings.DefaultAmbient.clone()
		cp.DefaultAmbient = &amb
	}
	return &cp
}

type PresentationMaterial struct {
	ItemID  string      `json:"item_id"`
	AssetID string      `json:"asset_id"`
	Path    string      `json:"path"`
	Name    string      `json:"name"`
	Focus   *ImageFocus `json:"focus,omitempty"`
}

type ImageFocus struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

func (m PresentationMaterial) clone() PresentationMaterial {
	if m.Focus != nil {
		f := *m.Focus
		m.Focus = &f
	}
	return m
}

func (f *ImageFocus) valid() bool {
	return f == nil || (!math.IsNaN(f.X) && !math.IsNaN(f.Y) && f.X >= 0 && f.X <= 1 && f.Y >= 0 && f.Y <= 1)
}

type TurnPresentation struct {
	Background *PresentationMaterial  `json:"background,omitempty"`
	Characters []PresentationMaterial `json:"characters,omitempty"`
	Ambient    *PresentationMaterial  `json:"ambient,omitempty"`
}

func (p *TurnPresentation) Clone() *TurnPresentation {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Background != nil {
		bg := p.Background.clone()
		cp.Background = &bg
	}
	if p.Ambient != nil {
		amb := p.Ambient.clone()
		cp.Ambient = &amb
	}
	cp.Characters = append([]PresentationMaterial(nil), p.Characters...)
	for i := range cp.Characters {
		cp.Characters[i] = cp.Characters[i].clone()
	}
	return &cp
}

type PresentationPatchSchema struct {
	Background *PresentationReferenceSchema  `json:"background,omitempty" jsonschema_description:"Replace the background with an enabled Lore image reference. null clears it; omission preserves it."`
	Characters []PresentationReferenceSchema `json:"characters,omitempty" jsonschema_description:"Patch characters by Lore item_id. Omitted characters and an empty array preserve the cast. Existing characters keep their position; new ones append. At most 16 characters can be on stage."`
	Ambient    *PresentationReferenceSchema  `json:"ambient,omitempty" jsonschema_description:"Replace the single looping ambience with an enabled local Lore audio reference. null clears it; omission preserves it. Select for the final scene, not mentions or memories."`
}

type PresentationReferenceSchema struct {
	ItemID  string  `json:"item_id" jsonschema_description:"Exact enabled Lore item ID, not an Actor ID."`
	AssetID *string `json:"asset_id" jsonschema_description:"Exact associated asset ID: an image for background/characters or audio for ambient. For a character only, explicit null removes that character. Missing or invalid IDs preserve the previous slot."`
}

type PresentationReceipt struct {
	Applied int      `json:"applied"`
	Ignored int      `json:"ignored"`
	Reasons []string `json:"reasons,omitempty"`
}

func ApplyPresentationPatch(base *TurnPresentation, raw json.RawMessage, settings *StoryPresentationSettings, resolve func(itemID, assetID, mimePrefix string) (PresentationMaterial, error)) (*TurnPresentation, *PresentationReceipt) {
	result := base.Clone()
	if result == nil {
		result = &TurnPresentation{}
	}
	if len(raw) == 0 {
		return result, nil
	}
	receipt := &PresentationReceipt{}
	ignore := func(reason string) {
		receipt.Ignored++
		if len(receipt.Reasons) < 8 {
			receipt.Reasons = append(receipt.Reasons, reason)
		}
	}
	var patch map[string]json.RawMessage
	if err := json.Unmarshal(raw, &patch); err != nil || patch == nil {
		ignore("presentation must be an object; previous stage retained")
		return result, receipt
	}
	settings = NormalizeStoryPresentationSettings(settings)
	apply := func(raw json.RawMessage, layer string, index int) {
		label := layer
		if layer == "characters" {
			label = fmt.Sprintf("characters[%d]", index)
		}
		if (layer == "background" && !settings.Background) || (layer == "characters" && !settings.Characters) || (layer == "ambient" && !settings.Ambient) {
			ignore(label + ": layer disabled")
			return
		}
		if layer != "characters" && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			if layer == "background" {
				result.Background = nil
			} else {
				result.Ambient = nil
			}
			receipt.Applied++
			return
		}
		var ref struct {
			ItemID  string          `json:"item_id"`
			AssetID json.RawMessage `json:"asset_id"`
		}
		if err := json.Unmarshal(raw, &ref); err != nil || ref.ItemID == "" || len(ref.AssetID) == 0 {
			ignore(label + ": item_id and asset_id are required")
			return
		}
		pos := -1
		for i, c := range result.Characters {
			if c.ItemID == ref.ItemID {
				pos = i
				break
			}
		}
		if layer == "characters" && bytes.Equal(bytes.TrimSpace(ref.AssetID), []byte("null")) {
			if pos >= 0 {
				result.Characters = append(result.Characters[:pos], result.Characters[pos+1:]...)
			}
			receipt.Applied++
			return
		}
		var assetID string
		if err := json.Unmarshal(ref.AssetID, &assetID); err != nil || assetID == "" {
			ignore(label + ": invalid asset_id")
			return
		}
		mime := "image/"
		if layer == "ambient" {
			mime = "audio/"
		}
		mat, err := resolve(ref.ItemID, assetID, mime)
		if err != nil {
			ignore(label + ": " + err.Error())
			return
		}
		switch {
		case layer == "background":
			if prev := result.Background; prev != nil && prev.ItemID == mat.ItemID && prev.AssetID == mat.AssetID && prev.Path == mat.Path {
				mat.Focus = prev.Focus
			}
			result.Background = &mat
		case layer == "ambient":
			result.Ambient = &mat
		case pos >= 0:
			result.Characters[pos] = mat
		case len(result.Characters) < 16:
			result.Characters = append(result.Characters, mat)
		default:
			ignore(label + ": stage supports at most 16 characters")
			return
		}
		receipt.Applied++
	}
	if bg, ok := patch["background"]; ok {
		apply(bg, "background", 0)
	}
	if amb, ok := patch["ambient"]; ok {
		apply(amb, "ambient", 0)
	}
	if rawChars, ok := patch["characters"]; ok {
		var chars []json.RawMessage
		if err := json.Unmarshal(rawChars, &chars); err != nil || bytes.Equal(bytes.TrimSpace(rawChars), []byte("null")) {
			ignore("characters must be an array; previous cast retained")
		} else {
			for i, c := range chars {
				apply(c, "characters", i)
			}
		}
	}
	return result, receipt
}

func (s *Store) resolveStoryPresentationSettings(input, current *StoryPresentationSettings) (*StoryPresentationSettings, error) {
	settings := NormalizeStoryPresentationSettings(input)
	if sel := settings.DefaultAmbient; sel != nil {
		if current != nil && current.DefaultAmbient != nil && sel.ItemID == current.DefaultAmbient.ItemID && sel.AssetID == current.DefaultAmbient.AssetID {
			settings.DefaultAmbient = NormalizeStoryPresentationSettings(current).DefaultAmbient
		} else {
			raw, _ := json.Marshal(map[string]any{"ambient": sel})
			stage, receipt := ResolvePresentationPatch(s.root, nil, raw, &StoryPresentationSettings{Ambient: true})
			if receipt.Ignored > 0 {
				slog.Warn("[interactive-presentation] default ambient rejected", "item_id", sel.ItemID, "asset_id", sel.AssetID, "reasons", receipt.Reasons)
				return nil, ErrDefaultAmbient
			}
			settings.DefaultAmbient = stage.Ambient
		}
	}
	sel := settings.DefaultBackground
	if sel == nil {
		return settings, nil
	}
	if !sel.Focus.valid() {
		return nil, ErrDefaultBackground
	}
	if current != nil && current.DefaultBackground != nil && sel.ItemID == current.DefaultBackground.ItemID && sel.AssetID == current.DefaultBackground.AssetID {
		settings.DefaultBackground = NormalizeStoryPresentationSettings(current).DefaultBackground
		settings.DefaultBackground.Focus = sel.Focus
		return settings, nil
	}
	raw, _ := json.Marshal(map[string]any{"background": sel})
	stage, receipt := ResolvePresentationPatch(s.root, nil, raw, nil)
	if receipt.Ignored > 0 {
		slog.Warn("[interactive-presentation] default background rejected", "item_id", sel.ItemID, "asset_id", sel.AssetID, "reasons", receipt.Reasons)
		return nil, ErrDefaultBackground
	}
	settings.DefaultBackground = stage.Background
	settings.DefaultBackground.Focus = sel.Focus
	return settings, nil
}

func ResolvePresentationPatch(workspace string, base *TurnPresentation, raw json.RawMessage, settings *StoryPresentationSettings) (*TurnPresentation, *PresentationReceipt) {
	var items []lore.Item
	var loadErr error
	loaded := false
	return ApplyPresentationPatch(base, raw, settings, func(itemID, assetID, mimePrefix string) (PresentationMaterial, error) {
		if !loaded {
			items, loadErr = lore.NewStore(workspace).List()
			loaded = true
		}
		if loadErr != nil {
			slog.Warn("[interactive-presentation] failed to read Lore materials", "error", loadErr)
			return PresentationMaterial{}, fmt.Errorf("material catalog unavailable")
		}
		for _, item := range items {
			if item.ID != itemID {
				continue
			}
			for _, m := range item.ResolvedMaterials {
				if m.ID != assetID || !strings.HasPrefix(m.MIMEType, mimePrefix) {
					continue
				}
				full, err := book.SafePath(workspace, m.Path)
				if err != nil {
					break
				}
				root, rErr := filepath.EvalSymlinks(workspace)
				res, pErr := filepath.EvalSymlinks(full)
				info, sErr := os.Stat(full)
				if rErr != nil || pErr != nil || sErr != nil || !info.Mode().IsRegular() || res != filepath.Join(root, filepath.FromSlash(m.Path)) {
					break
				}
				sel := PresentationMaterial{ItemID: item.ID, AssetID: m.ID, Path: m.Path, Name: m.Name}
				if enc, _ := json.Marshal(sel); len(enc) > 2048 {
					return PresentationMaterial{}, fmt.Errorf("material identity exceeds 2048 bytes")
				}
				return sel, nil
			}
			break
		}
		return PresentationMaterial{}, fmt.Errorf("enabled associated %s material or local file unavailable", mimePrefix)
	})
}
