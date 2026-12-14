package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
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
	GenerateImageToolName                   = "generate_image"
	generateChapterIllustrationToolName     = "generate_chapter_illustration"
	generatedImageResultSchema              = "generated_image.v1"
	generatedImageReceiptSchema             = "generated_image.receipt.v1"
	generateImagePurposeChapterIllustration = "chapter_illustration"
	generateImagePurposeInteractiveImage    = "interactive_image"
	generateImagePurposeBookCover           = "book_cover"
	generateImagePurposeLoreItem            = "lore_item"
	generateImageDefaultAltText             = "Generated image"
)

type generateImageInput struct {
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

type generatedImageMeta struct {
	ProfileID    string `json:"profile_id,omitempty"`
	Provider     string `json:"provider,omitempty"`
	Model        string `json:"model,omitempty"`
	Size         string `json:"size,omitempty"`
	Quality      string `json:"quality,omitempty"`
	OutputFormat string `json:"output_format,omitempty"`
	CreatedAt    string `json:"created_at,omitempty"`
}

type generatedImageToolFailure struct {
	Index   int    `json:"index"`
	Path    string `json:"path,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

type generatedImageReceiptFile struct {
	Path      string `json:"path"`
	MetaPath  string `json:"meta_path,omitempty"`
	Markdown  string `json:"markdown,omitempty"`
	AltText   string `json:"alt_text,omitempty"`
	MIMEType  string `json:"mime_type,omitempty"`
	SizeBytes int    `json:"size_bytes,omitempty"`
}

type generatedImageToolImage struct {
	generatedImageReceiptFile
	RevisedPrompt string `json:"revised_prompt,omitempty"`
}

type generatedImageToolResult struct {
	Schema     string `json:"schema"`
	Status     string `json:"status"`
	Purpose    string `json:"purpose,omitempty"`
	TargetPath string `json:"target_path,omitempty"`
	generatedImageMeta
	Images   []generatedImageToolImage   `json:"images"`
	Failures []generatedImageToolFailure `json:"failures,omitempty"`
}

type generatedImageReceiptDetails struct {
	Schema         string `json:"schema"`
	ResultSchema   string `json:"result_schema"`
	Status         string `json:"status"`
	Purpose        string `json:"purpose,omitempty"`
	TargetPath     string `json:"target_path,omitempty"`
	ChapterPath    string `json:"chapter_path,omitempty"`
	StoryID        string `json:"story_id,omitempty"`
	BranchID       string `json:"branch_id,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
	SourcePath     string `json:"source_path,omitempty"`
	BackupPath     string `json:"backup_path,omitempty"`
	CoverUpdatedAt string `json:"cover_updated_at,omitempty"`
	generatedImageMeta
	Images   []generatedImageReceiptFile `json:"images"`
	Failures []generatedImageToolFailure `json:"failures,omitempty"`
}

func newIllustrationTools(cfg *config.Config) ([]agenttool.ToolDefinition, error) {
	if cfg == nil {
		return nil, nil
	}
	ws := strings.TrimSpace(cfg.Workspace)
	desc := imageprompting.Append(
		"Generate images with the selected image-provider profile and save them to the workspace. Ordinary images go to assets/writing/. With purpose=chapter_illustration, generate one spoiler-free illustration from the chapter at target_path and save it under assets/writing/. With purpose=interactive_image, story_id, branch_id, and turn_id are required. With purpose=book_cover, replace the canonical book cover. With purpose=lore_item, lore_item_id is required and the generated asset is attached to that exact item. Provider-specific options are validated by the configured adapter. The `prompt` argument must be the complete final prompt for the image model. Denova forwards it unchanged and does not add a negative prompt. Generate each requested lore item with a separate tool call so failures remain independent.",
		imageprompting.ToolPromptContext(cfg), imageprompting.SelectedGuide(cfg),
	)
	t, err := agenttool.InferTool(GenerateImageToolName, desc, func(ctx context.Context, in generateImageInput) (agentschema.ToolResult, error) {
		if ws == "" {
			return agentschema.ToolResult{}, fmt.Errorf("cannot generate an image because the current workspace is unavailable")
		}
		val, err := generateImageForTool(ctx, cfg, book.NewService(ws), in)
		if err != nil {
			return agentschema.ToolResult{}, err
		}
		return newGeneratedImageToolResult(val)
	})
	if err != nil {
		return nil, err
	}
	def, err := Define(t, WorkspaceWriteDescriptor(ToolSourceImage, config.AgentToolImageGeneration, agenttool.ToolRecoveryNonIdempotent))
	return []agenttool.ToolDefinition{def}, err
}

func newGeneratedImageToolResult(value any) (agentschema.ToolResult, error) {
	content, err := json.Marshal(value)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("encode generated image result: %w", err)
	}
	receipt, target, err := generatedImageReceipt(value)
	if err != nil {
		return agentschema.ToolResult{}, err
	}
	details, err := json.Marshal(receipt)
	if err != nil {
		return agentschema.ToolResult{}, fmt.Errorf("encode generated image receipt: %w", err)
	}
	out := agentschema.TextToolResult(string(content))
	out.Details, out.Metadata.Target = details, target
	return out, nil
}

