package asset

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	imagepkg "image"
	_ "image/jpeg"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/config"
	"denova/internal/assetstore"
	"denova/internal/book"
	"denova/internal/book/lore"
	imagegen "denova/internal/image/generation"

	_ "golang.org/x/image/webp"
)

const (
	CoverResultSchema        = "book_cover.v1"
	CoverPath                = assetstore.CoverPath
	loreResultSchema         = "lore_item_image.v1"
	IllustrationResultSchema = "chapter_illustration.v1"
	InteractiveResultSchema  = "interactive_image.v1"

	defaultCoverSize    = "1728x2304"
	defaultImageSize    = "2048x2048"
	defaultOutputFormat = "png"
	maxPresetChars      = 4000
	maxBriefChars       = 1000
	maxContentChars     = 4000
	maxInstructionChars = 1000
)

type generator interface {
	Generate(ctx context.Context, cfg *config.Config, request imagegen.GenerateRequest) (imagegen.Result, error)
}

type Service struct {
	generator generator
	now       func() time.Time
}

func NewService() *Service                         { return newServiceWithGenerator(imagegen.NewService()) }
func newServiceWithGenerator(g generator) *Service { return &Service{generator: g, now: time.Now} }

type ProvenanceStorage uint8

const (
	ProvenanceJournal ProvenanceStorage = iota
	ProvenanceDirectory
)

