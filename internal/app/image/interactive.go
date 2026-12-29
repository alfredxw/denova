package imageapp

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	apptask "denova/internal/app/task"
	"denova/internal/assetstore"
	imageasset "denova/internal/image/asset"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	interactiveImageToolName   = "generate_interactive_image"
	interactiveImageSkill      = "interactive-image"
	interactiveImageSourceAuto = "auto"
)

type InteractiveGenerateResult struct {
	Enabled       bool                          `json:"enabled"`
	Skipped       bool                          `json:"skipped,omitempty"`
	SkippedReason string                        `json:"skipped_reason,omitempty"`
	Image         *imageasset.InteractiveResult `json:"image,omitempty"`
}

func (s *Service) GenerateInteractiveImage(ctx context.Context, storyID string, req interactive.InteractiveImageGenerateRequest) (InteractiveGenerateResult, error) {
	req.CommandID = strings.TrimSpace(req.CommandID)
	if err := validateAgentCommandID(req.CommandID); err != nil {
		return InteractiveGenerateResult{}, err
	}
	runtime, err := s.AcquireRuntime(ctx, "")
	if err != nil {
		return InteractiveGenerateResult{}, err
	}
	defer runtime.Release()
	store := runtime.Interactive
	if store == nil {
		return InteractiveGenerateResult{}, ErrNoWorkspace
	}
	storyCtx, err := store.StoryContext(storyID, req.BranchID)
	if err != nil {
		return InteractiveGenerateResult{}, err
	}
	turn, turnIndex, err := interactiveImageTargetTurn(storyCtx.Snapshot.Turns, req.TurnID)
	if err != nil {
		return InteractiveGenerateResult{}, err
	}
	source := "manual"
	if strings.TrimSpace(req.Source) == interactiveImageSourceAuto {
		source = interactiveImageSourceAuto
	}
	digest := sha256.Sum256([]byte(req.CommandID))
	eventID := fmt.Sprintf("interactive-image-command-%x", digest[:16])
	if image, settled, projErr := interactiveImageCommandProjection(turn.DisplayEvents, eventID); settled {
		if projErr != nil {
			return InteractiveGenerateResult{}, projErr
		}
		return InteractiveGenerateResult{Enabled: true, Image: image}, nil
	}
	if should, reason := shouldGenerateInteractiveImage(storyCtx.Meta.ImageSettings, storyCtx.Snapshot.Turns, turnIndex, source, req.Force); !should {
		return InteractiveGenerateResult{Enabled: storyCtx.Meta.ImageSettings.Mode != interactive.StoryImageModeManual, Skipped: true, SkippedReason: reason}, nil
	}
	if !req.Force && hasSettledInteractiveImage(turn.DisplayEvents) {
		return InteractiveGenerateResult{Enabled: true, Skipped: true, SkippedReason: "already_exists"}, nil
	}

	argsRaw, _ := json.Marshal(map[string]any{"command_id": req.CommandID, "source": source, "force": req.Force})
	appendSuccess := func(image *imageasset.InteractiveResult) error {
		if image == nil {
			return errors.New("image Agent returned no interactive image")
		}
		raw, err := json.Marshal(image)
		if err != nil {
			return err
		}
		pres := agenttool.UniformToolPresentation(agenttool.ToolPresentationInteractiveMedia)
		return store.AppendTurnMediaEvent(storyID, storyCtx.Snapshot.BranchID, turn.ID, interactive.DisplayEvent{
			ID: eventID, Role: "tool_call", Content: interactiveImageToolName, Name: interactiveImageToolName,
			Status: "success", Args: string(argsRaw), Result: string(raw), ToolPresentation: &pres,
		})
	}

	preset := loadImagePreset(runtime.Config.DataDir(), storyCtx.Meta.ImageSettings.PresetID)
	altTitle := cmp.Or(strings.TrimSpace(storyCtx.Meta.Title), "互动图像")
	altText := fmt.Sprintf("%s 第 %d 轮互动图像", altTitle, turnIndex+1)
	if turnIndex < 0 {
		altText = altTitle + " 互动图像"
	}
	result, err := s.generateWithAgent(runtime, AgentGenerateRequest{
		CommandID: req.CommandID, Purpose: "interactive_image",
		SourceContext: interactiveImageSourceContext(storyCtx.Meta, storyCtx.Snapshot.Turns, turnIndex),
		SystemPrompt:  interactiveImageSystemPrompt(preset), ToolPrompt: preset.PromptForTargets(imagepreset.TargetToolRequest),
		SkillName: interactiveImageSkill, StoryID: storyID, BranchID: storyCtx.Snapshot.BranchID, TurnID: turn.ID, AltText: altText,
	})
	if err != nil {
		discardInteractiveImage(runtime.Workspace, result.InteractiveImage)
		if errors.Is(err, apptask.ErrCommandConflict) {
			return InteractiveGenerateResult{}, err
		}
		return InteractiveGenerateResult{}, fmt.Errorf("%w: %w", ErrExecution, cmp.Or(runtime.Context().Err(), err))
	}
	if result.InteractiveImage == nil {
		return InteractiveGenerateResult{}, fmt.Errorf("%w: %w", ErrExecution, result.MissingImageError())
	}
	if err := runtime.Context().Err(); err != nil {
		discardInteractiveImage(runtime.Workspace, result.InteractiveImage)
		return InteractiveGenerateResult{}, fmt.Errorf("%w: %w", ErrExecution, err)
	}
	if err := appendSuccess(result.InteractiveImage); err != nil {
		discardInteractiveImage(runtime.Workspace, result.InteractiveImage)
		return InteractiveGenerateResult{}, fmt.Errorf("%w: %w", ErrExecution, err)
	}
	return InteractiveGenerateResult{Enabled: true, Image: result.InteractiveImage}, nil
}