func generatedImageReceipt(value any) (generatedImageReceiptDetails, string, error) {
	r := generatedImageReceiptDetails{Schema: generatedImageReceiptSchema, Status: "success"}
	switch v := value.(type) {
	case generatedImageToolResult:
		r.ResultSchema, r.Status, r.Purpose, r.TargetPath, r.generatedImageMeta = v.Schema, v.Status, v.Purpose, v.TargetPath, v.generatedImageMeta
		r.Failures = append([]generatedImageToolFailure(nil), v.Failures...)
		for _, img := range v.Images {
			r.Images = append(r.Images, img.generatedImageReceiptFile)
		}
		if len(r.Images) > 0 {
			return r, r.Images[0].Path, nil
		}
		return r, "", nil
	case imageasset.IllustrationResult:
		r.ResultSchema, r.Purpose, r.ChapterPath = v.Schema, generateImagePurposeChapterIllustration, v.ChapterPath
		r.generatedImageMeta = generatedImageMeta{v.ProfileID, v.Provider, v.Model, v.Size, v.Quality, v.OutputFormat, v.CreatedAt}
		r.Images = []generatedImageReceiptFile{{v.ImagePath, v.MetaPath, v.Markdown, v.AltText, v.MIMEType, v.SizeBytes}}
		return r, v.ImagePath, nil
	case imageasset.InteractiveResult:
		r.ResultSchema, r.Purpose, r.StoryID, r.BranchID, r.TurnID = v.Schema, generateImagePurposeInteractiveImage, v.StoryID, v.BranchID, v.TurnID
		r.generatedImageMeta = generatedImageMeta{v.ProfileID, v.Provider, v.Model, v.Size, v.Quality, v.OutputFormat, v.CreatedAt}
		r.Images = []generatedImageReceiptFile{{Path: v.ImagePath, MetaPath: v.MetaPath, AltText: v.AltText, MIMEType: v.MIMEType, SizeBytes: v.SizeBytes}}
		return r, v.ImagePath, nil
	case imageasset.CoverResult:
		r.ResultSchema, r.Purpose, r.SourcePath, r.BackupPath, r.CoverUpdatedAt = v.Schema, generateImagePurposeBookCover, v.SourcePath, v.BackupPath, v.CoverUpdatedAt
		r.generatedImageMeta = generatedImageMeta{v.ProfileID, v.Provider, v.Model, v.Size, v.Quality, v.OutputFormat, v.CreatedAt}
		r.Images = []generatedImageReceiptFile{{Path: v.CoverPath, MetaPath: v.MetaPath, MIMEType: v.MIMEType, SizeBytes: v.SizeBytes}}
		return r, v.SourcePath, nil
	default:
		return generatedImageReceiptDetails{}, "", fmt.Errorf("unsupported generated image result %T", value)
	}
}

