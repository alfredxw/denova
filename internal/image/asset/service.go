package asset

import (
	"bytes"
	"context"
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
	LoreResultSchema         = "lore_item_image.v1"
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

type Generator interface {
	Generate(ctx context.Context, cfg *config.Config, request imagegen.GenerateRequest) (imagegen.Result, error)
}

type Service struct {
	generator Generator
	now       func() time.Time
}

func NewService() *Service                          { return NewServiceWithGenerator(imagegen.NewService()) }
func NewServiceWithGenerator(g Generator) *Service  { return &Service{generator: g, now: time.Now} }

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

type AssetSpec struct {
	Directory     assetstore.Directory
	SaveLabel     string
	Provenance    ProvenanceStorage
	ImagePresetID string
	DefaultFormat string
	Request       imagegen.GenerateRequest
}

type StoredAsset struct {
	Path, MetaPath, Extension                                            string
	Data                                                                 []byte
	CreatedTime                                                          time.Time
	CreatedAt, ProfileID, Provider, Model, Size, Quality, OutputFormat   string
	RevisedPrompt, MIMEType                                              string
	SizeBytes                                                            int
}

func (s *Service) GenerateAndStoreAsset(ctx context.Context, cfg *config.Config, bookService *book.Service, spec AssetSpec) (StoredAsset, error) {
	if s == nil {
		s = NewService()
	}
	if s.generator == nil {
		s.generator = imagegen.NewService()
	}
	if cfg == nil {
		return StoredAsset{}, fmt.Errorf("运行配置不可用")
	}
	if bookService == nil || strings.TrimSpace(bookService.Workspace()) == "" {
		return StoredAsset{}, fmt.Errorf("workspace 不可用")
	}
	prompt := strings.TrimSpace(spec.Request.Prompt)
	if prompt == "" {
		return StoredAsset{}, imagegen.ErrPromptRequired
	}
	req := spec.Request
	req.Prompt, req.N = prompt, 1
	req.ProfileID, req.Size, req.AspectRatio, req.Resolution, req.Quality, req.OutputFormat =
		strings.TrimSpace(req.ProfileID), strings.TrimSpace(req.Size), strings.TrimSpace(req.AspectRatio),
		strings.TrimSpace(req.Resolution), strings.TrimSpace(req.Quality), strings.TrimSpace(req.OutputFormat)

	generated, err := s.generator.Generate(ctx, cfg, req)
	if err != nil {
		return StoredAsset{}, err
	}
	if len(generated.Images) == 0 {
		return StoredAsset{}, fmt.Errorf("图像模型未返回图像")
	}
	img := generated.Images[0]
	if len(img.Data) == 0 {
		return StoredAsset{}, fmt.Errorf("图像模型返回了空图像")
	}
	if err := ctx.Err(); err != nil {
		return StoredAsset{}, err
	}
	ext := normalizeImageExtension(img.Extension, generated.OutputFormat, req.OutputFormat, spec.DefaultFormat)
	if ext == "" {
		return StoredAsset{}, fmt.Errorf("无法识别图像格式")
	}
	createdTime := s.now().UTC()
	createdAt, outputFormat := createdTime.Format(time.RFC3339), firstNonEmpty(generated.OutputFormat, ext)
	imagePath := assetstore.NewPath(spec.Directory, ext)
	file := assetstore.File{Path: imagePath, Data: img.Data}
	switch spec.Provenance {
	case ProvenanceJournal:
	case ProvenanceDirectory:
		file.Generation = generationMeta{
			Prompt: prompt, RevisedPrompt: img.RevisedPrompt, ImagePresetID: strings.TrimSpace(spec.ImagePresetID),
			ProfileID: generated.ProfileID, Provider: generated.Provider, Model: generated.Model,
			Size: generated.Size, Quality: generated.Quality, OutputFormat: outputFormat, CreatedAt: createdAt,
		}
	default:
		return StoredAsset{}, fmt.Errorf("unknown generation provenance storage: %d", spec.Provenance)
	}
	if err := assetstore.Save(ctx, bookService.Workspace(), file); err != nil {
		return StoredAsset{}, fmt.Errorf("save %s: %w", firstNonEmpty(spec.SaveLabel, "image asset"), err)
	}
	metaPath := ""
	if file.Generation != nil {
		metaPath = assetstore.MetaPath(imagePath)
	}
	return StoredAsset{
		Path: imagePath, MetaPath: metaPath, Extension: ext, Data: img.Data,
		CreatedTime: createdTime, CreatedAt: createdAt, ProfileID: generated.ProfileID,
		Provider: generated.Provider, Model: generated.Model, Size: generated.Size,
		Quality: generated.Quality, OutputFormat: outputFormat, RevisedPrompt: img.RevisedPrompt,
		MIMEType: img.MIMEType, SizeBytes: len(img.Data),
	}, nil
}

// --- Book Cover ---

type CoverGenerateRequest struct {
	Provenance                                                                 ProvenanceStorage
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
	stored, err := s.GenerateAndStoreAsset(ctx, cfg, bookService, AssetSpec{
		Directory: assetstore.Covers, SaveLabel: "book cover source", Provenance: req.Provenance,
		ImagePresetID: req.ImagePresetID, DefaultFormat: defaultOutputFormat,
		Request: imagegen.GenerateRequest{ProfileID: req.ProfileID, Prompt: BuildCoverPrompt(req), Size: defaultCoverSize, OutputFormat: defaultOutputFormat},
	})
	if err != nil {
		return CoverResult{}, err
	}
	displayData := stored.Data
	if stored.Extension != defaultOutputFormat {
		decoded, _, err := imagepkg.Decode(bytes.NewReader(stored.Data))
		if err != nil {
			return CoverResult{}, fmt.Errorf("decode generated cover for PNG conversion: %w", err)
		}
		var converted bytes.Buffer
		if err := png.Encode(&converted, decoded); err != nil {
			return CoverResult{}, fmt.Errorf("convert generated cover to PNG: %w", err)
		}
		displayData = converted.Bytes()
	}
	backupPath, coverUpdatedAt, err := publishDisplayCover(bookService, displayData, stored.CreatedTime)
	if err != nil {
		return CoverResult{}, err
	}
	return CoverResult{
		Schema: CoverResultSchema, CoverPath: CoverPath, SourcePath: stored.Path, MetaPath: stored.MetaPath,
		BackupPath: backupPath, CoverUpdatedAt: coverUpdatedAt, ImagePresetID: strings.TrimSpace(req.ImagePresetID),
		ProfileID: stored.ProfileID, Provider: stored.Provider, Model: stored.Model, Size: stored.Size,
		Quality: stored.Quality, OutputFormat: stored.OutputFormat, CreatedAt: stored.CreatedAt,
		RevisedPrompt: stored.RevisedPrompt, MIMEType: stored.MIMEType, SizeBytes: stored.SizeBytes,
	}, nil
}

func (s *Service) UploadCover(bookService *book.Service, req CoverUploadRequest) (CoverResult, error) {
	if s == nil {
		s = NewService()
	}
	if bookService == nil || strings.TrimSpace(bookService.Workspace()) == "" {
		return CoverResult{}, fmt.Errorf("workspace 不可用")
	}
	if len(req.Data) == 0 {
		return CoverResult{}, fmt.Errorf("上传封面为空")
	}
	decoded, format, err := imagepkg.Decode(bytes.NewReader(req.Data))
	if err != nil {
		return CoverResult{}, fmt.Errorf("无法解析封面图片: %w", err)
	}
	sourceExt := normalizeImageExtension(filepath.Ext(req.Filename), format)
	if sourceExt == "" {
		return CoverResult{}, fmt.Errorf("仅支持 PNG 或 JPEG 封面")
	}
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, decoded); err != nil {
		return CoverResult{}, fmt.Errorf("转换封面为 PNG 失败: %w", err)
	}
	createdAt := s.now().UTC()
	sourcePath := assetstore.NewPath(assetstore.Covers, sourceExt)
	if err := assetstore.Save(context.Background(), bookService.Workspace(), assetstore.File{Path: sourcePath, Data: req.Data}); err != nil {
		return CoverResult{}, fmt.Errorf("save uploaded cover source: %w", err)
	}
	backupPath, coverUpdatedAt, err := publishDisplayCover(bookService, pngData.Bytes(), createdAt)
	if err != nil {
		return CoverResult{}, err
	}
	return CoverResult{
		Schema: CoverResultSchema, CoverPath: CoverPath, SourcePath: sourcePath, BackupPath: backupPath,
		CoverUpdatedAt: coverUpdatedAt, ProfileID: "manual", Provider: "user_upload", Model: "manual",
		OutputFormat: defaultOutputFormat, CreatedAt: createdAt.Format(time.RFC3339), MIMEType: "image/png", SizeBytes: pngData.Len(),
	}, nil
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
		return "", "", fmt.Errorf("读取旧封面失败: %w", err)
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

func BuildCoverPrompt(req CoverGenerateRequest) string {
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
	Provenance                                                                                 ProvenanceStorage
	Item                                                                                       lore.Item
	Prompt, Instruction, ImagePresetID, ImagePresetPrompt, ProfileID, Size, Quality, OutputFormat string
}

func (s *Service) GenerateLore(ctx context.Context, cfg *config.Config, bookService *book.Service, req LoreGenerateRequest) (lore.Image, error) {
	if strings.TrimSpace(req.Item.ID) == "" {
		return lore.Image{}, fmt.Errorf("资料 ID 不能为空")
	}
	if strings.TrimSpace(req.Item.Name) == "" {
		return lore.Image{}, fmt.Errorf("资料名称不能为空")
	}
	stored, err := s.GenerateAndStoreAsset(ctx, cfg, bookService, AssetSpec{
		Directory: assetstore.Lore, SaveLabel: "lore image", Provenance: req.Provenance,
		ImagePresetID: req.ImagePresetID, DefaultFormat: defaultOutputFormat,
		Request: imagegen.GenerateRequest{
			ProfileID: req.ProfileID, Prompt: BuildLorePrompt(req), Size: firstNonEmpty(req.Size, defaultImageSize),
			Quality: req.Quality, OutputFormat: firstNonEmpty(req.OutputFormat, defaultOutputFormat),
		},
	})
	if err != nil {
		return lore.Image{}, err
	}
	altText := "资料项图片"
	if name := strings.TrimSpace(req.Item.Name); name != "" {
		altText += "：" + name
	}
	return lore.Image{
		Schema: LoreResultSchema, ImagePath: stored.Path, MetaPath: stored.MetaPath,
		AltText: altText, ImagePresetID: strings.TrimSpace(req.ImagePresetID),
		ProfileID: stored.ProfileID, Provider: stored.Provider, Model: stored.Model, Size: stored.Size,
		Quality: stored.Quality, OutputFormat: stored.OutputFormat, CreatedAt: stored.CreatedAt,
		RevisedPrompt: stored.RevisedPrompt, MIMEType: stored.MIMEType, SizeBytes: stored.SizeBytes,
	}, nil
}

func BuildLorePrompt(req LoreGenerateRequest) string {
	if prompt := strings.TrimSpace(req.Prompt); prompt != "" {
		return prompt
	}
	item := req.Item
	var sb strings.Builder
	if preset := trimRunes(req.ImagePresetPrompt, maxPresetChars); preset != "" {
		sb.WriteString("# Image Style Requirements\n\n" + preset + "\n\n")
	}
	sb.WriteString("# Current Lore Image Request\n\nGenerate one visual reference for this lore item that works as a setting-card preview and creative reference. Emphasize the subject, identity, or rule imagery so the item is recognizable in a lore list. Do not generate text, titles, author names, watermarks, logos, UI panels, or QR codes.\n\n")
	for _, kv := range [][2]string{
		{"Lore type", item.Type}, {"Lore name", item.Name},
		{"Tags", strings.Join(item.Tags, ", ")}, {"Keywords", strings.Join(item.Keywords, ", ")},
	} {
		if v := strings.TrimSpace(kv[1]); v != "" {
			sb.WriteString("- " + kv[0] + ": " + v + "\n")
		}
	}
	for _, sec := range [][2]string{
		{"Brief", trimRunes(item.BriefDescription, maxBriefChars)},
		{"Lore Body Excerpt", trimRunes(item.Content, maxContentChars)},
		{"Additional User Requirements", trimRunes(req.Instruction, maxInstructionChars)},
	} {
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
		return IllustrationResult{}, fmt.Errorf("workspace 不可用")
	}
	chapterPath := filepath.ToSlash(strings.TrimSpace(req.ChapterPath))
	if chapterPath == "" {
		return IllustrationResult{}, fmt.Errorf("chapter_path 不能为空")
	}
	if _, err := bookService.FileRevision(chapterPath); err != nil {
		return IllustrationResult{}, fmt.Errorf("读取章节路径失败: %w", err)
	}
	stored, err := s.GenerateAndStoreAsset(ctx, cfg, bookService, AssetSpec{
		Directory: assetstore.Writing, SaveLabel: "chapter illustration",
		Request: imagegen.GenerateRequest{
			ProfileID: req.ProfileID, Prompt: req.Prompt, Size: req.Size, AspectRatio: req.AspectRatio,
			Resolution: req.Resolution, Quality: req.Quality, OutputFormat: req.OutputFormat,
		},
	})
	if err != nil {
		return IllustrationResult{}, err
	}
	defaultAlt := "章节插画"
	if base := strings.TrimSpace(strings.TrimSuffix(filepath.Base(filepath.FromSlash(chapterPath)), filepath.Ext(chapterPath))); base != "" {
		defaultAlt += "：" + base
	}
	altText := firstNonEmpty(req.AltText, defaultAlt)
	escapedAlt := strings.ReplaceAll(strings.ReplaceAll(altText, "\\", "\\\\"), "]", "\\]")
	return IllustrationResult{
		Schema: IllustrationResultSchema, ChapterPath: chapterPath, ImagePath: stored.Path,
		Markdown: fmt.Sprintf("![%s](%s)", escapedAlt, stored.Path), AltText: altText,
		ProfileID: stored.ProfileID, Provider: stored.Provider, Model: stored.Model, Size: stored.Size,
		Quality: stored.Quality, OutputFormat: stored.OutputFormat, CreatedAt: stored.CreatedAt,
		RevisedPrompt: stored.RevisedPrompt, MIMEType: stored.MIMEType, SizeBytes: stored.SizeBytes,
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
		return InteractiveResult{}, fmt.Errorf("互动图像缺少 story_id、branch_id 或 turn_id")
	}
	directory, err := assetstore.GameDirectory(storyID)
	if err != nil {
		return InteractiveResult{}, err
	}
	stored, err := s.GenerateAndStoreAsset(ctx, cfg, bookService, AssetSpec{
		Directory: directory, SaveLabel: "game image",
		Request: imagegen.GenerateRequest{
			ProfileID: req.ProfileID, Prompt: req.Prompt, Size: req.Size, AspectRatio: req.AspectRatio,
			Resolution: req.Resolution, Quality: req.Quality, OutputFormat: req.OutputFormat,
		},
	})
	if err != nil {
		return InteractiveResult{}, err
	}
	return InteractiveResult{
		Schema: InteractiveResultSchema, StoryID: storyID, BranchID: branchID, TurnID: turnID,
		ImagePath: stored.Path, AltText: strings.TrimSpace(req.AltText),
		ProfileID: stored.ProfileID, Provider: stored.Provider, Model: stored.Model, Size: stored.Size,
		Quality: stored.Quality, OutputFormat: stored.OutputFormat, CreatedAt: stored.CreatedAt,
		RevisedPrompt: stored.RevisedPrompt, MIMEType: stored.MIMEType, SizeBytes: stored.SizeBytes,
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

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func trimRunes(value string, max int) string {
	if value = strings.TrimSpace(value); max <= 0 {
		return ""
	}
	if runes := []rune(value); len(runes) > max {
		return string(runes[:max])
	}
	return value
}
