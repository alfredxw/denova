// Package bookapp owns application-level book catalog, cover, and export operations.
package bookapp

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"denova/config"
	"denova/internal/book"
	imageasset "denova/internal/image/asset"
	imagepreset "denova/internal/image/preset"
	projectdomain "denova/internal/project"
)

const (
	BookExportFormatTXT           BookExportFormat = "txt"
	maxScopedFilenameSegmentRunes                  = 40
)

var ErrUnsupportedBookExportFormat = errors.New("unsupported book export format")

type BookExportFormat string

type Record struct {
	ProjectID      string `json:"project_id"`
	Name           string `json:"name"`
	Path           string `json:"path"`
	Author         string `json:"author"`
	CoverUpdatedAt string `json:"cover_updated_at,omitempty"`
	LastOpenedAt   string `json:"last_opened_at"`
}

type CoverGenerateRequest struct {
	Path          string `json:"path"`
	Mode          string `json:"mode,omitempty"`
	CommandID     string `json:"command_id,omitempty"`
	Prompt        string `json:"prompt,omitempty"`
	ImagePresetID string `json:"image_preset_id,omitempty"`
	Instruction   string `json:"instruction,omitempty"`
	ProfileID     string `json:"profile_id,omitempty"`
}

type BookExportRequest struct {
	Path   string               `json:"path"`
	Format BookExportFormat     `json:"format"`
	Scope  book.TextExportScope `json:"scope,omitempty"`
}

type BookExportResult struct {
	Filename     string
	ContentType  string
	Data         []byte
	ChapterCount int
}

type Service struct {
	dataDir  string
	registry *projectdomain.Registry
	metadata *book.MetaStore

	discoverMu       sync.Mutex
	discoveredRootMT int64
	discoveredProjMT int64
	discoveredOnce   bool
}

func NewService(dataDir string, registry *projectdomain.Registry, metadata *book.MetaStore) *Service {
	return &Service{dataDir: dataDir, registry: registry, metadata: metadata}
}

func (s *Service) discoverBooksIfChanged() error {
	if s == nil || s.registry == nil {
		return nil
	}
	if strings.TrimSpace(s.dataDir) == "" {
		return s.registry.DiscoverBooks()
	}
	var rootMT, projMT int64
	if info, err := os.Stat(s.dataDir); err == nil {
		rootMT = info.ModTime().UnixNano()
	}
	if info, err := os.Stat(filepath.Join(s.dataDir, projectdomain.ContentDirectoryName)); err == nil {
		projMT = info.ModTime().UnixNano()
	}
	s.discoverMu.Lock()
	unchanged := s.discoveredOnce && s.discoveredRootMT == rootMT && s.discoveredProjMT == projMT
	s.discoverMu.Unlock()
	if unchanged {
		return nil
	}
	if err := s.registry.DiscoverBooks(); err != nil {
		return err
	}
	s.discoverMu.Lock()
	s.discoveredOnce = true
	s.discoveredRootMT = rootMT
	s.discoveredProjMT = projMT
	s.discoverMu.Unlock()
	return nil
}

func (s *Service) Books() []Record {
	if s == nil || s.registry == nil {
		return []Record{}
	}
	if err := s.discoverBooksIfChanged(); err != nil {
		slog.Error("Discover Books failed", "error", err)
		return []Record{}
	}
	projects, err := s.registry.Books()
	if err != nil {
		slog.Error("[app/book] list Books failed", "error", err)
		return []Record{}
	}
	records := make([]Record, 0, len(projects))
	for _, proj := range projects {
		openedAt := ""
		if !proj.LastOpenedAt.IsZero() {
			openedAt = proj.LastOpenedAt.Format(time.RFC3339Nano)
		}
		rec := Record{ProjectID: proj.ID, Name: proj.Name, Path: proj.WorkspacePath, LastOpenedAt: openedAt, CoverUpdatedAt: CoverUpdatedAt(proj.WorkspacePath)}
		if s.metadata != nil {
			if layout, err := s.registry.Layout(proj); err == nil {
				if meta, err := s.metadata.Read(layout.ContentRoot, layout.StoreRoot); err == nil {
					rec.Name, rec.Author = cmp.Or(meta.Title, rec.Name), meta.Author
				}
			}
		}
		records = append(records, rec)
	}
	return records
}

func (s *Service) SortMode() projectdomain.SortMode {
	if s == nil || s.registry == nil {
		return ""
	}
	return s.registry.SortMode()
}

func (s *Service) Info(path string) (book.BookMeta, error) {
	if s == nil || s.metadata == nil {
		return book.BookMeta{}, fmt.Errorf("Book metadata store is unavailable")
	}
	layout, err := s.metadataLayout(path)
	if err != nil {
		return book.BookMeta{}, err
	}
	return s.metadata.Read(layout.ContentRoot, layout.StoreRoot)
}