func generateImageForTool(ctx context.Context, cfg *config.Config, bs *book.Service, in generateImageInput) (any, error) {
	switch normalizeGenerateImagePurpose(in.Purpose) {
	case generateImagePurposeChapterIllustration:
		return imageasset.NewService().GenerateIllustration(ctx, cfg, bs, imageasset.IllustrationGenerateRequest{
			ChapterPath: in.TargetPath, Prompt: in.Prompt, AltText: in.AltText,
			Size: in.Size, AspectRatio: in.AspectRatio, Resolution: in.Resolution, Quality: in.Quality, OutputFormat: in.OutputFormat,
		})
	case generateImagePurposeInteractiveImage:
		return imageasset.NewService().GenerateInteractive(ctx, cfg, bs, imageasset.InteractiveGenerateRequest{
			StoryID: in.StoryID, BranchID: in.BranchID, TurnID: in.TurnID, Prompt: in.Prompt, AltText: in.AltText,
			Size: in.Size, AspectRatio: in.AspectRatio, Resolution: in.Resolution, Quality: in.Quality, OutputFormat: in.OutputFormat,
		})
	case generateImagePurposeBookCover:
		return imageasset.NewService().GenerateCover(ctx, cfg, bs, imageasset.CoverGenerateRequest{Prompt: in.Prompt})
	case generateImagePurposeLoreItem:
		return generateLoreImageForTool(ctx, cfg, bs, in)
	default:
		return generateGeneralImageForTool(ctx, cfg, bs, in)
	}
}

func generateLoreImageForTool(ctx context.Context, cfg *config.Config, bs *book.Service, in generateImageInput) (generatedImageToolResult, error) {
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
	gen, err := imageasset.NewService().GenerateLore(ctx, cfg, bs, imageasset.LoreGenerateRequest{
		Item: item, Prompt: in.Prompt, Size: in.Size, Quality: in.Quality, OutputFormat: in.OutputFormat,
	})
	if err != nil {
		return generatedImageToolResult{}, err
	}
	if _, err := store.AppendImageWithCover(item.ID, &gen, in.LoreCover); err != nil {
		imageasset.DiscardUnlinkedLore(ctx, store, gen)
		return generatedImageToolResult{}, err
	}
	return generatedImageToolResult{
		Schema: generatedImageResultSchema, Status: "success", Purpose: generateImagePurposeLoreItem, TargetPath: "lore/" + item.ID,
		generatedImageMeta: generatedImageMeta{gen.ProfileID, gen.Provider, gen.Model, gen.Size, gen.Quality, gen.OutputFormat, gen.CreatedAt},
		Images: []generatedImageToolImage{{
			generatedImageReceiptFile: generatedImageReceiptFile{Path: gen.ImagePath, MetaPath: gen.MetaPath, AltText: gen.AltText, MIMEType: gen.MIMEType, SizeBytes: gen.SizeBytes},
			RevisedPrompt:             gen.RevisedPrompt,
		}},
	}, nil
}

