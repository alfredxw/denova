// Package loreapp owns Project-scoped lore items, categories, index guide,
// classification, and material generation.
package loreapp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"denova/config"
	agentcontext "denova/internal/agents/context"
	imageapp "denova/internal/app/image"
	appsettings "denova/internal/app/settings"
	booklore "denova/internal/book/lore"
	imageasset "denova/internal/image/asset"
	imagepreset "denova/internal/image/preset"
	"denova/internal/speech"
)

const (
	classificationPreviewMaxBytes = 256 * 1024
	classificationBodyMaxBytes    = 8 * 1024
)

var ErrNoWorkspace = errors.New("no workspace is selected")

type ItemImageGenerateRequest struct {
	Mode          string `json:"mode,omitempty"`
	CommandID     string `json:"command_id,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	Instruction   string `json:"instruction,omitempty"`
	ImagePresetID string `json:"image_preset_id,omitempty"`
	ProfileID     string `json:"profile_id,omitempty"`
}

type ItemSpeechGenerateRequest struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type ClassificationPreviewRequest struct {
	ItemIDs []string `json:"item_ids,omitempty"`
	Mode    string   `json:"mode,omitempty"`
}

type ClassificationPreviewItem struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	CurrentType       string `json:"current_type"`
	CurrentTypeSource string `json:"current_type_source"`
	SuggestedType     string `json:"suggested_type"`
	Confidence        string `json:"confidence"`
	Reason            string `json:"reason,omitempty"`
	SuggestionSource  string `json:"suggestion_source"`
}

type ClassificationPreview struct {
	Revision string                      `json:"revision"`
	Mode     string                      `json:"mode"`
	Items    []ClassificationPreviewItem `json:"items"`
	Counts   map[string]int              `json:"counts"`
	Warning  string                      `json:"warning,omitempty"`
}

type ClassificationApplyRequest struct {
	Revision string                `json:"revision"`
	Changes  []booklore.TypeChange `json:"changes"`
}

type Host interface {
	WithLoreStore(context.Context, string, func(*booklore.Store) error) (string, error)
	ClassifyLoreItems(context.Context, string, []booklore.ClassificationInput) ([]booklore.ClassificationSuggestion, error)
}

type Service struct {
	host   Host
	images *imageapp.Service
}

func NewService(host Host, images *imageapp.Service) *Service {
	return &Service{host: host, images: images}
}

func storeCall[T any](s *Service, ctx context.Context, projectID string, fn func(*booklore.Store) (T, error)) (T, error) {
	var res T
	if s == nil || s.host == nil {
		return res, ErrNoWorkspace
	}
	_, err := s.host.WithLoreStore(ctx, projectID, func(store *booklore.Store) error {
		var fnErr error
		res, fnErr = fn(store)
		return fnErr
	})
	return res, err
}

func (s *Service) Items(ctx context.Context, projectID string) ([]booklore.Item, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) ([]booklore.Item, error) { return st.ListAll() })
}
func (s *Service) CreateItem(ctx context.Context, projectID string, input booklore.ItemInput) (booklore.Item, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) { return st.Create(input) })
}
func (s *Service) UpdateItem(ctx context.Context, projectID, id string, input booklore.ItemInput) (booklore.Item, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) { return st.Update(id, input) })
}
func (s *Service) DeleteItem(ctx context.Context, projectID, id string) error {
	_, err := storeCall(s, ctx, projectID, func(st *booklore.Store) (struct{}, error) { return struct{}{}, st.Delete(id) })
	return err
}
func (s *Service) Categories(ctx context.Context, projectID string) ([]booklore.Category, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) ([]booklore.Category, error) { return st.Categories() })
}
func (s *Service) MutateCategory(ctx context.Context, projectID string, input booklore.CategoryMutation) ([]booklore.Category, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) ([]booklore.Category, error) { return st.MutateCategory(input) })
}
func (s *Service) IndexGuide(ctx context.Context, projectID string) (booklore.IndexGuideSnapshot, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.IndexGuideSnapshot, error) { return st.IndexGuide() })
}
func (s *Service) UpdateIndexGuide(ctx context.Context, projectID string, input booklore.IndexGuideUpdate) (booklore.IndexGuideSnapshot, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.IndexGuideSnapshot, error) { return st.UpdateIndexGuide(input) })
}
func (s *Service) PreviewIndexGuide(ctx context.Context, projectID string, guide booklore.IndexGuide) (booklore.IndexPreview, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.IndexPreview, error) { return st.PreviewIndexGuide(guide) })
}
func (s *Service) UploadItemMaterial(ctx context.Context, projectID, id, filename string, data []byte) (booklore.Item, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) { return st.UploadMaterial(ctx, id, filename, data) })
}
func (s *Service) MaterialAssets(ctx context.Context, projectID string) ([]booklore.Asset, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) ([]booklore.Asset, error) { return st.Assets() })
}
func (s *Service) MutateMaterial(ctx context.Context, projectID, id string, mutation booklore.MaterialMutation) (booklore.Item, error) {
	item, err := storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) {
		if mutation.Op == "remote" || mutation.Op == "localize" {
			return st.RemoteMaterial(ctx, id, mutation)
		}
		return st.MutateMaterial(id, mutation)
	})
	if err != nil {
		slog.WarnContext(ctx, "[lore-material] mutation failed", "project_id", projectID, "item_id", id, "operation", mutation.Op, "error", err)
	}
	return item, err
}

func (s *Service) GenerateItemSpeech(ctx context.Context, projectID, id string, req ItemSpeechGenerateRequest, settings config.SpeechSettings) (booklore.Item, error) {
	item, err := storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) {
		if _, err := st.ReadAny(id); err != nil {
			return booklore.Item{}, err
		}
		text := strings.TrimSpace(req.Text)
		data, err := speech.Synthesize(ctx, settings, text)
		if err != nil {
			return booklore.Item{}, err
		}
		saved, err := st.SaveMaterial(ctx, id, booklore.MaterialFile{
			Filename: "speech.mp3", Data: data, Source: booklore.AssetSource{Kind: "generated"},
			Entry: booklore.MaterialEntry{Name: strings.TrimSpace(req.Name), Description: text},
		})
		if errors.Is(err, booklore.ErrMaterialInvalid) {
			return booklore.Item{}, speech.Audio
		}
		return saved, err
	})
	if err != nil {
		slog.WarnContext(ctx, "[lore-speech] generation failed", "project_id", projectID, "item_id", id, "error", err)
	}
	return item, err
}

func (s *Service) GenerateItemImage(ctx context.Context, projectID, id string, req ItemImageGenerateRequest) (booklore.Item, error) {
	if strings.TrimSpace(req.Mode) == "agent" {
		return s.generateItemImageWithAgent(ctx, projectID, id, req)
	}
	if s == nil || s.images == nil {
		return booklore.Item{}, ErrNoWorkspace
	}
	rt, err := s.images.AcquireProjectRuntime(ctx, projectID)
	if err != nil {
		return booklore.Item{}, err
	}
	defer rt.Release()

	cfg := rt.Config
	if layered, loadErr := config.LoadLayeredWithStartupConfigAt(cfg.DataDir(), rt.Workspace, config.ProjectConfigPath(cfg.ProjectStoreDir)); loadErr == nil {
		appsettings.ApplyLayered(&cfg, layered)
	} else {
		slog.ErrorContext(ctx, "[lore-image] load layered settings failed", "workspace", rt.Workspace, "error", loadErr)
	}
	store := booklore.NewStore(rt.Workspace)
	item, err := store.ReadAny(id)
	if err != nil {
		return booklore.Item{}, err
	}
	var preset imagepreset.Preset
	if strings.TrimSpace(req.Prompt) == "" {
		if preset, err = resolveImagePreset(cfg, req.ImagePresetID); err != nil {
			return booklore.Item{}, err
		}
	}
	generated, err := imageasset.NewService().GenerateLore(rt.Context(), &cfg, rt.BookService, imageasset.LoreGenerateRequest{
		Provenance: imageasset.ProvenanceDirectory, Item: item, Prompt: req.Prompt, Instruction: req.Instruction,
		ImagePresetID: preset.ID, ImagePresetPrompt: preset.PromptForTargets(imagepreset.TargetToolRequest), ProfileID: req.ProfileID,
	})
	if err != nil {
		return booklore.Item{}, err
	}
	if err := rt.Context().Err(); err != nil {
		imageasset.DiscardUnlinkedLore(ctx, store, generated)
		return booklore.Item{}, err
	}
	updated, err := store.AppendImage(item.ID, &generated)
	if err != nil {
		imageasset.DiscardUnlinkedLore(ctx, store, generated)
		return booklore.Item{}, err
	}
	slog.InfoContext(ctx, "[lore-image] generated", "item_id", updated.ID, "path", generated.ImagePath)
	return updated, nil
}

func (s *Service) generateItemImageWithAgent(ctx context.Context, projectID, id string, req ItemImageGenerateRequest) (booklore.Item, error) {
	if s == nil || s.images == nil {
		return booklore.Item{}, ErrNoWorkspace
	}
	item, err := storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) { return st.ReadAny(id) })
	if err != nil {
		return booklore.Item{}, err
	}
	prevPaths := make(map[string]bool, len(item.ResolvedMaterials))
	for _, m := range item.ResolvedMaterials {
		prevPaths[m.Path] = true
	}
	source, err := json.Marshal(struct {
		ItemID            string   `json:"item_id"`
		Type              string   `json:"type"`
		Name              string   `json:"name"`
		Tags              []string `json:"tags,omitempty"`
		BriefDescription  string   `json:"brief_description,omitempty"`
		Content           string   `json:"content,omitempty"`
		AdditionalRequest string   `json:"additional_user_requirements,omitempty"`
	}{item.ID, item.Type, item.Name, item.Tags, item.BriefDescription, item.Content, strings.TrimSpace(req.Instruction)})
	if err != nil {
		return booklore.Item{}, fmt.Errorf("encode lore image source context: %w", err)
	}
	result, err := s.images.GenerateProjectWithAgent(ctx, projectID, imageapp.AgentGenerateRequest{
		CommandID: req.CommandID, Purpose: "lore_item", LoreItemID: item.ID,
		SourceContext: string(source), ImagePresetID: req.ImagePresetID,
		SystemPrompt: "Generate exactly one recognizable visual reference for this lore item. Do not edit lore content and do not generate text, titles, watermarks, logos, UI panels, or QR codes.",
		AltText:      "Lore image: " + item.Name,
	})
	if err != nil {
		return booklore.Item{}, err
	}
	item, err = storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.Item, error) { return st.ReadAny(id) })
	if err != nil {
		return booklore.Item{}, err
	}
	if !slices.ContainsFunc(item.ResolvedMaterials, func(m booklore.Material) bool {
		return strings.HasPrefix(m.MIMEType, "image/") && !prevPaths[m.Path]
	}) {
		err := result.MissingImageError()
		slog.WarnContext(ctx, "[lore-image] Image Agent completed without a new lore image", "project_id", projectID, "item_id", item.ID, "command_id", req.CommandID, "error", err)
		return booklore.Item{}, err
	}
	return item, nil
}

func (s *Service) ClassifyItems(ctx context.Context, projectID string, inputs []booklore.ClassificationInput) ([]booklore.ClassificationSuggestion, error) {
	if s == nil || s.host == nil {
		return nil, ErrNoWorkspace
	}
	return s.host.ClassifyLoreItems(ctx, projectID, inputs)
}

func (s *Service) PreviewClassification(ctx context.Context, projectID string, req ClassificationPreviewRequest) (ClassificationPreview, error) {
	if s == nil || s.images == nil || s.host == nil {
		return ClassificationPreview{}, ErrNoWorkspace
	}
	rt, err := s.images.AcquireProjectRuntime(ctx, projectID)
	if err != nil {
		return ClassificationPreview{}, err
	}
	defer rt.Release()

	store := booklore.NewStore(rt.Workspace)
	items, err := store.ListAll()
	if err != nil {
		return ClassificationPreview{}, err
	}
	revision, err := store.AllRevision()
	if err != nil {
		return ClassificationPreview{}, err
	}
	categories, err := store.Categories()
	if err != nil {
		return ClassificationPreview{}, err
	}
	wanted := make(map[string]struct{}, len(req.ItemIDs))
	for _, id := range req.ItemIDs {
		if id = strings.TrimSpace(id); id != "" {
			wanted[id] = struct{}{}
		}
	}
	mode := booklore.ClassificationModeHeuristic
	if strings.EqualFold(strings.TrimSpace(req.Mode), booklore.ClassificationModeSemantic) {
		mode = booklore.ClassificationModeSemantic
	}
	preview := ClassificationPreview{Revision: revision, Mode: mode, Items: make([]ClassificationPreviewItem, 0, len(items)), Counts: make(map[string]int)}
	var semanticInputs []booklore.ClassificationInput
	indexByID := make(map[string]int, len(items))
	usedBytes, semanticEligible := 2, 0
	for _, item := range items {
		if len(wanted) > 0 {
			if _, ok := wanted[item.ID]; !ok {
				continue
			}
		}
		content, _ := agentcontext.TrimUTF8Bytes(item.Content, classificationBodyMaxBytes)
		input := booklore.ClassificationInput{ID: item.ID, Name: item.Name, Tags: slices.Clone(item.Tags), Keywords: slices.Clone(item.Keywords), BriefDescription: item.BriefDescription, Content: content, CurrentType: item.Type}
		sug := booklore.ClassifyItemHeuristic(input)
		if !booklore.HasCategory(categories, sug.Type) || !booklore.HasCategory(booklore.DefaultCategories(), item.Type) {
			sug.Type, sug.Confidence = item.Type, booklore.ClassificationConfidenceLow
		}
		indexByID[item.ID] = len(preview.Items)
		preview.Items = append(preview.Items, ClassificationPreviewItem{
			ID: item.ID, Name: item.Name, CurrentType: item.Type, CurrentTypeSource: item.TypeSource,
			SuggestedType: sug.Type, Confidence: sug.Confidence, Reason: sug.Reason, SuggestionSource: booklore.TypeSourceHeuristic,
		})
		if mode != booklore.ClassificationModeSemantic {
			continue
		}
		semanticEligible++
		encoded, err := json.Marshal(input)
		if err != nil {
			return ClassificationPreview{}, err
		}
		if usedBytes+len(encoded)+1 <= classificationPreviewMaxBytes {
			usedBytes += len(encoded) + 1
			semanticInputs = append(semanticInputs, input)
		}
	}
	if mode == booklore.ClassificationModeSemantic && len(semanticInputs) > 0 {
		if suggestions, err := s.host.ClassifyLoreItems(rt.Context(), projectID, semanticInputs); err != nil {
			preview.Warning = "Semantic classification is temporarily unavailable; local name analysis is shown. / 语义分类暂时不可用，当前展示本地名称分析结果：" + err.Error()
		} else {
			for _, sug := range suggestions {
				if idx, ok := indexByID[strings.TrimSpace(sug.ID)]; ok && booklore.HasCategory(categories, sug.Type) {
					preview.Items[idx].SuggestedType, preview.Items[idx].Confidence = sug.Type, sug.Confidence
					preview.Items[idx].Reason, preview.Items[idx].SuggestionSource = sug.Reason, booklore.TypeSourceSemantic
				}
			}
		}
	}
	if mode == booklore.ClassificationModeSemantic {
		if omitted := semanticEligible - len(semanticInputs); omitted > 0 && preview.Warning == "" {
			preview.Warning = fmt.Sprintf("Classification input reached the %d KiB limit; %d items keep local analysis results. / 分类输入达到 %d KiB 上限；%d 条保留本地分析结果",
				classificationPreviewMaxBytes/1024, omitted, classificationPreviewMaxBytes/1024, omitted)
		}
	}
	for _, item := range preview.Items {
		preview.Counts[item.SuggestedType]++
	}
	return preview, nil
}

func (s *Service) ApplyClassification(ctx context.Context, projectID string, req ClassificationApplyRequest) (booklore.TypeApplyResult, error) {
	return storeCall(s, ctx, projectID, func(st *booklore.Store) (booklore.TypeApplyResult, error) {
		return st.ApplyTypeChanges(req.Revision, req.Changes)
	})
}

func resolveImagePreset(cfg config.Config, requestedID string) (imagepreset.Preset, error) {
	presetID := cmp.Or(imagepreset.NormalizeID(requestedID), imagepreset.NormalizeID(cfg.IDEImagePresetID), imagepreset.DefaultID)
	if strings.TrimSpace(cfg.DataDir()) == "" {
		return imagepreset.DefaultPreset(), nil
	}
	return imagepreset.NewLibrary(cfg.DataDir()).Get(presetID)
}