func (s *Service) UpdateInfo(path, title, author, description string) (book.BookMeta, error) {
	meta, err := s.Info(path)
	if err != nil {
		return book.BookMeta{}, err
	}
	meta.Title, meta.Author, meta.Description = cmp.Or(title, meta.Title), author, description
	layout, err := s.metadataLayout(path)
	if err != nil {
		return book.BookMeta{}, err
	}
	return s.metadata.Write(layout.ContentRoot, layout.StoreRoot, meta)
}

func (s *Service) Reorder(paths []string) error {
	if s == nil || s.registry == nil {
		return fmt.Errorf("project registry is unavailable")
	}
	return s.registry.ReorderBooks(paths)
}

func (s *Service) SetSortMode(mode projectdomain.SortMode) error {
	if s == nil || s.registry == nil {
		return fmt.Errorf("project registry is unavailable")
	}
	return s.registry.SetSortMode(mode)
}

func (s *Service) ProjectIDForPath(path string) (string, error) {
	if s == nil || s.registry == nil {
		return "", fmt.Errorf("project registry is unavailable")
	}
	rec, _, err := s.registry.ResolveByPath(path, true)
	return rec.ID, err
}

func (s *Service) GenerateCover(ctx context.Context, req CoverGenerateRequest) (imageasset.CoverResult, error) {
	absPath, meta, err := s.readValidatedBookMeta(req.Path)
	if err != nil {
		return imageasset.CoverResult{}, err
	}
	cfg, err := s.coverConfig(absPath)
	if err != nil {
		return imageasset.CoverResult{}, err
	}
	var preset imagepreset.Preset
	if strings.TrimSpace(req.Prompt) == "" {
		if preset, err = resolveBookCoverImagePreset(cfg, req.ImagePresetID); err != nil {
			return imageasset.CoverResult{}, err
		}
	}
	return imageasset.NewService().GenerateCover(ctx, &cfg, book.NewService(absPath), imageasset.CoverGenerateRequest{
		Provenance: imageasset.ProvenanceDirectory, Title: meta.Title, Description: meta.Description,
		Prompt: req.Prompt, Instruction: req.Instruction, ImagePresetID: preset.ID,
		ImagePresetPrompt: preset.PromptForTargets(imagepreset.TargetToolRequest), ProfileID: req.ProfileID,
	})
}

func (s *Service) UploadCover(path, filename string, data []byte) (imageasset.CoverResult, error) {
	absPath, err := validateWorkspacePath(path)
	if err != nil {
		return imageasset.CoverResult{}, err
	}
	return imageasset.NewService().UploadCover(book.NewService(absPath), imageasset.CoverUploadRequest{Filename: filename, Data: data})
}

func (s *Service) ReadCover(path string) ([]byte, string, error) {
	data, ct, _, err := s.ReadCoverConditional(path, "")
	return data, ct, err
}

// ReadCoverConditional validates ETag before reading the cover bytes from disk.
// When ifNoneMatch matches the current ETag, data is nil and notModified is true.
func (s *Service) ReadCoverConditional(path, ifNoneMatch string) (data []byte, contentType, etag string, err error) {
	absPath, err := validateWorkspacePath(path)
	if err != nil {
		return nil, "", "", err
	}
	absCover := filepath.Join(absPath, filepath.FromSlash(imageasset.CoverPath))
	info, err := os.Stat(absCover)
	if err != nil {
		return nil, "", "", err
	}
	if info.IsDir() {
		return nil, "", "", os.ErrNotExist
	}
	etag = fmt.Sprintf(`W/"%d-%d"`, info.Size(), info.ModTime().UnixNano())
	if strings.TrimSpace(ifNoneMatch) != "" && strings.TrimSpace(ifNoneMatch) == etag {
		return nil, "image/png", etag, nil
	}
	data, err = os.ReadFile(absCover)
	if err != nil {
		return nil, "", "", err
	}
	return data, "image/png", etag, nil
}

func (s *Service) Export(req BookExportRequest) (BookExportResult, error) {
	if BookExportFormat(strings.ToLower(strings.TrimSpace(string(req.Format)))) != BookExportFormatTXT {
		return BookExportResult{}, fmt.Errorf("%w: %s", ErrUnsupportedBookExportFormat, req.Format)
	}
	absPath, meta, err := s.readValidatedBookMeta(req.Path)
	if err != nil {
		return BookExportResult{}, err
	}
	result, err := book.NewService(absPath).ExportTextWithScope(meta, req.Scope)
	if err != nil {
		return BookExportResult{}, err
	}
	return BookExportResult{
		Filename:    bookExportFilename(meta, absPath, result.ScopeTitles, BookExportFormatTXT),
		ContentType: "text/plain; charset=utf-8", Data: []byte(result.Content), ChapterCount: result.ChapterCount,
	}, nil
}