func generateGeneralImageForTool(ctx context.Context, cfg *config.Config, bs *book.Service, in generateImageInput) (generatedImageToolResult, error) {
	if bs == nil || strings.TrimSpace(bs.Workspace()) == "" {
		return generatedImageToolResult{}, fmt.Errorf("workspace is unavailable")
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return generatedImageToolResult{}, imagegen.ErrPromptRequired
	}
	n := in.N
	if n == 0 {
		n = 1
	}
	gen, err := imagegen.NewService().Generate(ctx, cfg, imagegen.GenerateRequest{
		Prompt: prompt, N: n, Size: strings.TrimSpace(in.Size), AspectRatio: strings.TrimSpace(in.AspectRatio),
		Resolution: strings.TrimSpace(in.Resolution), Quality: strings.TrimSpace(in.Quality), OutputFormat: strings.TrimSpace(in.OutputFormat),
	})
	if err != nil {
		return generatedImageToolResult{}, err
	}
	res := generatedImageToolResult{
		Schema: generatedImageResultSchema, Status: "success", Purpose: normalizeGenerateImagePurpose(in.Purpose),
		TargetPath:         filepath.ToSlash(strings.TrimSpace(in.TargetPath)),
		generatedImageMeta: generatedImageMeta{gen.ProfileID, gen.Provider, gen.Model, gen.Size, gen.Quality, gen.OutputFormat, time.Now().UTC().Format(time.RFC3339)},
		Images:             make([]generatedImageToolImage, 0, len(gen.Images)),
	}
	for _, f := range gen.Failures {
		res.Failures = append(res.Failures, generatedImageToolFailure{Index: f.Index, Code: f.Code, Message: f.Message})
	}
	for i, img := range gen.Images {
		if len(img.Data) == 0 {
			res.Failures = append(res.Failures, generatedImageToolFailure{Index: i, Code: "empty_image", Message: "The image provider returned an empty image."})
			continue
		}
		ext := normalizeGeneratedImageExtension(img.Extension, gen.OutputFormat, in.OutputFormat)
		if ext == "" {
			res.Failures = append(res.Failures, generatedImageToolFailure{Index: i, Code: "unknown_format", Message: "The generated image format is unknown."})
			continue
		}
		if res.OutputFormat == "" {
			res.OutputFormat = ext
		}
		p := assetstore.NewPath(assetstore.Writing, ext)
		if err := assetstore.Save(context.Background(), bs.Workspace(), assetstore.File{Path: p, Data: img.Data}); err != nil {
			res.Failures = append(res.Failures, generatedImageToolFailure{Index: i, Path: p, Code: "save_failed", Message: fmt.Sprintf("Failed to save generated image: %v", err)})
			slog.ErrorContext(context.Background(), fmt.Sprintf("[image-tool] generated image save failed index=%d path=%s err=%v", i, p, err))
			continue
		}
		alt := strings.TrimSpace(in.AltText)
		if alt == "" {
			alt = generateImageDefaultAltText
		}
		escapedAlt := strings.ReplaceAll(strings.ReplaceAll(alt, "\\", "\\\\"), "]", "\\]")
		res.Images = append(res.Images, generatedImageToolImage{
			generatedImageReceiptFile: generatedImageReceiptFile{Path: p, Markdown: fmt.Sprintf("![%s](%s)", escapedAlt, p), AltText: alt, MIMEType: img.MIMEType, SizeBytes: len(img.Data)},
			RevisedPrompt:             img.RevisedPrompt,
		})
		slog.InfoContext(context.Background(), fmt.Sprintf("[image-tool] generated image saved index=%d path=%s bytes=%d", i, p, len(img.Data)))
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
	if n := normalizeToolName(toolName); n != GenerateImageToolName && n != generateChapterIllustrationToolName {
		return "", false
	}
	body := strings.TrimSpace(content)
	if before, _, ok := strings.Cut(body, "\n\n[Denova tool result metadata]"); ok {
		body = strings.TrimSpace(before)
	}
	return body, body != ""
}

func decodeImageResult[T any](toolName, content, targetSchema string, fromReceipt func(generatedImageReceiptDetails, generatedImageReceiptFile) *T, schemaOf func(T) string) (*T, error) {
	body, ok := extractImageToolBody(toolName, content)
	if !ok {
		return nil, nil
	}
	var rec generatedImageReceiptDetails
	if err := json.Unmarshal([]byte(body), &rec); err != nil {
		return nil, err
	}
	if rec.Schema == generatedImageReceiptSchema {
		if rec.ResultSchema != targetSchema || len(rec.Images) == 0 {
			return nil, nil
		}
		return fromReceipt(rec, rec.Images[0]), nil
	}
	var direct T
	if err := json.Unmarshal([]byte(body), &direct); err != nil {
		return nil, err
	}
	if schemaOf(direct) != targetSchema {
		return nil, nil
	}
	return &direct, nil
}

func ParseChapterIllustrationResult(toolName, content string) (*imageasset.IllustrationResult, error) {
	return decodeImageResult(toolName, content, imageasset.IllustrationResultSchema,
		func(r generatedImageReceiptDetails, img generatedImageReceiptFile) *imageasset.IllustrationResult {
			if strings.TrimSpace(img.Path) == "" {
				return nil
			}
			return &imageasset.IllustrationResult{
				Schema: r.ResultSchema, ChapterPath: r.ChapterPath, ImagePath: img.Path, MetaPath: img.MetaPath,
				Markdown: img.Markdown, AltText: img.AltText, ProfileID: r.ProfileID, Provider: r.Provider, Model: r.Model,
				Size: r.Size, Quality: r.Quality, OutputFormat: r.OutputFormat, CreatedAt: r.CreatedAt, MIMEType: img.MIMEType, SizeBytes: img.SizeBytes,
			}
		}, func(v imageasset.IllustrationResult) string { return v.Schema })
}

func ParseInteractiveImageResult(toolName, content string) (*imageasset.InteractiveResult, error) {
	return decodeImageResult(toolName, content, imageasset.InteractiveResultSchema,
		func(r generatedImageReceiptDetails, img generatedImageReceiptFile) *imageasset.InteractiveResult {
			if strings.TrimSpace(img.Path) == "" {
				return nil
			}
			return &imageasset.InteractiveResult{
				Schema: r.ResultSchema, StoryID: r.StoryID, BranchID: r.BranchID, TurnID: r.TurnID, ImagePath: img.Path,
				MetaPath: img.MetaPath, AltText: img.AltText, ProfileID: r.ProfileID, Provider: r.Provider, Model: r.Model,
				Size: r.Size, Quality: r.Quality, OutputFormat: r.OutputFormat, CreatedAt: r.CreatedAt, MIMEType: img.MIMEType, SizeBytes: img.SizeBytes,
			}
		}, func(v imageasset.InteractiveResult) string { return v.Schema })
}

func ParseBookCoverResult(toolName, content string) (*imageasset.CoverResult, error) {
	return decodeImageResult(toolName, content, imageasset.CoverResultSchema,
		func(r generatedImageReceiptDetails, img generatedImageReceiptFile) *imageasset.CoverResult {
			return &imageasset.CoverResult{
				Schema: r.ResultSchema, CoverPath: img.Path, MetaPath: img.MetaPath, SourcePath: r.SourcePath,
				BackupPath: r.BackupPath, CoverUpdatedAt: r.CoverUpdatedAt, ProfileID: r.ProfileID, Provider: r.Provider,
				Model: r.Model, Size: r.Size, Quality: r.Quality, OutputFormat: r.OutputFormat, CreatedAt: r.CreatedAt,
				MIMEType: img.MIMEType, SizeBytes: img.SizeBytes,
			}
		}, func(v imageasset.CoverResult) string { return v.Schema })
}

func ParseGeneratedImageTarget(toolName, content string) string {
	body, ok := extractImageToolBody(toolName, content)
	if !ok {
		return ""
	}
	var rec generatedImageReceiptDetails
	if err := json.Unmarshal([]byte(body), &rec); err == nil && (rec.Schema == generatedImageReceiptSchema || rec.Schema == generatedImageResultSchema) {
		if rec.ResultSchema == imageasset.CoverResultSchema {
			return strings.TrimSpace(rec.SourcePath)
		}
		if len(rec.Images) > 0 {
			return strings.TrimSpace(rec.Images[0].Path)
		}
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