func discardInteractiveImage(workspace string, image *imageasset.InteractiveResult) {
	if image == nil || strings.TrimSpace(image.ImagePath) == "" || strings.TrimSpace(workspace) == "" {
		return
	}
	if err := assetstore.Discard(context.Background(), workspace, image.ImagePath); err != nil {
		slog.WarnContext(context.Background(), "[interactive-image] discard unreferenced image asset failed", "path", image.ImagePath, "error", err)
	}
}

func hasSettledInteractiveImage(events []interactive.DisplayEvent) bool {
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if strings.TrimSpace(ev.Role) != "tool_call" || strings.TrimSpace(ev.Status) != "success" {
			continue
		}
		if strings.TrimSpace(ev.Name) != interactiveImageToolName && strings.TrimSpace(ev.Content) != interactiveImageToolName {
			continue
		}
		var img imageasset.InteractiveResult
		if err := json.Unmarshal([]byte(ev.Result), &img); err == nil && strings.TrimSpace(img.ImagePath) != "" {
			return true
		}
	}
	return false
}

func interactiveImageTargetTurn(turns []interactive.TurnEvent, turnID string) (interactive.TurnEvent, int, error) {
	if turnID = strings.TrimSpace(turnID); turnID == "" {
		if len(turns) == 0 {
			return interactive.TurnEvent{}, -1, errors.New("interactive image target turn is required")
		}
		return turns[len(turns)-1], len(turns) - 1, nil
	}
	for i, turn := range turns {
		if turn.ID == turnID {
			return turn, i, nil
		}
	}
	return interactive.TurnEvent{}, -1, fmt.Errorf("interactive image target turn does not exist: %s", turnID)
}

func shouldGenerateInteractiveImage(settings interactive.StoryImageSettings, turns []interactive.TurnEvent, turnIndex int, source string, force bool) (bool, string) {
	if force || source != interactiveImageSourceAuto {
		return true, ""
	}
	if settings.Mode == "every_turn" {
		settings.Mode, settings.IntervalTurns = interactive.StoryImageModeInterval, 1
	}
	settings.Mode = cmp.Or(settings.Mode, interactive.StoryImageModeManual)
	if settings.IntervalTurns <= 0 {
		settings.IntervalTurns = 3
	}
	switch settings.Mode {
	case interactive.StoryImageModeManual:
		return false, "manual_mode"
	case interactive.StoryImageModeInterval:
		if turnIndex < 0 || turnIndex >= len(turns) {
			return false, "turn_not_found"
		}
		if (turnIndex+1)%settings.IntervalTurns == 0 {
			return true, ""
		}
		return false, "interval"
	default:
		return false, "disabled"
	}
}

