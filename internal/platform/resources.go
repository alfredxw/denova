package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"denova/internal/portablepath"
	"denova/internal/revisionfile"
	workspacefs "denova/internal/workspace/fs"
)

const (
	MaxAssetBytes       = 32 << 20
	MaxLibraryItemBytes = 1 << 20
)

type AssetRef struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

type LibraryItem struct {
	ID               string    `json:"id"`
	Type             string    `json:"type"`
	Name             string    `json:"name"`
	Tags             []string  `json:"tags"`
	BriefDescription string    `json:"briefDescription"`
	UpdatedAt        string    `json:"updatedAt"`
	Enabled          bool      `json:"enabled"`
	Keywords         []string  `json:"keywords,omitempty"`
	Content          string    `json:"content,omitempty"`
	Image            *AssetRef `json:"image,omitempty"`
}

type LibraryPage struct {
	Items      []LibraryItem `json:"items"`
	Total      int           `json:"total"`
	NextOffset *int          `json:"nextOffset,omitempty"`
}

type LibraryWrite struct {
	Item         LibraryItem `json:"item"`
	BaseRevision string      `json:"baseRevision,omitempty"`
	SourceName   string      `json:"sourceName,omitempty"`
	SourceID     string      `json:"sourceId,omitempty"`
	SourceHash   string      `json:"sourceHash,omitempty"`
}

type LibraryCategory struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ContentDocument struct {
	Path             string  `json:"path"`
	Content          string  `json:"content,omitempty"`
	ExpectedRevision *string `json:"expectedRevision,omitempty"`
}