type generationMeta struct {
	Prompt        string `json:"prompt"`
	RevisedPrompt string `json:"revised_prompt,omitempty"`
	ImagePresetID string `json:"image_preset_id,omitempty"`
	ProfileID     string `json:"profile_id"`
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Size          string `json:"size,omitempty"`
	Quality       string `json:"quality,omitempty"`
	OutputFormat  string `json:"output_format,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
}

type assetSpec struct {
	directory                               assetstore.Directory
	saveLabel, imagePresetID, defaultFormat string
	provenance                              ProvenanceStorage
	request                                 imagegen.GenerateRequest
}

type storedAsset struct {
	path, metaPath, extension, createdAt, profileID, provider, model, size, quality, outputFormat, revisedPrompt, mimeType string
	data                                                                                                                   []byte
	createdTime                                                                                                            time.Time
	sizeBytes                                                                                                              int
}

func (s *Service) generateAndStoreAsset(ctx context.Context, cfg *config.Config, bookService *book.Service, spec assetSpec) (storedAsset, error) {
	if s == nil {
		s = NewService()
	}
	if s.generator == nil {
		s.generator = imagegen.NewService()
	}
	if cfg == nil {
		return storedAsset{}, errors.New("runtime configuration is unavailable")
	}
	if bookService == nil || strings.TrimSpace(bookService.Workspace()) == "" {
		return storedAsset{}, errors.New("workspace is unavailable")
	}
	req := spec.request
	if req.Prompt = strings.TrimSpace(req.Prompt); req.Prompt == "" {
		return storedAsset{}, imagegen.ErrPromptRequired
	}
	req.N = 1
	req.ProfileID, req.Size, req.AspectRatio, req.Resolution, req.Quality, req.OutputFormat =
		strings.TrimSpace(req.ProfileID), strings.TrimSpace(req.Size), strings.TrimSpace(req.AspectRatio),
		strings.TrimSpace(req.Resolution), strings.TrimSpace(req.Quality), strings.TrimSpace(req.OutputFormat)

	generated, err := s.generator.Generate(ctx, cfg, req)
	if err != nil {
		return storedAsset{}, err
	}
	if len(generated.Images) == 0 || len(generated.Images[0].Data) == 0 {
		return storedAsset{}, errors.New("image model returned no image data")
	}
	if err := ctx.Err(); err != nil {
		return storedAsset{}, err
	}
	img := generated.Images[0]
	ext := normalizeImageExtension(img.Extension, generated.OutputFormat, req.OutputFormat, spec.defaultFormat)
	if ext == "" {
		return storedAsset{}, errors.New("unrecognized generated image format")
	}
	createdTime := s.now().UTC()
	createdAt, outputFormat := createdTime.Format(time.RFC3339), cmp.Or(strings.TrimSpace(generated.OutputFormat), ext)
	imagePath := assetstore.NewPath(spec.directory, ext)
	file := assetstore.File{Path: imagePath, Data: img.Data}
	switch spec.provenance {
	case ProvenanceJournal:
	case ProvenanceDirectory:
		file.Generation = generationMeta{
			Prompt: req.Prompt, RevisedPrompt: img.RevisedPrompt, ImagePresetID: strings.TrimSpace(spec.imagePresetID),
			ProfileID: generated.ProfileID, Provider: generated.Provider, Model: generated.Model,
			Size: generated.Size, Quality: generated.Quality, OutputFormat: outputFormat, CreatedAt: createdAt,
		}
	default:
		return storedAsset{}, fmt.Errorf("unknown generation provenance storage: %d", spec.provenance)
	}
	if err := assetstore.Save(ctx, bookService.Workspace(), file); err != nil {
		return storedAsset{}, fmt.Errorf("save %s: %w", cmp.Or(spec.saveLabel, "image asset"), err)
	}
	metaPath := ""
	if file.Generation != nil {
		metaPath = assetstore.MetaPath(imagePath)
	}
	return storedAsset{
		path: imagePath, metaPath: metaPath, extension: ext, data: img.Data, createdTime: createdTime, createdAt: createdAt,
		profileID: generated.ProfileID, provider: generated.Provider, model: generated.Model, size: generated.Size,
		quality: generated.Quality, outputFormat: outputFormat, revisedPrompt: img.RevisedPrompt, mimeType: img.MIMEType, sizeBytes: len(img.Data),
	}, nil
}

// --- Book Cover ---

type CoverGenerateRequest struct {
	Provenance                                                                           ProvenanceStorage
	Title, Description, Prompt, Instruction, ImagePresetID, ImagePresetPrompt, ProfileID string
}

type CoverUploadRequest struct {
	Filename string
	Data     []byte
}

type CoverResult struct {
	Schema         string `json:"schema"`
	CoverPath      string `json:"cover_path"`
	SourcePath     string `json:"source_path"`
	MetaPath       string `json:"meta_path,omitempty"`
	BackupPath     string `json:"backup_path,omitempty"`
	CoverUpdatedAt string `json:"cover_updated_at"`
	ImagePresetID  string `json:"image_preset_id,omitempty"`
	ProfileID      string `json:"profile_id"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Size           string `json:"size,omitempty"`
	Quality        string `json:"quality,omitempty"`
	OutputFormat   string `json:"output_format,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	RevisedPrompt  string `json:"revised_prompt,omitempty"`
	MIMEType       string `json:"mime_type,omitempty"`
	SizeBytes      int    `json:"size_bytes,omitempty"`
}

func (s *Service) GenerateCover(ctx context.Context, cfg *config.Config, bookService *book.Service, req CoverGenerateRequest) (CoverResult, error) {
	stored, err := s.generateAndStoreAsset(ctx, cfg, bookService, assetSpec{
		directory: assetstore.Covers, saveLabel: "book cover source", provenance: req.Provenance,
		imagePresetID: req.ImagePresetID, defaultFormat: defaultOutputFormat,
		request: imagegen.GenerateRequest{ProfileID: req.ProfileID, Prompt: buildCoverPrompt(req), Size: defaultCoverSize, OutputFormat: defaultOutputFormat},
	})
	if err != nil {
		return CoverResult{}, err
	}
	displayData := stored.data
	if stored.extension != defaultOutputFormat {
		if displayData, _, err = encodePNG(stored.data); err != nil {
			return CoverResult{}, fmt.Errorf("convert generated cover to PNG: %w", err)
		}
	}
	backupPath, coverUpdatedAt, err := publishDisplayCover(bookService, displayData, stored.createdTime)
	if err != nil {
		return CoverResult{}, err
	}
	return CoverResult{
		Schema: CoverResultSchema, CoverPath: CoverPath, SourcePath: stored.path, MetaPath: stored.metaPath,
		BackupPath: backupPath, CoverUpdatedAt: coverUpdatedAt, ImagePresetID: strings.TrimSpace(req.ImagePresetID),
		ProfileID: stored.profileID, Provider: stored.provider, Model: stored.model, Size: stored.size,
		Quality: stored.quality, OutputFormat: stored.outputFormat, CreatedAt: stored.createdAt,
		RevisedPrompt: stored.revisedPrompt, MIMEType: stored.mimeType, SizeBytes: stored.sizeBytes,
	}, nil
}

func (s *Service) UploadCover(bookService *book.Service, req CoverUploadRequest) (CoverResult, error) {
	if s == nil {
		s = NewService()
	}
	if bookService == nil || strings.TrimSpace(bookService.Workspace()) == "" {
		return CoverResult{}, errors.New("workspace is unavailable")
	}
	if len(req.Data) == 0 {
		return CoverResult{}, errors.New("uploaded cover is empty")
	}
	pngBytes, format, err := encodePNG(req.Data)
	if err != nil {
		return CoverResult{}, fmt.Errorf("decode uploaded cover: %w", err)
	}
	sourceExt := normalizeImageExtension(filepath.Ext(req.Filename), format)
	if sourceExt == "" {
		return CoverResult{}, errors.New("only PNG, JPEG, or WebP covers are supported")
	}
	createdAt := s.now().UTC()
	sourcePath := assetstore.NewPath(assetstore.Covers, sourceExt)
	if err := assetstore.Save(context.Background(), bookService.Workspace(), assetstore.File{Path: sourcePath, Data: req.Data}); err != nil {
		return CoverResult{}, fmt.Errorf("save uploaded cover source: %w", err)
	}
	backupPath, coverUpdatedAt, err := publishDisplayCover(bookService, pngBytes, createdAt)
	if err != nil {
		return CoverResult{}, err
	}
	return CoverResult{
		Schema: CoverResultSchema, CoverPath: CoverPath, SourcePath: sourcePath, BackupPath: backupPath,
		CoverUpdatedAt: coverUpdatedAt, ProfileID: "manual", Provider: "user_upload", Model: "manual",
		OutputFormat: defaultOutputFormat, CreatedAt: createdAt.Format(time.RFC3339), MIMEType: "image/png", SizeBytes: len(pngBytes),
	}, nil
}

func encodePNG(raw []byte) ([]byte, string, error) {
	decoded, format, err := imagepkg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, decoded); err != nil {
		return nil, format, err
	}
	return buf.Bytes(), format, nil
}

func publishDisplayCover(bookService *book.Service, displayPNG []byte, createdAt time.Time) (string, string, error) {
	absCover, err := book.SafePath(bookService.Workspace(), CoverPath)
	if err != nil {
		return "", "", err
	}
	backupPath := ""
	if data, err := os.ReadFile(absCover); err == nil && len(data) > 0 {
		backupPath = assetstore.NewPath(assetstore.Covers, defaultOutputFormat)
		if err := assetstore.Save(context.Background(), bookService.Workspace(), assetstore.File{Path: backupPath, Data: data}); err != nil {
			return "", "", fmt.Errorf("backup previous cover: %w", err)
		}
	} else if err != nil && !os.IsNotExist(err) {
		return "", "", fmt.Errorf("read existing cover: %w", err)
	}
	if err := bookService.WriteBinaryFile(CoverPath, displayPNG); err != nil {
		return "", "", fmt.Errorf("write display cover: %w", err)
	}
	updatedAt := createdAt.Format(time.RFC3339Nano)
	if info, err := os.Stat(absCover); err == nil {
		updatedAt = info.ModTime().UTC().Format(time.RFC3339Nano)
	}
	return backupPath, updatedAt, nil
}

func buildCoverPrompt(req CoverGenerateRequest) string {
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		return prompt
	}
	var sb strings.Builder
	if preset := strings.TrimSpace(req.ImagePresetPrompt); preset != "" {
		sb.WriteString("# 图像风格要求\n\n" + preset + "\n\n")
	}
	sb.WriteString("# 本次封面请求\n\n为一本小说生成竖版书籍封面视觉图，画面可作为书架封面。构图必须清晰、有强主体和可识别的题材氛围；不要生成任何文字、书名、作者名、水印、logo、UI 面板或二维码。\n\n")
	for _, f := range [][2]string{{"书名：", trimRunes(req.Title, 200)}, {"简介：", trimRunes(req.Description, 2000)}, {"用户生成要求：", trimRunes(req.Instruction, 1000)}} {
		if f[1] != "" {
			sb.WriteString(f[0] + f[1] + "\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

// --- Lore Image ---

type LoreGenerateRequest struct {
	Provenance                                                                                    ProvenanceStorage
	Item                                                                                          lore.Item
	Prompt, Instruction, ImagePresetID, ImagePresetPrompt, ProfileID, Size, Quality, OutputFormat string
}

func (s *Service) GenerateLore(ctx context.Context, cfg *config.Config, bookService *book.Service, req LoreGenerateRequest) (lore.Image, error) {
	if strings.TrimSpace(req.Item.ID) == "" || strings.TrimSpace(req.Item.Name) == "" {
		return lore.Image{}, errors.New("lore item id and name are required")
	}
	stored, err := s.generateAndStoreAsset(ctx, cfg, bookService, assetSpec{
		directory: assetstore.Lore, saveLabel: "lore image", provenance: req.Provenance,
		imagePresetID: req.ImagePresetID, defaultFormat: defaultOutputFormat,
		request: imagegen.GenerateRequest{
			ProfileID: req.ProfileID, Prompt: buildLorePrompt(req), Size: cmp.Or(strings.TrimSpace(req.Size), defaultImageSize),
			Quality: req.Quality, OutputFormat: cmp.Or(strings.TrimSpace(req.OutputFormat), defaultOutputFormat),
		},
	})
	if err != nil {
		return lore.Image{}, err
	}
	return lore.Image{
		Schema: loreResultSchema, ImagePath: stored.path, MetaPath: stored.metaPath,
		AltText: "资料项图片：" + strings.TrimSpace(req.Item.Name), ImagePresetID: strings.TrimSpace(req.ImagePresetID),
		ProfileID: stored.profileID, Provider: stored.provider, Model: stored.model, Size: stored.size,
		Quality: stored.quality, OutputFormat: stored.outputFormat, CreatedAt: stored.createdAt,
		RevisedPrompt: stored.revisedPrompt, MIMEType: stored.mimeType, SizeBytes: stored.sizeBytes,
	}, nil
}

func buildLorePrompt(req LoreGenerateRequest) string {
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		return prompt
	}
	item := req.Item
	var sb strings.Builder
	if preset := trimRunes(req.ImagePresetPrompt, maxPresetChars); preset != "" {
		sb.WriteString("# Image Style Requirements\n\n" + preset + "\n\n")
	}
	sb.WriteString("# Current Lore Image Request\n\nGenerate one visual reference for this lore item that works as a setting-card preview and creative reference. Emphasize the subject, identity, or rule imagery so the item is recognizable in a lore list. Do not generate text, titles, author names, watermarks, logos, UI panels, or QR codes.\n\n")
	for _, kv := range [][2]string{{"Lore type", item.Type}, {"Lore name", item.Name}, {"Tags", strings.Join(item.Tags, ", ")}, {"Keywords", strings.Join(item.Keywords, ", ")}} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			sb.WriteString("- " + kv[0] + ": " + v + "\n")
		}
	}
	for _, sec := range [][2]string{{"Brief", trimRunes(item.BriefDescription, maxBriefChars)}, {"Lore Body Excerpt", trimRunes(item.Content, maxContentChars)}, {"Additional User Requirements", trimRunes(req.Instruction, maxInstructionChars)}} {
		if sec[1] != "" {
			sb.WriteString("\n## " + sec[0] + "\n\n" + sec[1] + "\n")
		}
	}
	return strings.TrimSpace(sb.String())
}

func DiscardUnlinkedLore(ctx context.Context, store *lore.Store, image lore.Image) {
	if err := store.DiscardUnlinkedMaterial(context.Background(), image.ImagePath); err != nil {
		slog.WarnContext(ctx, "[lore-material] cleanup uncommitted generation failed", "path", image.ImagePath, "error", err)
	}
}

// --- Chapter Illustration & Interactive Game Image ---

type IllustrationGenerateRequest struct {
	ChapterPath, Prompt, AltText, ProfileID, Size, AspectRatio, Resolution, Quality, OutputFormat string
}

type IllustrationResult struct {
	Schema        string `json:"schema"`
	ChapterPath   string `json:"chapter_path"`
	ImagePath     string `json:"image_path"`
	MetaPath      string `json:"meta_path,omitempty"`
	Markdown      string `json:"markdown"`
	AltText       string `json:"alt_text"`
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

func (s *Service) GenerateIllustration(ctx context.Context, cfg *config.Config, bookService *book.Service, req IllustrationGenerateRequest) (IllustrationResult, error) {
	if bookService == nil || strings.TrimSpace(bookService.Workspace()) == "" {
		return IllustrationResult{}, errors.New("workspace is unavailable")
	}
	chapterPath := filepath.ToSlash(strings.TrimSpace(req.ChapterPath))
	if chapterPath == "" {
		return IllustrationResult{}, errors.New("chapter_path is required")
	}
	if _, err := bookService.FileRevision(chapterPath); err != nil {
		return IllustrationResult{}, fmt.Errorf("read chapter path: %w", err)
	}
	stored, err := s.generateAndStoreAsset(ctx, cfg, bookService, assetSpec{
		directory: assetstore.Writing, saveLabel: "chapter illustration",
		request: imagegen.GenerateRequest{ProfileID: req.ProfileID, Prompt: req.Prompt, Size: req.Size, AspectRatio: req.AspectRatio, Resolution: req.Resolution, Quality: req.Quality, OutputFormat: req.OutputFormat},
	})
	if err != nil {
		return IllustrationResult{}, err
	}
	defaultAlt := "章节插画"
	if base := strings.TrimSpace(strings.TrimSuffix(filepath.Base(filepath.FromSlash(chapterPath)), filepath.Ext(chapterPath))); base != "" {
		defaultAlt += "：" + base
	}
	altText := cmp.Or(strings.TrimSpace(req.AltText), defaultAlt)
	escapedAlt := strings.ReplaceAll(strings.ReplaceAll(altText, "\\", "\\\\"), "]", "\\]")
	return IllustrationResult{
		Schema: IllustrationResultSchema, ChapterPath: chapterPath, ImagePath: stored.path,
		Markdown: fmt.Sprintf("![%s](%s)", escapedAlt, stored.path), AltText: altText,
		ProfileID: stored.profileID, Provider: stored.provider, Model: stored.model, Size: stored.size,
		Quality: stored.quality, OutputFormat: stored.outputFormat, CreatedAt: stored.createdAt,
		RevisedPrompt: stored.revisedPrompt, MIMEType: stored.mimeType, SizeBytes: stored.sizeBytes,
	}, nil
}

type InteractiveGenerateRequest struct {
	StoryID, BranchID, TurnID, Prompt, AltText, ProfileID, Size, AspectRatio, Resolution, Quality, OutputFormat string
}

type InteractiveResult struct {
	Schema        string `json:"schema"`
	StoryID       string `json:"story_id"`
	BranchID      string `json:"branch_id"`
	TurnID        string `json:"turn_id"`
	ImagePath     string `json:"image_path"`
	MetaPath      string `json:"meta_path,omitempty"`
	AltText       string `json:"alt_text,omitempty"`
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

func (s *Service) GenerateInteractive(ctx context.Context, cfg *config.Config, bookService *book.Service, req InteractiveGenerateRequest) (InteractiveResult, error) {
	storyID, branchID, turnID := strings.TrimSpace(req.StoryID), strings.TrimSpace(req.BranchID), strings.TrimSpace(req.TurnID)
	if storyID == "" || branchID == "" || turnID == "" {
		return InteractiveResult{}, errors.New("interactive image requires story_id, branch_id, and turn_id")
	}
	directory, err := assetstore.GameDirectory(storyID)
	if err != nil {
		return InteractiveResult{}, err
	}
	stored, err := s.generateAndStoreAsset(ctx, cfg, bookService, assetSpec{
		directory: directory, saveLabel: "game image",
		request: imagegen.GenerateRequest{ProfileID: req.ProfileID, Prompt: req.Prompt, Size: req.Size, AspectRatio: req.AspectRatio, Resolution: req.Resolution, Quality: req.Quality, OutputFormat: req.OutputFormat},
	})
	if err != nil {
		return InteractiveResult{}, err
	}
	return InteractiveResult{
		Schema: InteractiveResultSchema, StoryID: storyID, BranchID: branchID, TurnID: turnID,
		ImagePath: stored.path, AltText: strings.TrimSpace(req.AltText),
		ProfileID: stored.profileID, Provider: stored.provider, Model: stored.model, Size: stored.size,
		Quality: stored.quality, OutputFormat: stored.outputFormat, CreatedAt: stored.createdAt,
		RevisedPrompt: stored.revisedPrompt, MIMEType: stored.mimeType, SizeBytes: stored.sizeBytes,
	}, nil
}

func normalizeImageExtension(values ...string) string {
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

func trimRunes(value string, maximum int) string {
	value = strings.TrimSpace(value)
	if runes := []rune(value); len(runes) > maximum {
		return string(runes[:max(maximum, 0)])
	}
	return value
}