func interactiveImageCommandProjection(events []interactive.DisplayEvent, eventID string) (*imageasset.InteractiveResult, bool, error) {
	eventID = strings.TrimSpace(eventID)
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if strings.TrimSpace(ev.ID) != eventID || strings.TrimSpace(ev.Role) != "tool_call" {
			continue
		}
		switch strings.TrimSpace(ev.Status) {
		case "success":
			var img imageasset.InteractiveResult
			if err := json.Unmarshal([]byte(ev.Result), &img); err != nil {
				return nil, true, fmt.Errorf("decode interactive image display result: %w", err)
			}
			if strings.TrimSpace(img.ImagePath) == "" {
				return nil, true, errors.New("interactive image display result has no image path")
			}
			return &img, true, nil
		case "error":
			var p struct {
				Message string `json:"message"`
				Error   string `json:"error"`
			}
			_ = json.Unmarshal([]byte(ev.Result), &p)
			return nil, true, errors.New(cmp.Or(strings.TrimSpace(p.Message), strings.TrimSpace(p.Error), "interactive image generation failed"))
		}
		return nil, false, nil
	}
	return nil, false, nil
}

func loadImagePreset(novaDir, id string) imagepreset.Preset {
	presetID := cmp.Or(imagepreset.NormalizeID(id), imagepreset.DefaultID)
	if strings.TrimSpace(novaDir) == "" {
		return imagepreset.DefaultPreset()
	}
	preset, err := imagepreset.NewLibrary(novaDir).Get(presetID)
	if err != nil {
		slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-image] load image preset failed id=%s err=%v; fallback=%s", presetID, err, imagepreset.DefaultID))
		return imagepreset.DefaultPreset()
	}
	return preset
}

func interactiveImageSystemPrompt(preset imagepreset.Preset) string {
	var sb strings.Builder
	sb.WriteString("This request is for an interactive-story image. Generate exactly one image from events already established in the interactive turns. Do not reveal future plot or rewrite the narrative prose.")
	if sys := strings.TrimSpace(preset.PromptForTargets(imagepreset.TargetAgentSystem)); sys != "" {
		sb.WriteString("\n\n## Image Preset\n\n")
		for _, kv := range [][2]string{{"ID", limitRunes(preset.ID, 120)}, {"Name", limitRunes(preset.Name, 120)}} {
			if kv[1] != "" {
				fmt.Fprintf(&sb, "- %s: %s\n", kv[0], kv[1])
			}
		}
		sb.WriteString("\n" + limitRunes(sys, imagepreset.MaxPromptChars))
	}
	return sb.String()
}

func interactiveImageSourceContext(meta interactive.StoryMeta, turns []interactive.TurnEvent, turnIndex int) string {
	var sb strings.Builder
	for _, kv := range [][2]string{{"Story title", meta.Title}, {"Story origin", meta.Origin}, {"Narrative style", meta.StoryTellerID}} {
		if v := limitRunes(kv[1], 600); v != "" {
			fmt.Fprintf(&sb, "- %s: %s\n", kv[0], v)
		}
	}
	if start := max(turnIndex-2, 0); start < turnIndex {
		sb.WriteString("\n## Preceding Turns\n\n")
		for i := start; i < turnIndex; i++ {
			fmt.Fprintf(&sb, "### Turn %d\nUser: %s\nNarrative: %s\n\n", i+1, limitRunes(turns[i].User, 600), limitRunes(turns[i].Narrative, 1200))
		}
	}
	if turnIndex >= 0 && turnIndex < len(turns) {
		turn := turns[turnIndex]
		fmt.Fprintf(&sb, "\n## Current Turn\n\nUser: %s\n\nNarrative: %s\n", limitRunes(turn.User, 800), limitRunes(turn.Narrative, 2400))
	}
	return strings.TrimSpace(sb.String())
}

func limitRunes(value string, limit int) string {
	value = strings.TrimSpace(value)
	if runes := []rune(value); len(runes) > limit {
		return string(runes[:max(limit, 0)])
	}
	return value
}