func CoverUpdatedAt(workspace string) string {
	if strings.TrimSpace(workspace) == "" {
		return ""
	}
	absCover := filepath.Join(workspace, filepath.FromSlash(imageasset.CoverPath))
	if info, err := os.Stat(absCover); err == nil && !info.IsDir() {
		return info.ModTime().UTC().Format(time.RFC3339Nano)
	}
	return ""
}

func (s *Service) metadataLayout(path string) (projectdomain.Layout, error) {
	if s == nil || s.registry == nil {
		return projectdomain.Layout{}, fmt.Errorf("project registry is unavailable")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return projectdomain.Layout{}, fmt.Errorf("invalid Book path: %w", err)
	}
	_, layout, err := s.registry.ResolveByPath(abs, true)
	return layout, err
}

func (s *Service) readValidatedBookMeta(path string) (string, book.BookMeta, error) {
	absPath, err := validateWorkspacePath(path)
	if err != nil {
		return "", book.BookMeta{}, err
	}
	layout, err := s.metadataLayout(absPath)
	if err != nil {
		return "", book.BookMeta{}, err
	}
	meta, err := s.metadata.Read(layout.ContentRoot, layout.StoreRoot)
	return absPath, meta, err
}

func (s *Service) coverConfig(workspace string) (config.Config, error) {
	var projectConfigPath string
	if s.registry != nil {
		if rec, found, err := s.registry.FindByPath(workspace, false); err == nil && found {
			if layout, err := s.registry.Layout(rec); err == nil {
				projectConfigPath = layout.ConfigPath()
			}
		}
	}
	layered, err := config.LoadLayeredWithStartupConfigAt(s.dataDir, workspace, projectConfigPath)
	if err != nil {
		return config.Config{}, err
	}
	eff := layered.Effective
	cfg := config.Config{
		DefaultImageAPIProfileID: eff.DefaultImageAPIProfileID, ImageAPIEndpoints: eff.ImageAPIEndpoints,
		ImageAPIProfiles: eff.ImageAPIProfiles, DenovaDir: layered.Paths.DenovaDir,
		NovaDir: layered.Paths.DenovaDir, Workspace: workspace, IDEImagePresetID: eff.IDEImagePresetID,
	}
	config.ApplyImageAPIEnvironment(&cfg)
	return cfg, nil
}

func resolveBookCoverImagePreset(cfg config.Config, requestedID string) (imagepreset.Preset, error) {
	presetID := cmp.Or(imagepreset.NormalizeID(requestedID), imagepreset.NormalizeID(cfg.IDEImagePresetID), imagepreset.DefaultID)
	if strings.TrimSpace(cfg.DataDir()) == "" {
		return imagepreset.DefaultPreset(), nil
	}
	return imagepreset.NewLibrary(cfg.DataDir()).Get(presetID)
}

func validateWorkspacePath(path string) (string, error) {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("invalid path / 路径无效: %w", err)
	}
	if info, err := os.Stat(absPath); err != nil || !info.IsDir() {
		return "", fmt.Errorf("directory does not exist / 目录不存在: %s", absPath)
	}
	if projectType, err := projectdomain.DetectType(absPath); err != nil || projectType != projectdomain.TypeBook {
		return "", fmt.Errorf("not a valid book workspace / 不是有效的书籍工作区: %s", absPath)
	}
	return absPath, nil
}

func bookExportFilename(meta book.BookMeta, workspace string, scopeTitles []string, format BookExportFormat) string {
	name := cmp.Or(sanitizeDownloadFilenameBase(cmp.Or(strings.TrimSpace(meta.Title), filepath.Base(workspace))), "book")
	if len(scopeTitles) == 0 {
		return name + "." + string(format)
	}
	parts := []string{truncateFilenameSegment(name, maxScopedFilenameSegmentRunes)}
	for _, raw := range scopeTitles {
		if seg := truncateFilenameSegment(sanitizeDownloadFilenameBase(raw), maxScopedFilenameSegmentRunes); seg != "" {
			parts = append(parts, seg)
		}
	}
	return strings.Join(parts, "-") + "." + string(format)
}

func truncateFilenameSegment(value string, limit int) string {
	if runes := []rune(value); len(runes) > limit {
		return strings.Trim(string(runes[:limit]), ". -_")
	}
	return value
}

func sanitizeDownloadFilenameBase(value string) string {
	return strings.Trim(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		if strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(value)), ". ")
}
