package imageapp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	apptask "denova/internal/app/task"
	imageasset "denova/internal/image/asset"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"

	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	interactiveImageToolName     = "generate_interactive_image"
	interactiveImageSkill        = "interactive-image"
	interactiveImageSourceAuto   = "auto"
	interactiveImageSourceManual = "manual"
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
	source := interactiveImageSourceManual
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
	if !req.Force {
		for i := len(turn.DisplayEvents) - 1; i >= 0; i-- {
			if strings.TrimSpace(turn.DisplayEvents[i].Name) == interactiveImageToolName || strings.TrimSpace(turn.DisplayEvents[i].Content) == interactiveImageToolName {
				return InteractiveGenerateResult{Enabled: true, Skipped: true, SkippedReason: "already_exists"}, nil
			}
		}
	}

	argsRaw, _ := json.Marshal(map[string]any{"command_id": req.CommandID, "source": source, "force": req.Force})
	argsJSON := string(argsRaw)
	appendEvent := func(status, result string) error {
		pres := agenttool.UniformToolPresentation(agenttool.ToolPresentationInteractiveMedia)
		return store.AppendTurnDisplayEvent(storyID, storyCtx.Snapshot.BranchID, turn.ID, interactive.DisplayEvent{
			ID: eventID, Role: "tool_call", Content: interactiveImageToolName, Name: interactiveImageToolName,
			Status: status, Args: argsJSON, Result: result, ToolPresentation: &pres,
		})
	}
	appendErr := func(cause error) error {
		msg := "interactive image generation failed"
		if cause != nil && strings.TrimSpace(cause.Error()) != "" {
			msg = cause.Error()
		}
		raw, _ := json.Marshal(map[string]string{"schema": "interactive_image_error.v1", "error": msg})
		_ = appendEvent("error", string(raw))
		return fmt.Errorf("%w: %v", ErrExecution, cause)
	}
	appendSuccess := func(image *imageasset.InteractiveResult) error {
		if image == nil {
			return fmt.Errorf("image Agent returned no interactive image")
		}
		raw, err := json.Marshal(image)
		if err != nil {
			return err
		}
		return appendEvent("success", string(raw))
	}

	preset := loadImagePreset(runtime.Config.DataDir(), storyCtx.Meta.ImageSettings.PresetID)
	altTitle := firstNonEmpty(storyCtx.Meta.Title, "互动图像")
	altText := altTitle + " 互动图像"
	if turnIndex >= 0 {
		altText = fmt.Sprintf("%s 第 %d 轮互动图像", altTitle, turnIndex+1)
	}
	result, err := s.generateWithAgentUsingHooks(runtime, AgentGenerateRequest{
		CommandID: req.CommandID, Purpose: "interactive_image",
		SourceContext: interactiveImageSourceContext(storyCtx.Meta, storyCtx.Snapshot.Turns, turnIndex),
		SystemPrompt:  interactiveImageSystemPrompt(preset), ToolPrompt: preset.PromptForTargets(imagepreset.TargetToolRequest),
		SkillName: interactiveImageSkill, StoryID: storyID, BranchID: storyCtx.Snapshot.BranchID, TurnID: turn.ID, AltText: altText,
	}, imageAgentRunHooks{
		OnAccepted:         func() error { return appendEvent("running", "") },
		OnInteractiveImage: appendSuccess,
	})
	if err != nil {
		if errors.Is(err, apptask.ErrCommandConflict) {
			return InteractiveGenerateResult{}, err
		}
		if runtime.Context().Err() != nil {
			err = runtime.Context().Err()
		}
		return InteractiveGenerateResult{}, appendErr(err)
	}
	if result.InteractiveImage == nil {
		return InteractiveGenerateResult{}, appendErr(fmt.Errorf("image Agent returned no interactive image"))
	}
	if err := runtime.Context().Err(); err != nil {
		return InteractiveGenerateResult{}, fmt.Errorf("%w: %v", ErrExecution, err)
	}
	if err := appendSuccess(result.InteractiveImage); err != nil {
		return InteractiveGenerateResult{}, fmt.Errorf("%w: %v", ErrExecution, err)
	}
	return InteractiveGenerateResult{Enabled: true, Image: result.InteractiveImage}, nil
}

func interactiveImageTargetTurn(turns []interactive.TurnEvent, turnID string) (interactive.TurnEvent, int, error) {
	if turnID = strings.TrimSpace(turnID); turnID == "" {
		if len(turns) == 0 {
			return interactive.TurnEvent{}, -1, fmt.Errorf("interactive image target turn is required")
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
	if settings.Mode == "" {
		settings.Mode = interactive.StoryImageModeManual
	}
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
				return nil, true, fmt.Errorf("interactive image display result has no image path")
			}
			return &img, true, nil
		case "error":
			var p struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal([]byte(ev.Result), &p)
			return nil, true, errors.New(firstNonEmpty(p.Error, "interactive image generation failed"))
		}
		return nil, false, nil
	}
	return nil, false, nil
}

func loadImagePreset(novaDir, id string) imagepreset.Preset {
	presetID := firstNonEmpty(imagepreset.NormalizeID(id), imagepreset.DefaultID)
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
		if v := limitInteractiveImageRunes(preset.ID, 120); v != "" {
			fmt.Fprintf(&sb, "- ID: %s\n", v)
		}
		if v := limitInteractiveImageRunes(preset.Name, 120); v != "" {
			fmt.Fprintf(&sb, "- Name: %s\n", v)
		}
		sb.WriteString("\n" + limitInteractiveImageRunes(sys, imagepreset.MaxPromptChars))
	}
	return sb.String()
}

func interactiveImageSourceContext(meta interactive.StoryMeta, turns []interactive.TurnEvent, turnIndex int) string {
	var sb strings.Builder
	for _, kv := range [][2]string{{"Story title", meta.Title}, {"Story origin", meta.Origin}, {"Narrative style", meta.StoryTellerID}} {
		if v := limitInteractiveImageRunes(kv[1], 600); v != "" {
			fmt.Fprintf(&sb, "- %s: %s\n", kv[0], v)
		}
	}
	if start := max(turnIndex-2, 0); start < turnIndex {
		sb.WriteString("\n## Preceding Turns\n\n")
		for i := start; i < turnIndex; i++ {
			fmt.Fprintf(&sb, "### Turn %d\nUser: %s\nNarrative: %s\n\n", i+1, limitInteractiveImageRunes(turns[i].User, 600), limitInteractiveImageRunes(turns[i].Narrative, 1200))
		}
	}
	if turnIndex >= 0 && turnIndex < len(turns) {
		turn := turns[turnIndex]
		fmt.Fprintf(&sb, "\n## Current Turn\n\nUser: %s\n\nNarrative: %s\n", limitInteractiveImageRunes(turn.User, 800), limitInteractiveImageRunes(turn.Narrative, 2400))
	}
	return strings.TrimSpace(sb.String())
}

func limitInteractiveImageRunes(value string, limit int) string {
	if value = strings.TrimSpace(value); limit <= 0 || value == "" {
		return ""
	}
	if runes := []rune(value); len(runes) > limit {
		return string(runes[:limit])
	}
	return value
}