type ContentSource struct {
	URL    string `json:"url"`
	Ref    string `json:"ref,omitempty"`
	Path   string `json:"path,omitempty"`
	Commit string `json:"commit,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

type ResourceHost interface {
	LibraryCategories(context.Context, string) ([]LibraryCategory, error)
	LibraryItems(context.Context, string) ([]LibraryItem, error)
	ReadAsset(context.Context, string, string) ([]byte, error)
	ImageModels(context.Context, string) ([]ImageModel, error)
	GenerateImage(context.Context, string, string, ImageRequest) (ImageBytes, error)
}

type LibraryWriter interface {
	WriteLibraryItem(context.Context, string, LibraryWrite) (LibraryItem, error)
}

type ProjectContentHost interface {
	ReadProjectAsset(context.Context, string, string) ([]byte, error)
	ReadProjectContent(context.Context, string, string) (FileSnapshot, error)
	SaveProjectContent(context.Context, string, ContentDocument) (string, error)
	CreateProjectAsset(context.Context, string, string, []byte) error
}

type ResourceService struct {
	host ResourceHost
	mu   sync.Mutex
	live map[string]*imageOperation
}

func (m *Manager) ConfigureResources(host ResourceHost) {
	m.resources = &ResourceService{host: host, live: map[string]*imageOperation{}}
}

func registerResourceRoutes(handle apiRouteRegistrar) {
	handle("GET /library/categories", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		cats, err := r.manager.resources.host.LibraryCategories(req.Context(), caller.context.Scope.ProjectID)
		return writeJSONResult(w, cats, err)
	})
	handle("GET /library/items", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveLibraryList(w, req, caller)
	})
	handle("GET /library/items/{id}", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveLibraryItem(w, req, caller, req.PathValue("id"))
	})
	handle("POST /library/items", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveLibraryWrite(w, req, caller)
	})
	handle("GET /project-content/file", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveProjectContentFile(w, req, caller)
	})
	handle("PUT /project-content/file", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveProjectContentFile(w, req, caller)
	})
	handle("POST /project-content/assets", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveProjectContentAsset(w, req, r, caller, false)
	})
	handle("POST /project-content/adopt", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveProjectContentAsset(w, req, r, caller, true)
	})
	handle("GET /assets/content", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		if req.URL.Query().Get("kind") == "shared" {
			return r.manager.resources.serveSharedAsset(w, req, r, caller)
		}
		return r.manager.resources.serveAsset(w, req, r, caller)
	})
	handle("POST /assets/upload", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveSharedUpload(w, req, r, caller)
	})
	handle("GET /assets/documents", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveSharedDocuments(w, req, r, caller)
	})
	handle("GET /assets/document", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveSharedDocument(w, req, r, caller)
	})
	handle("PUT /assets/document", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		return r.manager.resources.serveSharedDocument(w, req, r, caller)
	})
	handle("POST /assets/source", func(w http.ResponseWriter, req *http.Request, r *Runtime, _ *activation) error {
		return r.manager.resources.serveContentSource(w, req, r)
	})
}

// --- Library ---

func (s *ResourceService) serveLibraryItem(w http.ResponseWriter, req *http.Request, caller *activation, id string) error {
	items, err := s.host.LibraryItems(req.Context(), caller.context.Scope.ProjectID)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		if len(item.Content) > MaxLibraryItemBytes {
			return failure("LIMIT_EXCEEDED", "Library content exceeds %d bytes", MaxLibraryItemBytes)
		}
		return writeOK(w, item)
	}
	return failure("NOT_FOUND", "Library item is unavailable")
}

func (s *ResourceService) serveLibraryList(w http.ResponseWriter, req *http.Request, caller *activation) error {
	items, err := s.host.LibraryItems(req.Context(), caller.context.Scope.ProjectID)
	if err != nil {
		return err
	}
	offset, limit := 0, 50
	if v := req.URL.Query().Get("offset"); v != "" {
		offset, err = strconv.Atoi(v)
	}
	if err != nil || offset < 0 {
		return failure("INVALID_ARGUMENT", "offset must be a nonnegative integer")
	}
	if v := req.URL.Query().Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
	}
	if err != nil || limit < 1 || limit > 100 {
		return failure("INVALID_ARGUMENT", "limit must be between 1 and 100")
	}
	query := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("query")))
	result := LibraryPage{Items: []LibraryItem{}}
	for _, item := range items {
		if query != "" && !strings.Contains(strings.ToLower(strings.Join([]string{item.Name, item.Type, item.BriefDescription, strings.Join(item.Tags, " "), strings.Join(item.Keywords, " ")}, " ")), query) {
			continue
		}
		if result.Total >= offset && len(result.Items) < limit {
			item.Content = ""
			result.Items = append(result.Items, item)
		}
		result.Total++
	}
	if offset < result.Total && len(result.Items) < result.Total-offset {
		next := offset + len(result.Items)
		result.NextOffset = &next
	}
	return writeOK(w, result)
}

func (s *ResourceService) serveLibraryWrite(w http.ResponseWriter, req *http.Request, caller *activation) error {
	host, ok := s.host.(LibraryWriter)
	if !ok {
		return failure("UNSUPPORTED", "Library writing is unavailable")
	}
	input, err := readJSONBody[LibraryWrite](req)
	if err != nil {
		return err
	}
	if strings.TrimSpace(input.Item.ID) == "" || len(input.Item.ID) > 200 ||
		strings.ContainsFunc(input.Item.ID, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' }) ||
		strings.TrimSpace(input.Item.Name) == "" || strings.TrimSpace(input.Item.Content) == "" || len(input.Item.Content) > MaxLibraryItemBytes {
		return failure("INVALID_ARGUMENT", "Library writing requires a stable ID, name and bounded content")
	}
	if input.Item.Image != nil {
		return failure("INVALID_ARGUMENT", "Library image adoption uses the native image workflow")
	}
	item, err := host.WriteLibraryItem(req.Context(), caller.context.Scope.ProjectID, input)
	if err != nil {
		return err
	}
	slog.Info("platform_library_item_saved", "package", caller.release.Manifest.ID, "project", caller.context.Scope.ProjectID, "item", item.ID)
	return writeOK(w, item)
}

// --- Assets & Raster validation ---

func (s *ResourceService) serveAsset(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation) error {
	name := req.URL.Query().Get("path")
	if err := portablepath.Validate(name); err != nil {
		return failure("INVALID_ARGUMENT", "Asset path must be a portable relative path")
	}
	data, err := s.readImageAsset(req.Context(), runtime, caller, AssetRef{Kind: req.URL.Query().Get("kind"), Path: name})
	if err != nil {
		return err
	}
	mimeType, err := rasterType(data)
	if err != nil {
		return err
	}
	writeSandboxedMedia(w, mimeType, data)
	return nil
}

func writeSandboxedMedia(w http.ResponseWriter, mimeType string, data []byte) {
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// ReadRasterAsset bounds a single file read and rejects links in every path component.
func ReadRasterAsset(directory, name string) ([]byte, error) {
	if err := portablepath.CheckNoCollision(directory, name); err != nil {
		return nil, failure("INVALID_ARGUMENT", "Invalid asset path: %v", err)
	}
	rootInfo, err := os.Lstat(directory)
	if err != nil {
		return nil, err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, failure("PERMISSION_DENIED", "Asset root must be a regular directory")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	current := ""
	for _, component := range strings.Split(name, "/") {
		current = filepath.Join(current, component)
		info, err := root.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, failure("PERMISSION_DENIED", "Asset paths cannot contain symbolic links")
		}
	}
	file, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, failure("PERMISSION_DENIED", "Asset must be a regular file")
	}
	if info.Size() > MaxAssetBytes {
		return nil, failure("LIMIT_EXCEEDED", "Asset exceeds %d bytes", MaxAssetBytes)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxAssetBytes+1))
	if err != nil {
		return nil, err
	}
	if _, err := rasterType(data); err != nil {
		return nil, err
	}
	return data, nil
}

func rasterType(data []byte) (string, error) {
	if len(data) > MaxAssetBytes {
		return "", failure("LIMIT_EXCEEDED", "Asset exceeds %d bytes", MaxAssetBytes)
	}
	mimeType := http.DetectContentType(data)
	if !slices.Contains([]string{"image/png", "image/jpeg", "image/webp", "image/gif"}, mimeType) {
		return "", failure("UNSUPPORTED", "Asset must be PNG, JPEG, WebP or GIF raster content")
	}
	return mimeType, nil
}

func mediaType(data []byte) (string, string, error) {
	if len(data) > MaxAssetBytes {
		return "", "", failure("LIMIT_EXCEEDED", "Media exceeds %d bytes", MaxAssetBytes)
	}
	mimeType := http.DetectContentType(data)
	ext := map[string]string{
		"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif",
		"audio/wave": ".wav", "audio/x-wav": ".wav", "audio/mpeg": ".mp3", "audio/ogg": ".ogg", "application/ogg": ".ogg", "audio/flac": ".flac",
	}[mimeType]
	if ext == "" {
		return "", "", failure("UNSUPPORTED", "Media must be a supported raster image or audio file")
	}
	return mimeType, ext, nil
}

// --- Shared extension content (media + JSON docs + GitHub content source) ---

func sharedContentDirectory(runtime *Runtime, caller *activation) (string, error) {
	_, layout, err := runtime.manager.registry.Resolve(caller.context.Scope.ProjectID, true)
	if err != nil {
		return "", err
	}
	if err := portablepath.CheckPath(layout.StoreRoot, "extensions/"+caller.release.Manifest.ID+"/content"); err != nil {
		return "", err
	}
	return filepath.Join(layout.StoreRoot, "extensions", caller.release.Manifest.ID, "content"), nil
}

func (s *ResourceService) serveSharedUpload(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation) error {
	directory, err := sharedContentDirectory(runtime, caller)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, MaxAssetBytes+1))
	if err != nil {
		return err
	}
	mimeType, ext, err := mediaType(data)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:]) + ext
	if err := portablepath.CheckPath(directory, "assets/"+name); err != nil {
		return err
	}
	file := filepath.Join(directory, "assets", name)
	_, err = revisionfile.ReplaceIfRevision(req.Context(), file, revisionfile.MissingRevision, data, revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700})
	if err != nil && !errors.Is(err, revisionfile.ErrRevisionConflict) {
		return err
	}
	if err != nil {
		if prev, readErr := os.ReadFile(file); readErr != nil || !bytes.Equal(prev, data) {
			return failure("DOCUMENT_CONFLICT", "Stored media no longer matches its content address")
		}
	}
	slog.Info("platform_media_adopted", "package", caller.release.Manifest.ID, "project", caller.context.Scope.ProjectID, "asset", name)
	return writeOK(w, GeneratedImage{Asset: AssetRef{Kind: "shared", Path: name}, MIMEType: mimeType, SizeBytes: len(data)})
}

func (s *ResourceService) serveSharedAsset(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation) error {
	directory, err := sharedContentDirectory(runtime, caller)
	if err != nil {
		return err
	}
	name := req.URL.Query().Get("path")
	if err := portablepath.CheckPath(directory, "assets/"+name); err != nil || strings.Contains(name, "/") || name == "" {
		return failure("INVALID_ARGUMENT", "Shared media requires a content-addressed filename")
	}
	data, err := os.ReadFile(filepath.Join(directory, "assets", name))
	if err != nil {
		return err
	}
	mimeType, _, err := mediaType(data)
	if err != nil {
		return err
	}
	writeSandboxedMedia(w, mimeType, data)
	return nil
}

func (s *ResourceService) serveSharedDocuments(w http.ResponseWriter, _ *http.Request, runtime *Runtime, caller *activation) error {
	directory, err := sharedContentDirectory(runtime, caller)
	if err != nil {
		return err
	}
	if err := portablepath.CheckPath(directory, "documents"); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(directory, "documents"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	names := []string{}
	seen := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		key := portablepath.FoldKey(entry.Name())
		if err := portablepath.ValidateComponent(entry.Name()); err != nil || !entry.Type().IsRegular() || seen[key] {
			return failure("INVALID_ARGUMENT", "Content documents must be regular portable files without case aliases")
		}
		seen[key] = true
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return writeOK(w, map[string]any{"items": names})
}

func (s *ResourceService) serveSharedDocument(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation) error {
	directory, err := sharedContentDirectory(runtime, caller)
	if err != nil {
		return err
	}
	if err := portablepath.CheckPath(directory, "documents"); err != nil {
		return err
	}
	docDir := filepath.Join(directory, "documents")
	var input ContentDocument
	if req.Method == http.MethodPut {
		if err := readRequest(req, &input); err != nil {
			return err
		}
	} else {
		input.Path = req.URL.Query().Get("path")
	}
	if err := portablepath.CheckPath(docDir, input.Path); err != nil || strings.Contains(input.Path, "/") || !strings.HasSuffix(input.Path, ".json") {
		return failure("INVALID_ARGUMENT", "Content documents require a portable JSON filename")
	}
	file := filepath.Join(docDir, input.Path)
	if req.Method == http.MethodGet {
		result, err := revisionfile.Read(req.Context(), file)
		if err != nil {
			return err
		}
		if !result.Exists {
			return failure("NOT_FOUND", "Content document does not exist")
		}
		return writeOK(w, FileSnapshot{Content: string(result.Content), Revision: result.Revision})
	}
	if !json.Valid([]byte(input.Content)) || len(input.Content) > MaxDefinitionBytes/2 {
		return failure("INVALID_ARGUMENT", "Content document requires bounded JSON content")
	}
	expected := revisionfile.MissingRevision
	if input.ExpectedRevision != nil {
		expected = *input.ExpectedRevision
	}
	result, err := revisionfile.ReplaceIfRevision(req.Context(), file, expected, []byte(input.Content), revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700})
	if err != nil {
		return err
	}
	return writeOK(w, map[string]string{"revision": result.Revision})
}

func (s *ResourceService) serveContentSource(w http.ResponseWriter, req *http.Request, runtime *Runtime) error {
	input, err := readJSONBody[ContentSource](req)
	if err != nil {
		return err
	}
	address, err := url.Parse(input.URL)
	if err != nil || address.Scheme != "https" || address.Host != "github.com" || address.User != nil || address.RawQuery != "" || address.Fragment != "" {
		return failure("INVALID_ARGUMENT", "Content sources require a public GitHub HTTPS URL")
	}
	parts := strings.Split(strings.Trim(address.Path, "/"), "/")
	var data []byte
	if len(parts) >= 6 && parts[2] == "releases" && parts[3] == "download" && githubName.MatchString(parts[0]) && githubName.MatchString(parts[1]) && strings.HasSuffix(parts[len(parts)-1], ".zip") {
		if input.SHA256 == "" {
			return failure("INVALID_ARGUMENT", "Release downloads require the expected ZIP SHA-256")
		}
		client := *runtime.manager.githubHTTP
		client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if len(via) >= 5 || next.URL.Scheme != "https" || next.URL.User != nil || next.URL.Port() != "" || !slices.Contains([]string{"github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com"}, next.URL.Hostname()) {
				return failure("PERMISSION_DENIED", "Release redirected outside GitHub asset origins")
			}
			return nil
		}
		outgoing, reqErr := http.NewRequestWithContext(req.Context(), http.MethodGet, input.URL, nil)
		if reqErr != nil {
			return reqErr
		}
		outgoing.Header.Set("User-Agent", "Denova")
		resp, err := client.Do(outgoing)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode != http.StatusOK:
			return failure("RUNTIME_UNAVAILABLE", "GitHub release returned HTTP %d", resp.StatusCode)
		case resp.ContentLength > MaxPackageBytes:
			return failure("LIMIT_EXCEEDED", "Release exceeds package size limit")
		}
		if data, err = io.ReadAll(io.LimitReader(resp.Body, MaxPackageBytes+1)); err != nil {
			return err
		}
	} else {
		source, files, err := runtime.manager.downloadGitHubSource(req.Context(), GitHubSource{URL: input.URL, Ref: input.Ref, Path: input.Path, Commit: input.Commit})
		if err != nil {
			return err
		}
		selected := map[string][]byte{}
		names := []string{}
		for name, content := range files {
			if source.Path == "." || strings.HasPrefix(name, source.Path+"/") {
				name = strings.TrimPrefix(name, source.Path+"/")
				selected[name], names = content, append(names, name)
			}
		}
		slices.Sort(names)
		var buf bytes.Buffer
		if err := writePackageArchive(Candidate{Files: names, files: selected}, &buf); err != nil {
			return err
		}
		data = buf.Bytes()
		w.Header().Set("X-Denova-Source-Commit", source.Commit)
	}
	if len(data) > MaxPackageBytes {
		return failure("LIMIT_EXCEEDED", "Source exceeds package size limit")
	}
	sum := sha256.Sum256(data)
	digest := fmt.Sprintf("%x", sum[:])
	if input.SHA256 != "" && !strings.EqualFold(input.SHA256, digest) {
		return failure("INVALID_ARGUMENT", "Source ZIP SHA-256 does not match")
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Denova-SHA256", digest)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return nil
}

// --- Declared Project content ---

func projectContentPath(caller *activation, p string) error {
	if portablepath.Validate(p) != nil {
		return failure("INVALID_ARGUMENT", "Content path must be portable and relative")
	}
	root, _, nested := strings.Cut(p, "/")
	if !nested || !slices.Contains(caller.release.Manifest.ProjectContent, root) {
		return failure("PERMISSION_DENIED", "Content path is outside declared Project directories")
	}
	return nil
}

func projectContentError(err error) error {
	if errors.Is(err, revisionfile.ErrRevisionConflict) {
		return failure("DOCUMENT_CONFLICT", "Project asset already exists with different content")
	}
	var fsErr *workspacefs.Error
	if errors.As(err, &fsErr) {
		if fsErr.Code == workspacefs.ErrorCodeNotFound {
			return failure("NOT_FOUND", "Project file does not exist")
		}
		if fsErr.Code == workspacefs.ErrorCodeConflict || fsErr.Code == workspacefs.ErrorCodeRevisionConflict {
			return failure("DOCUMENT_CONFLICT", "Project file changed; reload before saving")
		}
	}
	if os.IsNotExist(err) {
		return failure("NOT_FOUND", "Project file does not exist")
	}
	return err
}

func (s *ResourceService) serveProjectContentFile(w http.ResponseWriter, req *http.Request, caller *activation) error {
	files, ok := s.host.(ProjectContentHost)
	if !ok {
		return failure("NOT_CONFIGURED", "Project file service is unavailable")
	}
	projectID := caller.context.Scope.ProjectID
	var input ContentDocument
	if req.Method == http.MethodGet {
		input.Path = req.URL.Query().Get("path")
	} else if err := readRequest(req, &input); err != nil {
		return err
	}
	if err := projectContentPath(caller, input.Path); err != nil {
		return err
	}
	if req.Method == http.MethodGet {
		doc, err := files.ReadProjectContent(req.Context(), projectID, input.Path)
		if err != nil {
			return projectContentError(err)
		}
		if len(doc.Content) > MaxDefinitionBytes/2 {
			return failure("LIMIT_EXCEEDED", "Content must be bounded text")
		}
		return writeOK(w, FileSnapshot{Content: doc.Content, Revision: doc.Revision})
	}
	if len(input.Content) > MaxDefinitionBytes/2 {
		return failure("LIMIT_EXCEEDED", "Content exceeds the text limit")
	}
	revision, err := files.SaveProjectContent(req.Context(), projectID, input)
	if err != nil {
		return projectContentError(err)
	}
	slog.Info("platform_project_content_saved", "project", projectID, "package", caller.release.Manifest.ID, "path", input.Path)
	return writeOK(w, map[string]string{"revision": revision})
}

func (s *ResourceService) serveProjectContentAsset(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation, adopt bool) error {
	files, ok := s.host.(ProjectContentHost)
	if !ok {
		return failure("NOT_CONFIGURED", "Project file service is unavailable")
	}
	var targetPath string
	var data []byte
	var err error
	if adopt {
		input, err := readJSONBody[struct {
			Path  string   `json:"path"`
			Asset AssetRef `json:"asset"`
		}](req)
		if err != nil {
			return err
		}
		targetPath = input.Path
		if err := projectContentPath(caller, targetPath); err != nil {
			return err
		}
		data, err = s.readImageAsset(req.Context(), runtime, caller, input.Asset)
		if err != nil {
			return err
		}
	} else {
		targetPath = req.URL.Query().Get("path")
		if err := projectContentPath(caller, targetPath); err != nil {
			return err
		}
		if data, err = io.ReadAll(io.LimitReader(req.Body, MaxAssetBytes+1)); err != nil {
			return err
		}
	}
	mimeType, err := rasterType(data)
	if err != nil {
		return err
	}
	projectID := caller.context.Scope.ProjectID
	if err := files.CreateProjectAsset(req.Context(), projectID, targetPath, data); err != nil {
		return projectContentError(err)
	}
	slog.Info("platform_project_asset_adopted", "project", projectID, "package", caller.release.Manifest.ID, "path", targetPath)
	return writeOK(w, GeneratedImage{Asset: AssetRef{Kind: "project", Path: targetPath}, MIMEType: mimeType, SizeBytes: len(data)})
}

func (s *ResourceService) readImageAsset(ctx context.Context, runtime *Runtime, caller *activation, asset AssetRef) ([]byte, error) {
	if !slices.Contains(caller.grants, "assets.read") {
		return nil, failure("PERMISSION_DENIED", "assets.read is not granted")
	}
	if portablepath.Validate(asset.Path) != nil {
		return nil, failure("INVALID_ARGUMENT", "Invalid image path")
	}
	switch asset.Kind {
	case "project":
		if strings.HasPrefix(asset.Path, "assets/") {
			return s.host.ReadAsset(ctx, caller.context.Scope.ProjectID, asset.Path)
		}
		if !slices.Contains(caller.grants, "project.content.read") {
			return nil, failure("PERMISSION_DENIED", "project.content.read is not granted")
		}
		if err := projectContentPath(caller, asset.Path); err != nil {
			return nil, err
		}
		files, ok := s.host.(ProjectContentHost)
		if !ok {
			return nil, failure("NOT_CONFIGURED", "Project file service is unavailable")
		}
		return files.ReadProjectAsset(ctx, caller.context.Scope.ProjectID, asset.Path)
	case "generated":
		dir, err := imageResourceDirectory(runtime, caller)
		if err != nil {
			return nil, err
		}
		return ReadRasterAsset(filepath.Join(dir, "assets"), asset.Path)
	case "shared":
		dir, err := sharedContentDirectory(runtime, caller)
		if err != nil {
			return nil, err
		}
		if strings.Contains(asset.Path, "/") {
			return nil, failure("INVALID_ARGUMENT", "Shared image requires a filename")
		}
		return ReadRasterAsset(filepath.Join(dir, "assets"), asset.Path)
	default:
		return nil, failure("INVALID_ARGUMENT", "Unknown image asset kind")
	}
}
