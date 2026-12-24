package tools

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	"denova/internal/assetstore"
	"denova/internal/book"
	booklore "denova/internal/book/lore"
	imageasset "denova/internal/image/asset"
	imagegen "denova/internal/image/generation"
	imageprompting "denova/internal/image/prompting"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

const (
	GenerateImageToolName       = "generate_image"
	generatedImageResultSchema  = "generated_image.v1"
	generatedImageReceiptSchema = "generated_image.receipt.v1"
)

type (
	generateImageInput struct {
		Purpose      string               `json:"purpose,omitempty" jsonschema:"description=Image purpose. Leave empty or use general for ordinary images; use chapter_illustration for chapter art; use interactive_image for interactive art; use book_cover for the canonical book cover; use lore_item for one lore item."`
		TargetPath   string               `json:"target_path,omitempty" jsonschema:"description=Related workspace-relative path. For chapter illustrations, provide a chapter path such as chapters/001.md; ordinary images may omit it."`
		LoreItemID   string               `json:"lore_item_id,omitempty" jsonschema:"description=Exact lore item ID; required only when purpose=lore_item."`
		LoreCover    booklore.CoverPolicy `json:"lore_cover,omitempty" jsonschema:"enum=if_missing,description=Only for purpose=lore_item. Use if_missing when the user requests a cover: attach the generated image and set it as cover only if the item still has no cover. Omit to preserve the cover. Existing images and text are always retained."`
		StoryID      string               `json:"story_id,omitempty" jsonschema:"description=Story ID for an interactive image; provide only when purpose=interactive_image."`
		BranchID     string               `json:"branch_id,omitempty" jsonschema:"description=Branch ID for an interactive image; provide only when purpose=interactive_image."`
		TurnID       string               `json:"turn_id,omitempty" jsonschema:"description=Turn ID for an interactive image; provide only when purpose=interactive_image."`
		Prompt       string               `json:"prompt" jsonschema:"required,description=Complete visual prompt for the image model, including subject, scene, composition, style, lighting, mood, and text or watermarks to avoid."`
		AltText      string               `json:"alt_text,omitempty" jsonschema:"description=Markdown image alt text; generated from the chapter name when omitted."`
		N            int                  `json:"n,omitempty" jsonschema:"description=Number of images. Ordinary images accept 1 to 10; chapter illustrations and interactive images always generate one."`
		Size         string               `json:"size,omitempty" jsonschema:"description=Optional image dimensions such as 1024x1024. Support depends on the selected provider."`
		AspectRatio  string               `json:"aspect_ratio,omitempty" jsonschema:"description=Optional aspect ratio such as 1:1, 16:9, or 9:16. The provider chooses the nearest supported ratio when needed."`
		Resolution   string               `json:"resolution,omitempty" jsonschema:"description=Optional provider resolution tier such as 1K or 2K."`
		Quality      string               `json:"quality,omitempty" jsonschema:"description=Optional image quality, such as auto, standard, hd, low, medium, or high."`
		OutputFormat string               `json:"output_format,omitempty" jsonschema:"description=Optional output format: png, jpeg, or webp."`
	}
	generatedImageToolFailure struct {
		Index   int    `json:"index"`
		Path    string `json:"path,omitempty"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	generatedImageToolImage struct {
		Path          string `json:"path"`
		MetaPath      string `json:"meta_path,omitempty"`
		Markdown      string `json:"markdown,omitempty"`
		AltText       string `json:"alt_text,omitempty"`
		MIMEType      string `json:"mime_type,omitempty"`
		SizeBytes     int    `json:"size_bytes,omitempty"`
		RevisedPrompt string `json:"revised_prompt,omitempty"`
	}
	generatedImageToolResult struct {
		Schema       string                      `json:"schema"`
		Status       string                      `json:"status"`
		Purpose      string                      `json:"purpose,omitempty"`
		TargetPath   string                      `json:"target_path,omitempty"`
		ProfileID    string                      `json:"profile_id,omitempty"`
		Provider     string                      `json:"provider,omitempty"`
		Model        string                      `json:"model,omitempty"`
		Size         string                      `json:"size,omitempty"`
		Quality      string                      `json:"quality,omitempty"`
		OutputFormat string                      `json:"output_format,omitempty"`
		CreatedAt    string                      `json:"created_at,omitempty"`
		Images       []generatedImageToolImage   `json:"images"`
		Failures     []generatedImageToolFailure `json:"failures,omitempty"`
	}
)

func newIllustrationTools(cfg *config.Config) ([]agenttool.ToolDefinition, error) {
	if cfg == nil {
		return nil, nil
	}
	ws := strings.TrimSpace(cfg.Workspace)
	desc := imageprompting.Append(
		"Generate images with the selected image-provider profile and save them to the workspace. Ordinary images go to assets/writing/. With purpose=chapter_illustration, generate one spoiler-free illustration from the chapter at target_path and save it under assets/writing/. With purpose=interactive_image, story_id, branch_id, and turn_id are required. With purpose=book_cover, replace the canonical book cover. With purpose=lore_item, lore_item_id is required and the generated asset is attached to that exact item. Provider-specific options are validated by the configured adapter. The `prompt` argument must be the complete final prompt for the image model. Denova forwards it unchanged and does not add a negative prompt. Generate each requested lore item with a separate tool call so failures remain independent.",
		imageprompting.ToolPromptContext(cfg), imageprompting.SelectedGuide(cfg),
	)
	def, err := defineInferredTool(GenerateImageToolName, desc,
		WorkspaceWriteDescriptor(agenttool.ToolSourceImage, config.AgentToolImageGeneration, agenttool.ToolRecoveryNonIdempotent),
		func(ctx context.Context, in generateImageInput) (agentschema.ToolResult, error) {
			if ws == "" {
				return agentschema.ToolResult{}, fmt.Errorf("cannot generate an image because the current workspace is unavailable")
			}
			bs, svc := book.NewService(ws), imageasset.NewService()
			var val any
			var err error
			switch normalizeGenerateImagePurpose(in.Purpose) {
			case "chapter_illustration":
				val, err = svc.GenerateIllustration(ctx, cfg, bs, imageasset.IllustrationGenerateRequest{
					ChapterPath: in.TargetPath, Prompt: in.Prompt, AltText: in.AltText,
					Size: in.Size, AspectRatio: in.AspectRatio, Resolution: in.Resolution, Quality: in.Quality, OutputFormat: in.OutputFormat,
				})
			case "interactive_image":
				val, err = svc.GenerateInteractive(ctx, cfg, bs, imageasset.InteractiveGenerateRequest{
					StoryID: in.StoryID, BranchID: in.BranchID, TurnID: in.TurnID, Prompt: in.Prompt, AltText: in.AltText,
					Size: in.Size, AspectRatio: in.AspectRatio, Resolution: in.Resolution, Quality: in.Quality, OutputFormat: in.OutputFormat,
				})
			case "book_cover":
				val, err = svc.GenerateCover(ctx, cfg, bs, imageasset.CoverGenerateRequest{Prompt: in.Prompt})
			case "lore_item":
				val, err = generateLoreImageForTool(ctx, svc, cfg, bs, in)
			default:
				val, err = generateGeneralImageForTool(ctx, cfg, bs, in)
			}
			if err != nil {
				return agentschema.ToolResult{}, err
			}
			return newGeneratedImageToolResult(val)
		})
	return []agenttool.ToolDefinition{def}, err
}

func newGeneratedImageToolResult(value any) (agentschema.ToolResult, error) {
	content, err := json.Marshal(value)
	var raw map[string]any
	if err == nil {
		err = json.Unmarshal(content, &raw)
	}
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("encode generated image result: %w", err)
	}
	delete(raw, "revised_prompt")
	raw["result_schema"], raw["schema"] = raw["schema"], generatedImageReceiptSchema
	var target, purpose, pathKey string
	switch v := value.(type) {
	case generatedImageToolResult:
		if imgs, ok := raw["images"].([]any); ok {
			for _, it := range imgs {
				if m, ok := it.(map[string]any); ok {
					delete(m, "revised_prompt")
				}
			}
		}
		if len(v.Images) > 0 {
			target = v.Images[0].Path
		}
	case imageasset.IllustrationResult:
		purpose, pathKey, target = "chapter_illustration", "image_path", v.ImagePath
	case imageasset.InteractiveResult:
		purpose, pathKey, target = "interactive_image", "image_path", v.ImagePath
	case imageasset.CoverResult:
		purpose, pathKey, target = "book_cover", "cover_path", v.SourcePath
	default:
		return agentschema.ToolResult{}, fmt.Errorf("unsupported generated image result %T", value)
	}
	if pathKey != "" {
		raw["status"], raw["purpose"] = "success", purpose
		img := map[string]any{"path": raw[pathKey]}
		delete(raw, pathKey)
		for _, k := range strings.Fields("meta_path markdown alt_text mime_type size_bytes") {
			if val, ok := raw[k]; ok {
				img[k] = val
				delete(raw, k)
			}
		}
		raw["images"] = []any{img}
	}
	return textDetailsToolResult(string(content), raw, target)
}

func generateLoreImageForTool(ctx context.Context, svc *imageasset.Service, cfg *config.Config, bs *book.Service, in generateImageInput) (generatedImageToolResult, error) {
	if in.LoreCover != booklore.CoverPreserve && in.LoreCover != booklore.CoverIfMissing {
		return generatedImageToolResult{}, fmt.Errorf("unsupported lore_cover: %s", in.LoreCover)
	}
	id := strings.TrimSpace(in.LoreItemID)
	if id == "" {
		return generatedImageToolResult{}, fmt.Errorf("lore_item_id is required when purpose=lore_item")
	}
	store := booklore.NewStore(bs.Workspace())
	item, err := store.ReadAny(id)
	if err != nil {
		return generatedImageToolResult{}, err
	}
	gen, err := svc.GenerateLore(ctx, cfg, bs, imageasset.LoreGenerateRequest{Item: item, Prompt: in.Prompt, Size: in.Size, Quality: in.Quality, OutputFormat: in.OutputFormat})
	if err != nil {
		return generatedImageToolResult{}, err
	}
	if _, err := store.AppendImageWithCover(item.ID, &gen, in.LoreCover); err != nil {
		imageasset.DiscardUnlinkedLore(ctx, store, gen)
		return generatedImageToolResult{}, err
	}
	return generatedImageToolResult{
		Schema: generatedImageResultSchema, Status: "success", Purpose: "lore_item", TargetPath: "lore/" + item.ID,
		ProfileID: gen.ProfileID, Provider: gen.Provider, Model: gen.Model, Size: gen.Size, Quality: gen.Quality, OutputFormat: gen.OutputFormat, CreatedAt: gen.CreatedAt,
		Images: []generatedImageToolImage{{Path: gen.ImagePath, MetaPath: gen.MetaPath, AltText: gen.AltText, MIMEType: gen.MIMEType, SizeBytes: gen.SizeBytes, RevisedPrompt: gen.RevisedPrompt}},
	}, nil
}

func generateGeneralImageForTool(ctx context.Context, cfg *config.Config, bs *book.Service, in generateImageInput) (generatedImageToolResult, error) {
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return generatedImageToolResult{}, imagegen.ErrPromptRequired
	}
	gen, err := imagegen.NewService().Generate(ctx, cfg, imagegen.GenerateRequest{
		Prompt: prompt, N: cmp.Or(in.N, 1), Size: strings.TrimSpace(in.Size), AspectRatio: strings.TrimSpace(in.AspectRatio),
		Resolution: strings.TrimSpace(in.Resolution), Quality: strings.TrimSpace(in.Quality), OutputFormat: strings.TrimSpace(in.OutputFormat),
	})
	if err != nil {
		return generatedImageToolResult{}, err
	}
	res := generatedImageToolResult{
		Schema: generatedImageResultSchema, Status: "success", Purpose: normalizeGenerateImagePurpose(in.Purpose),
		TargetPath: filepath.ToSlash(strings.TrimSpace(in.TargetPath)),
		ProfileID:  gen.ProfileID, Provider: gen.Provider, Model: gen.Model, Size: gen.Size, Quality: gen.Quality, OutputFormat: gen.OutputFormat, CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Images: make([]generatedImageToolImage, 0, len(gen.Images)),
	}
	for _, f := range gen.Failures {
		res.Failures = append(res.Failures, generatedImageToolFailure{Index: f.Index, Code: f.Code, Message: f.Message})
	}
	alt := cmp.Or(strings.TrimSpace(in.AltText), "Generated image")
	escapedAlt := strings.ReplaceAll(strings.ReplaceAll(alt, "\\", "\\\\"), "]", "\\]")
	for i, img := range gen.Images {
		ext := normalizeGeneratedImageExtension(img.Extension, gen.OutputFormat, in.OutputFormat)
		switch {
		case len(img.Data) == 0:
			res.Failures = append(res.Failures, generatedImageToolFailure{Index: i, Code: "empty_image", Message: "The image provider returned an empty image."})
		case ext == "":
			res.Failures = append(res.Failures, generatedImageToolFailure{Index: i, Code: "unknown_format", Message: "The generated image format is unknown."})
		default:
			res.OutputFormat = cmp.Or(res.OutputFormat, ext)
			p := assetstore.NewPath(assetstore.Writing, ext)
			if err := assetstore.Save(context.Background(), bs.Workspace(), assetstore.File{Path: p, Data: img.Data}); err != nil {
				res.Failures = append(res.Failures, generatedImageToolFailure{i, p, "save_failed", fmt.Sprintf("Failed to save generated image: %v", err)})
				slog.ErrorContext(context.Background(), fmt.Sprintf("[image-tool] generated image save failed index=%d path=%s err=%v", i, p, err))
				continue
			}
			res.Images = append(res.Images, generatedImageToolImage{Path: p, Markdown: fmt.Sprintf("![%s](%s)", escapedAlt, p), AltText: alt, MIMEType: img.MIMEType, SizeBytes: len(img.Data), RevisedPrompt: img.RevisedPrompt})
			slog.InfoContext(context.Background(), fmt.Sprintf("[image-tool] generated image saved index=%d path=%s bytes=%d", i, p, len(img.Data)))
		}
	}
	if len(res.Images) == 0 {
		if len(res.Failures) == 0 {
			return generatedImageToolResult{}, fmt.Errorf("the image provider returned no images")
		}
		return generatedImageToolResult{}, fmt.Errorf("all generated images failed: %s", res.Failures[0].Message)
	}
	if len(res.Failures) > 0 {
		res.Status = "partial"
	}
	return res, nil
}

func extractImageToolBody(toolName, content string) (string, bool) {
	if n := normalizeToolName(toolName); n != GenerateImageToolName && n != "generate_chapter_illustration" {
		return "", false
	}
	body, _, _ := strings.Cut(strings.TrimSpace(content), "\n\n[Denova tool result metadata]")
	body = strings.TrimSpace(body)
	return body, body != ""
}

func decodeImageResult[T any](toolName, content, targetSchema string, requirePath bool) (*T, error) {
	body, ok := extractImageToolBody(toolName, content)
	if !ok {
		return nil, nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		return nil, err
	}
	if raw["schema"] == generatedImageReceiptSchema {
		imgs, _ := raw["images"].([]any)
		if raw["result_schema"] != targetSchema || len(imgs) == 0 {
			return nil, nil
		}
		img, _ := imgs[0].(map[string]any)
		p, _ := img["path"].(string)
		if requirePath && strings.TrimSpace(p) == "" {
			return nil, nil
		}
		maps.Copy(raw, img)
		raw["schema"], raw["image_path"], raw["cover_path"] = raw["result_schema"], p, p
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, err
		}
		body = string(b)
	} else if raw["schema"] != targetSchema {
		return nil, nil
	}
	var out T
	return &out, json.Unmarshal([]byte(body), &out)
}

func ParseChapterIllustrationResult(toolName, content string) (*imageasset.IllustrationResult, error) {
	return decodeImageResult[imageasset.IllustrationResult](toolName, content, imageasset.IllustrationResultSchema, true)
}

func ParseInteractiveImageResult(toolName, content string) (*imageasset.InteractiveResult, error) {
	return decodeImageResult[imageasset.InteractiveResult](toolName, content, imageasset.InteractiveResultSchema, true)
}

func ParseBookCoverResult(toolName, content string) (*imageasset.CoverResult, error) {
	return decodeImageResult[imageasset.CoverResult](toolName, content, imageasset.CoverResultSchema, false)
}

func ParseGeneratedImageTarget(toolName, content string) string {
	body, ok := extractImageToolBody(toolName, content)
	if !ok {
		return ""
	}
	var rec struct {
		Schema       string                  `json:"schema"`
		ResultSchema string                  `json:"result_schema"`
		SourcePath   string                  `json:"source_path"`
		ImagePath    string                  `json:"image_path"`
		Images       []struct{ Path string } `json:"images"`
	}
	if json.Unmarshal([]byte(body), &rec) != nil {
		return ""
	}
	switch rec.Schema {
	case generatedImageReceiptSchema, generatedImageResultSchema:
		if rec.ResultSchema == imageasset.CoverResultSchema {
			return strings.TrimSpace(rec.SourcePath)
		}
		if len(rec.Images) > 0 {
			return strings.TrimSpace(rec.Images[0].Path)
		}
	case imageasset.IllustrationResultSchema, imageasset.InteractiveResultSchema:
		return strings.TrimSpace(rec.ImagePath)
	}
	return ""
}

func normalizeGenerateImagePurpose(p string) string {
	if p = strings.ToLower(strings.TrimSpace(p)); p == "general" {
		return ""
	}
	return p
}

func normalizeGeneratedImageExtension(values ...string) string {
	for _, v := range values {
		switch v = strings.ToLower(strings.Trim(strings.TrimSpace(v), ".")); v {
		case "jpg":
			return "jpeg"
		case "jpeg", "png", "webp":
			return v
		}
	}
	return ""
}
