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
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	imagegen "denova/internal/image/generation"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"
	workspacefs "denova/internal/workspace/fs"
)

const (
	MaxAssetBytes       = 32 << 20
	MaxLibraryItemBytes = 1 << 20
)

type (
	AssetRef struct {
		Kind string `json:"kind"`
		Path string `json:"path"`
	}
	LibraryItem struct {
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
	LibraryPage struct {
		Items      []LibraryItem `json:"items"`
		Total      int           `json:"total"`
		NextOffset *int          `json:"nextOffset,omitempty"`
	}
	LibraryWrite struct {
		Item         LibraryItem `json:"item"`
		BaseRevision string      `json:"baseRevision,omitempty"`
		SourceName   string      `json:"sourceName,omitempty"`
		SourceID     string      `json:"sourceId,omitempty"`
		SourceHash   string      `json:"sourceHash,omitempty"`
	}
	LibraryCategory struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	ContentDocument struct {
		Path             string  `json:"path"`
		Content          string  `json:"content,omitempty"`
		ExpectedRevision *string `json:"expectedRevision,omitempty"`
	}
	ContentSource struct {
		URL    string `json:"url"`
		Ref    string `json:"ref,omitempty"`
		Path   string `json:"path,omitempty"`
		Commit string `json:"commit,omitempty"`
		SHA256 string `json:"sha256,omitempty"`
	}
	ImageModel struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		ImageInput bool   `json:"imageInput"`
	}
	ImageRequest struct {
		Source       *AssetRef             `json:"source,omitempty"`
		References   []AssetRef            `json:"references,omitempty"`
		Mask         *AssetRef             `json:"mask,omitempty"`
		Selection    *imagegen.ImageRegion `json:"selection,omitempty"`
		Inputs       []imagegen.InputImage `json:"-"`
		InputMask    *imagegen.InputImage  `json:"-"`
		CommandID    string                `json:"commandId"`
		ModelSlot    string                `json:"modelSlot,omitempty"`
		ModelID      string                `json:"modelId,omitempty"`
		Prompt       string                `json:"prompt"`
		Size         string                `json:"size,omitempty"`
		AspectRatio  string                `json:"aspectRatio,omitempty"`
		Resolution   string                `json:"resolution,omitempty"`
		Quality      string                `json:"quality,omitempty"`
		OutputFormat string                `json:"outputFormat,omitempty"`
	}
	ImageBytes struct {
		Data          []byte
		RevisedPrompt string
	}
	GeneratedImage struct {
		Asset         AssetRef `json:"asset"`
		MIMEType      string   `json:"mimeType"`
		SizeBytes     int      `json:"sizeBytes"`
		RevisedPrompt string   `json:"revisedPrompt,omitempty"`
	}
	ImageResult struct {
		CommandID string           `json:"commandId"`
		ModelID   string           `json:"modelId,omitempty"`
		Status    string           `json:"status"`
		Images    []GeneratedImage `json:"images"`
		Error     *Error           `json:"error,omitempty"`
	}
	imageReceipt struct {
		Version   int         `json:"version"`
		InputHash string      `json:"inputHash"`
		Result    ImageResult `json:"result"`
	}
	imageOperation struct {
		runtime *Runtime
		ctx     context.Context
		cancel  context.CancelFunc
		receipt imageReceipt
		done    chan struct{}
	}
	projectContentArchive struct {
		Format   int    `json:"format"`
		PluginID string `json:"pluginId"`
	}
	ResourceHost interface {
		LibraryCategories(context.Context, string) ([]LibraryCategory, error)
		LibraryItems(context.Context, string) ([]LibraryItem, error)
		WriteLibraryItem(context.Context, string, LibraryWrite) (LibraryItem, error)
		ReadAsset(context.Context, string, string) ([]byte, error)
		ReadProjectAsset(context.Context, string, string) ([]byte, error)
		ReadProjectContent(context.Context, string, string) (FileSnapshot, error)
		SaveProjectContent(context.Context, string, ContentDocument) (string, error)
		CreateProjectAsset(context.Context, string, string, []byte) error
		ImageModels(context.Context, string) ([]ImageModel, error)
		GenerateImage(context.Context, string, string, ImageRequest) (ImageBytes, error)
	}
	ResourceService struct {
		host ResourceHost
		mu   sync.Mutex
		live map[string]*imageOperation
	}
)

func (m *Manager) ConfigureResources(host ResourceHost) {
	m.resources = &ResourceService{host: host, live: map[string]*imageOperation{}}
}

func (s *ResourceService) StopRuntime(ctx context.Context, runtime *Runtime) error {
	s.mu.Lock()
	pending := []<-chan struct{}{}
	for _, op := range s.live {
		if op.runtime == runtime {
			op.cancel()
			pending = append(pending, op.done)
		}
	}
	s.mu.Unlock()
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func registerResourceRoutes(handle apiRouteRegistrar) {
	read := func(pat string, fn func(*ResourceService, *http.Request, *Runtime, *activation) (any, error)) {
		handleRead(handle, pat, func(req *http.Request, r *Runtime, c *activation) (any, error) {
			return fn(r.manager.resources, req, r, c)
		})
	}
	read("GET /library/categories", func(s *ResourceService, req *http.Request, _ *Runtime, c *activation) (any, error) {
		return s.host.LibraryCategories(req.Context(), c.context.Scope.ProjectID)
	})
	read("GET /library/items", func(s *ResourceService, req *http.Request, _ *Runtime, c *activation) (any, error) {
		return s.libraryList(req, c)
	})
	read("GET /library/items/{id}", func(s *ResourceService, req *http.Request, _ *Runtime, c *activation) (any, error) {
		return s.libraryItem(req, c, req.PathValue("id"))
	})
	handleJSON(handle, "POST /library/items", 0, func(req *http.Request, r *Runtime, c *activation, in LibraryWrite) (any, error) {
		return r.manager.resources.writeLibraryItem(req, c, in)
	})
	for _, m := range []string{"GET", "PUT"} {
		handle(m+" /project-content/file", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
			return r.manager.resources.serveProjectContentFile(w, req, c)
		})
		handle(m+" /assets/document", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
			return r.manager.resources.serveSharedDocument(w, req, r, c)
		})
	}
	read("POST /project-content/assets", func(s *ResourceService, req *http.Request, r *Runtime, c *activation) (any, error) {
		return s.projectContentAsset(req, r, c, false)
	})
	read("POST /project-content/adopt", func(s *ResourceService, req *http.Request, r *Runtime, c *activation) (any, error) {
		return s.projectContentAsset(req, r, c, true)
	})
	handle("GET /assets/content", func(w http.ResponseWriter, req *http.Request, r *Runtime, c *activation) error {
		return r.manager.resources.serveAssetContent(w, req, r, c)
	})
	read("POST /assets/upload", func(s *ResourceService, req *http.Request, r *Runtime, c *activation) (any, error) {
		return s.sharedUpload(req, r, c)
	})
	read("GET /assets/documents", func(s *ResourceService, _ *http.Request, r *Runtime, c *activation) (any, error) {
		return s.sharedDocuments(r, c)
	})
	handle("POST /assets/source", func(w http.ResponseWriter, req *http.Request, r *Runtime, _ *activation) error {
		return r.manager.resources.serveContentSource(w, req, r)
	})
	read("GET /images/models", func(s *ResourceService, req *http.Request, _ *Runtime, c *activation) (any, error) {
		return s.host.ImageModels(req.Context(), c.context.Scope.ProjectID)
	})
	handleStatusJSON(handle, "POST /images/generations", func(req *http.Request, r *Runtime, c *activation, in ImageRequest) (int, any, error) {
		res, err := r.manager.resources.startImage(req.Context(), r, c, in)
		if res.Status == "running" {
			return http.StatusAccepted, res, err
		}
		return http.StatusOK, res, err
	})
	read("GET /images/generations/{commandId}", func(s *ResourceService, req *http.Request, r *Runtime, c *activation) (any, error) {
		return s.imageStatus(r, c, req.PathValue("commandId"), false)
	})
	read("POST /images/generations/{commandId}/cancel", func(s *ResourceService, req *http.Request, r *Runtime, c *activation) (any, error) {
		return s.imageStatus(r, c, req.PathValue("commandId"), true)
	})
}

// --- Library ---

func (s *ResourceService) libraryItem(req *http.Request, caller *activation, id string) (LibraryItem, error) {
	items, err := s.host.LibraryItems(req.Context(), caller.context.Scope.ProjectID)
	if err != nil {
		return LibraryItem{}, err
	}
	idx := slices.IndexFunc(items, func(it LibraryItem) bool { return it.ID == id })
	if idx < 0 {
		return LibraryItem{}, failure("NOT_FOUND", "Library item is unavailable")
	}
	if len(items[idx].Content) > MaxLibraryItemBytes {
		return LibraryItem{}, failure("LIMIT_EXCEEDED", "Library content exceeds %d bytes", MaxLibraryItemBytes)
	}
	return items[idx], nil
}

func (s *ResourceService) libraryList(req *http.Request, caller *activation) (LibraryPage, error) {
	items, err := s.host.LibraryItems(req.Context(), caller.context.Scope.ProjectID)
	if err != nil {
		return LibraryPage{}, err
	}
	offset, limit := 0, 50
	if v := req.URL.Query().Get("offset"); v != "" {
		offset, err = strconv.Atoi(v)
	}
	if err != nil || offset < 0 {
		return LibraryPage{}, failure("INVALID_ARGUMENT", "offset must be a nonnegative integer")
	}
	if v := req.URL.Query().Get("limit"); v != "" {
		limit, err = strconv.Atoi(v)
	}
	if err != nil || limit < 1 || limit > 100 {
		return LibraryPage{}, failure("INVALID_ARGUMENT", "limit must be between 1 and 100")
	}
	query, res := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("query"))), LibraryPage{Items: []LibraryItem{}}
	for _, item := range items {
		if query != "" && !strings.Contains(strings.ToLower(strings.Join([]string{item.Name, item.Type, item.BriefDescription, strings.Join(item.Tags, " "), strings.Join(item.Keywords, " ")}, " ")), query) {
			continue
		}
		if res.Total >= offset && len(res.Items) < limit {
			item.Content = ""
			res.Items = append(res.Items, item)
		}
		res.Total++
	}
	if offset < res.Total && len(res.Items) < res.Total-offset {
		next := offset + len(res.Items)
		res.NextOffset = &next
	}
	return res, nil
}

func (s *ResourceService) writeLibraryItem(req *http.Request, caller *activation, input LibraryWrite) (LibraryItem, error) {
	if strings.TrimSpace(input.Item.ID) == "" || len(input.Item.ID) > 200 ||
		strings.ContainsFunc(input.Item.ID, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' }) ||
		strings.TrimSpace(input.Item.Name) == "" || strings.TrimSpace(input.Item.Content) == "" || len(input.Item.Content) > MaxLibraryItemBytes {
		return LibraryItem{}, failure("INVALID_ARGUMENT", "Library writing requires a stable ID, name and bounded content")
	}
	if input.Item.Image != nil {
		return LibraryItem{}, failure("INVALID_ARGUMENT", "Library image adoption uses the native image workflow")
	}
	item, err := s.host.WriteLibraryItem(req.Context(), caller.context.Scope.ProjectID, input)
	if err == nil {
		slog.Info("platform_library_item_saved", "package", caller.release.Manifest.ID, "project", caller.context.Scope.ProjectID, "item", item.ID)
	}
	return item, err
}

// --- Media detection & raster assets ---

func detectMediaType(data []byte, limit int, allowAudio bool, invalidCode string) (string, string, error) {
	if len(data) > limit {
		return "", "", failure("LIMIT_EXCEEDED", "Media exceeds %d bytes", limit)
	}
	mimeType := http.DetectContentType(data)
	ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "image/gif": ".gif"}[mimeType]
	if ext == "" && allowAudio {
		ext = map[string]string{"audio/wave": ".wav", "audio/x-wav": ".wav", "audio/mpeg": ".mp3", "audio/ogg": ".ogg", "application/ogg": ".ogg", "audio/flac": ".flac"}[mimeType]
	}
	if ext == "" {
		return "", "", failure(invalidCode, "Unsupported media type %s", mimeType)
	}
	return mimeType, ext, nil
}

// ReadRasterAsset bounds a single file read and rejects links in every path component.
func ReadRasterAsset(directory, name string) ([]byte, error) {
	if err := portablepath.CheckPath(directory, name); err != nil {
		return nil, failure("INVALID_ARGUMENT", "Invalid asset path: %v", err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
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
	data, err := readLimited(file, MaxAssetBytes, "Asset")
	if err != nil {
		return nil, err
	}
	_, _, err = detectMediaType(data, MaxAssetBytes, false, "UNSUPPORTED")
	return data, err
}

func (s *ResourceService) serveAssetContent(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation) error {
	kind, name := req.URL.Query().Get("kind"), req.URL.Query().Get("path")
	var data []byte
	var err error
	allowAudio := kind == "shared"
	if allowAudio {
		if name == "" || strings.Contains(name, "/") {
			return failure("INVALID_ARGUMENT", "Shared media requires a content-addressed filename")
		}
		file, pathErr := sharedContentPath(runtime, caller, "assets/"+name)
		if pathErr != nil {
			return failure("INVALID_ARGUMENT", "Shared media requires a content-addressed filename")
		}
		data, err = os.ReadFile(file)
	} else {
		if portablepath.Validate(name) != nil {
			return failure("INVALID_ARGUMENT", "Asset path must be a portable relative path")
		}
		data, err = s.readImageAsset(req.Context(), runtime, caller, AssetRef{Kind: kind, Path: name})
	}
	if err != nil {
		return err
	}
	mimeType, _, err := detectMediaType(data, MaxAssetBytes, allowAudio, "UNSUPPORTED")
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return nil
}

// --- Shared extension content, project content & archives ---

func (m *Manager) projectExtensionPath(projectID, pluginID, sub string) (string, error) {
	if err := validateID(pluginID); err != nil {
		return "", err
	}
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		return "", err
	}
	relative := "extensions/" + pluginID + "/" + sub
	if err := portablepath.CheckPath(layout.StoreRoot, relative); err != nil {
		return "", err
	}
	return filepath.Join(layout.StoreRoot, filepath.FromSlash(relative)), nil
}

func sharedContentPath(runtime *Runtime, caller *activation, sub string) (string, error) {
	if sub == "" {
		return runtime.manager.projectExtensionPath(caller.context.Scope.ProjectID, caller.release.Manifest.ID, "content")
	}
	return runtime.manager.projectExtensionPath(caller.context.Scope.ProjectID, caller.release.Manifest.ID, "content/"+sub)
}

func (s *ResourceService) sharedUpload(req *http.Request, runtime *Runtime, caller *activation) (GeneratedImage, error) {
	data, err := readLimited(req.Body, MaxAssetBytes, "Media")
	if err != nil {
		return GeneratedImage{}, err
	}
	mimeType, ext, err := detectMediaType(data, MaxAssetBytes, true, "UNSUPPORTED")
	if err != nil {
		return GeneratedImage{}, err
	}
	sum := sha256.Sum256(data)
	name := hex.EncodeToString(sum[:]) + ext
	file, err := sharedContentPath(runtime, caller, "assets/"+name)
	if err != nil {
		return GeneratedImage{}, err
	}
	if _, err := revisionfile.ReplaceIfRevision(req.Context(), file, revisionfile.MissingRevision, data, defaultFileOpts); errors.Is(err, revisionfile.ErrRevisionConflict) {
		if prev, readErr := os.ReadFile(file); readErr != nil || !bytes.Equal(prev, data) {
			return GeneratedImage{}, failure("DOCUMENT_CONFLICT", "Stored media no longer matches its content address")
		}
	} else if err != nil {
		return GeneratedImage{}, err
	}
	slog.Info("platform_media_adopted", "package", caller.release.Manifest.ID, "project", caller.context.Scope.ProjectID, "asset", name)
	return GeneratedImage{Asset: AssetRef{Kind: "shared", Path: name}, MIMEType: mimeType, SizeBytes: len(data)}, nil
}

func (s *ResourceService) sharedDocuments(runtime *Runtime, caller *activation) (map[string]any, error) {
	docDir, err := sharedContentPath(runtime, caller, "documents")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(docDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	names, seen := []string{}, map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		if portablepath.ValidateComponent(entry.Name()) != nil || !entry.Type().IsRegular() || seen[portablepath.FoldKey(entry.Name())] {
			return nil, failure("INVALID_ARGUMENT", "Content documents must be regular portable files without case aliases")
		}
		seen[portablepath.FoldKey(entry.Name())] = true
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return map[string]any{"items": names}, nil
}

func (s *ResourceService) serveSharedDocument(w http.ResponseWriter, req *http.Request, runtime *Runtime, caller *activation) error {
	docDir, err := sharedContentPath(runtime, caller, "documents")
	if err != nil {
		return err
	}
	input, err := readContentInput(req)
	if err != nil {
		return err
	}
	if portablepath.CheckPath(docDir, input.Path) != nil || strings.Contains(input.Path, "/") || !strings.HasSuffix(input.Path, ".json") {
		return failure("INVALID_ARGUMENT", "Content documents require a portable JSON filename")
	}
	return serveLocalRevisionFile(w, req, filepath.Join(docDir, input.Path), input, func(content string) error {
		if !json.Valid([]byte(content)) || len(content) > MaxDefinitionBytes/2 {
			return failure("INVALID_ARGUMENT", "Content document requires bounded JSON content")
		}
		return nil
	}, false, false)
}

func (s *ResourceService) serveContentSource(w http.ResponseWriter, req *http.Request, runtime *Runtime) error {
	input, err := readJSONBody[ContentSource](req)
	if err != nil {
		return err
	}
	u, err := url.Parse(input.URL)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return failure("INVALID_ARGUMENT", "Content sources require a public GitHub HTTPS URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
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
		out, err := http.NewRequestWithContext(req.Context(), http.MethodGet, input.URL, nil)
		if err != nil {
			return err
		}
		out.Header.Set("User-Agent", "Denova")
		resp, err := client.Do(out)
		if err != nil {
			return err
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return failure("RUNTIME_UNAVAILABLE", "GitHub release returned HTTP %d", resp.StatusCode)
		}
		if resp.ContentLength > MaxPackageBytes {
			_ = resp.Body.Close()
			return failure("LIMIT_EXCEEDED", "Release exceeds package size limit")
		}
		if data, err = readLimitedClose(resp.Body, MaxPackageBytes, "Release"); err != nil {
			return err
		}
	} else {
		source, files, err := runtime.manager.downloadGitHubSource(req.Context(), GitHubSource{URL: input.URL, Ref: input.Ref, Path: input.Path, Commit: input.Commit}, ".")
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		if err := writeFilesZIP(stripSubtree(files, source.Path), nil, &buf); err != nil {
			return err
		}
		data = buf.Bytes()
		w.Header().Set("X-Denova-Source-Commit", source.Commit)
	}
	if len(data) > MaxPackageBytes {
		return failure("LIMIT_EXCEEDED", "Source exceeds package size limit")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if input.SHA256 != "" && !strings.EqualFold(input.SHA256, digest) {
		return failure("INVALID_ARGUMENT", "Source ZIP SHA-256 does not match")
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("X-Denova-SHA256", digest)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
	return nil
}

func projectContentPath(caller *activation, p string) error {
	if portablepath.Validate(p) != nil {
		return failure("INVALID_ARGUMENT", "Content path must be portable and relative")
	}
	if root, _, nested := strings.Cut(p, "/"); !nested || !slices.Contains(caller.release.Manifest.ProjectContent, root) {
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
		switch fsErr.Code {
		case workspacefs.ErrorCodeNotFound:
			return failure("NOT_FOUND", "Project file does not exist")
		case workspacefs.ErrorCodeConflict, workspacefs.ErrorCodeRevisionConflict:
			return failure("DOCUMENT_CONFLICT", "Project file changed; reload before saving")
		}
	}
	if os.IsNotExist(err) {
		return failure("NOT_FOUND", "Project file does not exist")
	}
	return err
}

func (s *ResourceService) serveProjectContentFile(w http.ResponseWriter, req *http.Request, caller *activation) error {
	projectID := caller.context.Scope.ProjectID
	input, err := readContentInput(req)
	if err != nil {
		return err
	}
	if err := projectContentPath(caller, input.Path); err != nil {
		return err
	}
	if req.Method == http.MethodGet {
		doc, err := s.host.ReadProjectContent(req.Context(), projectID, input.Path)
		if err != nil {
			return projectContentError(err)
		}
		if len(doc.Content) > MaxDefinitionBytes/2 {
			return failure("LIMIT_EXCEEDED", "Content must be bounded text")
		}
		return writeOK(w, doc)
	}
	if len(input.Content) > MaxDefinitionBytes/2 {
		return failure("LIMIT_EXCEEDED", "Content exceeds the text limit")
	}
	rev, err := s.host.SaveProjectContent(req.Context(), projectID, input)
	if err != nil {
		return projectContentError(err)
	}
	slog.Info("platform_project_content_saved", "project", projectID, "package", caller.release.Manifest.ID, "path", input.Path)
	return writeOK(w, map[string]string{"revision": rev})
}

func (s *ResourceService) projectContentAsset(req *http.Request, runtime *Runtime, caller *activation, adopt bool) (GeneratedImage, error) {
	var targetPath string
	var asset AssetRef
	if adopt {
		in, err := readJSONBody[struct {
			Path  string   `json:"path"`
			Asset AssetRef `json:"asset"`
		}](req)
		if err != nil {
			return GeneratedImage{}, err
		}
		targetPath, asset = in.Path, in.Asset
	} else {
		targetPath = req.URL.Query().Get("path")
	}
	if err := projectContentPath(caller, targetPath); err != nil {
		return GeneratedImage{}, err
	}
	var data []byte
	var err error
	if adopt {
		data, err = s.readImageAsset(req.Context(), runtime, caller, asset)
	} else {
		data, err = readLimited(req.Body, MaxAssetBytes, "Asset")
	}
	if err != nil {
		return GeneratedImage{}, err
	}
	mimeType, _, err := detectMediaType(data, MaxAssetBytes, false, "UNSUPPORTED")
	if err != nil {
		return GeneratedImage{}, err
	}
	projectID := caller.context.Scope.ProjectID
	if err := s.host.CreateProjectAsset(req.Context(), projectID, targetPath, data); err != nil {
		return GeneratedImage{}, projectContentError(err)
	}
	slog.Info("platform_project_asset_adopted", "project", projectID, "package", caller.release.Manifest.ID, "path", targetPath)
	return GeneratedImage{Asset: AssetRef{Kind: "project", Path: targetPath}, MIMEType: mimeType, SizeBytes: len(data)}, nil
}

func (s *ResourceService) readImageAsset(ctx context.Context, runtime *Runtime, caller *activation, asset AssetRef) ([]byte, error) {
	if !caller.hasGrant("assets.read") {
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
		if !caller.hasGrant("project.content.read") {
			return nil, failure("PERMISSION_DENIED", "project.content.read is not granted")
		}
		if err := projectContentPath(caller, asset.Path); err != nil {
			return nil, err
		}
		return s.host.ReadProjectAsset(ctx, caller.context.Scope.ProjectID, asset.Path)
	case "generated":
		dir, err := imageResourceDirectory(runtime, caller)
		if err != nil {
			return nil, err
		}
		return ReadRasterAsset(filepath.Join(dir, "assets"), asset.Path)
	case "shared":
		if strings.Contains(asset.Path, "/") {
			return nil, failure("INVALID_ARGUMENT", "Shared image requires a filename")
		}
		dir, err := sharedContentPath(runtime, caller, "assets")
		if err != nil {
			return nil, err
		}
		return ReadRasterAsset(dir, asset.Path)
	default:
		return nil, failure("INVALID_ARGUMENT", "Unknown image asset kind")
	}
}

func validateProjectContent(files map[string][]byte) error {
	for name, data := range files {
		folder, base, ok := strings.Cut(name, "/")
		if !ok || strings.Contains(base, "/") {
			return failure("INVALID_ARGUMENT", "Invalid plugin content path %s", name)
		}
		switch folder {
		case "documents":
			if !strings.HasSuffix(base, ".json") || len(data) > MaxDefinitionBytes/2 || !json.Valid(data) {
				return failure("INVALID_ARGUMENT", "Invalid plugin JSON document %s", name)
			}
		case "assets":
			_, ext, err := detectMediaType(data, MaxAssetBytes, true, "UNSUPPORTED")
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			if base != hex.EncodeToString(sum[:])+ext {
				return failure("INVALID_ARGUMENT", "Asset content address does not match %s", name)
			}
		default:
			return failure("INVALID_ARGUMENT", "Unsupported plugin content folder %s", folder)
		}
	}
	return nil
}

func (m *Manager) ExportProjectPluginContent(projectID, pluginID string, writer io.Writer) error {
	dir, err := m.projectExtensionPath(projectID, pluginID, "content")
	if err != nil {
		return err
	}
	if err := portablepath.PreflightTree(dir); err != nil {
		return failure("NOT_FOUND", "Plugin Project content is unavailable: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := readArchiveFiles(root.FS(), []string{"."}, MaxAssetBytes)
	if err != nil {
		return err
	}
	if err := validateProjectContent(files); err != nil {
		return err
	}
	// Refuse a changing snapshot, including media added while a board is saved.
	if current, err := readArchiveFiles(root.FS(), []string{"."}, MaxAssetBytes); err != nil {
		return err
	} else if !maps.EqualFunc(files, current, bytes.Equal) {
		return failure("DOCUMENT_CONFLICT", "Plugin content changed during export; export again")
	}
	files["content.json"], _ = json.Marshal(projectContentArchive{Format: 1, PluginID: pluginID})
	names, err := packageFileNames(files)
	if err != nil {
		return err
	}
	if err := writeFilesZIP(files, names, writer); err != nil {
		return err
	}
	slog.Info("platform_project_content_exported", "plugin", pluginID, "project", projectID)
	return nil
}

// Import only into an empty destination; existing author content is never overwritten.
func (m *Manager) ImportProjectPluginContent(projectID, pluginID string, raw []byte) error {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	for _, rt := range m.runtimes {
		if rt.owner.context.Scope.ProjectID == projectID && rt.uses(Plugin, pluginID) {
			return failure("DOCUMENT_CONFLICT", "Close this Project's plugin before importing its content")
		}
	}
	dir, err := m.projectExtensionPath(projectID, pluginID, "content")
	if err != nil {
		return err
	}
	files, err := readZIPFiles(raw, MaxAssetBytes, nil)
	if err != nil {
		return err
	}
	meta, err := decodeAs[projectContentArchive](files["content.json"])
	if err != nil {
		return err
	}
	if meta.Format != 1 || meta.PluginID != pluginID {
		return failure("INVALID_ARGUMENT", "Content archive format or plugin identity does not match")
	}
	delete(files, "content.json")
	if err := validateProjectContent(files); err != nil {
		return err
	}
	if len(files) == 0 {
		return failure("INVALID_ARGUMENT", "Content archive is empty")
	}
	if entries, err := os.ReadDir(dir); err != nil && !os.IsNotExist(err) {
		return err
	} else if len(entries) > 0 {
		return failure("DOCUMENT_CONFLICT", "Project already contains this plugin's content; choose an empty Project")
	}
	staging, err := stageFiles(filepath.Dir(dir), ".content-import-", files)
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	if err := os.Remove(dir); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(staging, dir); err != nil {
		return err
	}
	slog.Info("platform_project_content_imported", "plugin", pluginID, "project", projectID)
	return nil
}

// --- Scoped image generation & receipts ---

func (s *ResourceService) imageStatus(runtime *Runtime, caller *activation, commandID string, cancel bool) (ImageResult, error) {
	if !validImageCommand(commandID) {
		return ImageResult{}, failure("NOT_FOUND", "Unknown image route")
	}
	dir, err := imageResourceDirectory(runtime, caller)
	if err != nil {
		return ImageResult{}, err
	}
	key := imageReceiptPath(dir, commandID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if cancel {
		if op := s.live[key]; op != nil {
			op.cancel()
			slog.Info("platform_image_cancel_requested", "package", caller.release.Manifest.ID, "command", commandID)
		}
	}
	receipt, err := s.imageReceipt(key)
	return receipt.Result, err
}

func validImageCommand(cmd string) bool {
	return len(cmd) > 0 && len(cmd) <= 128 && !strings.ContainsAny(cmd, "/\\") && strings.TrimSpace(cmd) == cmd
}

func imageResourceDirectory(runtime *Runtime, caller *activation) (string, error) {
	scope := caller.context.Scope
	if caller.release.Ref.Package.Kind != Plugin || caller.context.Environment != "installed" || (scope.Kind != "project" && scope.Kind != "session") {
		return caller.dataDir + "-resources", nil
	}
	return runtime.manager.projectExtensionPath(scope.ProjectID, caller.release.Manifest.ID, "images")
}

func imageReceiptPath(directory, command string) string {
	return filepath.Join(directory, "requests", stableID(command)+".json")
}

func (s *ResourceService) imageReceipt(key string) (imageReceipt, error) {
	if cur := s.live[key]; cur != nil {
		return cur.receipt, nil
	}
	receipt, err := readJSONAs[imageReceipt](key)
	if err != nil {
		return receipt, err
	}
	if receipt.Version != 1 {
		return receipt, failure("UNSUPPORTED", "Unknown image request record version")
	}
	switch receipt.Result.Status {
	case "running":
		receipt.Result.Status = "interrupted"
		_, receipt.Result.Error = ErrorResponse(failure("RUNTIME_UNAVAILABLE", "Image generation was interrupted; a new command is required to retry"))
		return receipt, writeJSON(key, receipt)
	case "completed", "failed", "cancelled", "interrupted":
		return receipt, nil
	default:
		return receipt, failure("INVALID_ARGUMENT", "Unknown image request state")
	}
}

func (s *ResourceService) startImage(reqCtx context.Context, runtime *Runtime, caller *activation, input ImageRequest) (ImageResult, error) {
	if !validImageCommand(input.CommandID) || strings.TrimSpace(input.Prompt) == "" || len(input.Prompt) > 64<<10 {
		return ImageResult{}, failure("INVALID_ARGUMENT", "Image command is required and prompt must contain 1 to 65536 bytes")
	}
	if (input.ModelID == "") == (input.ModelSlot == "") {
		return ImageResult{}, failure("INVALID_ARGUMENT", "Select exactly one modelId or modelSlot")
	}
	profileID := input.ModelID
	if input.ModelSlot != "" {
		if !slices.ContainsFunc(caller.release.Manifest.ModelSlots, func(slot ModelSlot) bool { return slot.ID == input.ModelSlot && slot.Kind == "image" }) {
			return ImageResult{}, failure("PERMISSION_DENIED", "A declared image model slot is required")
		}
		profileID = runtime.models[modelSlotKey(caller.release.Ref.Package.Kind, caller.release.Manifest.ID, input.ModelSlot)]
	} else if models, err := s.host.ImageModels(reqCtx, caller.context.Scope.ProjectID); err != nil {
		return ImageResult{}, err
	} else if !slices.ContainsFunc(models, func(model ImageModel) bool { return model.ID == profileID }) {
		return ImageResult{}, failure("NOT_CONFIGURED", "Selected image model is unavailable; choose another model")
	}
	if profileID == "" {
		return ImageResult{}, failure("NOT_CONFIGURED", "Select an image model for %s", input.ModelSlot)
	}
	if len(input.References) > 12 || ((input.Mask != nil || input.Selection != nil) && input.Source == nil) {
		return ImageResult{}, failure("INVALID_ARGUMENT", "Use at most 12 references; region edits require a source image")
	}
	if input.Selection != nil && !imagegen.ValidRegion(*input.Selection) {
		return ImageResult{}, failure("INVALID_ARGUMENT", "Selection must be inside the source image")
	}
	total := 0
	loadInput := func(asset AssetRef) (imagegen.InputImage, error) {
		data, err := s.readImageAsset(reqCtx, runtime, caller, asset)
		if err != nil {
			return imagegen.InputImage{}, err
		}
		mimeType, _, err := detectMediaType(data, MaxAssetBytes, false, "UNSUPPORTED")
		if err != nil {
			return imagegen.InputImage{}, err
		}
		if total += len(data); total > MaxAssetBytes {
			return imagegen.InputImage{}, failure("LIMIT_EXCEEDED", "Combined image inputs exceed 32 MiB")
		}
		return imagegen.InputImage{Data: data, MIMEType: mimeType}, nil
	}
	assets := slices.Clone(input.References)
	if input.Source != nil {
		assets = append([]AssetRef{*input.Source}, assets...)
	}
	for _, asset := range assets {
		img, err := loadInput(asset)
		if err != nil {
			return ImageResult{}, err
		}
		input.Inputs = append(input.Inputs, img)
	}
	if input.Mask != nil {
		img, err := loadInput(*input.Mask)
		if err != nil {
			return ImageResult{}, err
		}
		input.InputMask = &img
	}
	hashInput := []any{input, profileID}
	if len(input.Inputs) > 0 {
		hashInput = append(hashInput, input.Inputs, input.InputMask)
	}
	encoded, err := json.Marshal(hashInput)
	if err != nil {
		return ImageResult{}, err
	}
	hash := stableID(string(encoded))
	dir, err := imageResourceDirectory(runtime, caller)
	if err != nil {
		return ImageResult{}, err
	}
	key := imageReceiptPath(dir, input.CommandID)
	s.mu.Lock()
	defer s.mu.Unlock()
	if prev, err := s.imageReceipt(key); err == nil {
		if prev.InputHash != hash {
			return ImageResult{}, failure("IDEMPOTENCY_CONFLICT", "Image command already has different input")
		}
		return prev.Result, nil
	} else if !os.IsNotExist(err) {
		return ImageResult{}, err
	}
	if err := runtime.ctx.Err(); err != nil {
		return ImageResult{}, err
	}
	ctx, cancel := context.WithCancel(runtime.executionContext(reqCtx))
	op := &imageOperation{
		runtime: runtime, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		receipt: imageReceipt{Version: 1, InputHash: hash, Result: ImageResult{CommandID: input.CommandID, ModelID: profileID, Status: "running", Images: []GeneratedImage{}}},
	}
	if err := writeJSON(key, op.receipt); err != nil {
		cancel()
		return ImageResult{}, err
	}
	s.live[key] = op
	launch("platform_image_generation", func() {
		s.finishImage(key, op, nil, failure("RUNTIME_FAILED", "Image generation worker panicked"))
	}, func() {
		image, err := s.host.GenerateImage(ctx, caller.context.Scope.ProjectID, profileID, input)
		if err == nil {
			err = ctx.Err()
		}
		var saved *GeneratedImage
		if err == nil {
			saved, err = saveGeneratedImage(ctx, dir, input.CommandID, image)
		}
		s.finishImage(key, op, saved, err)
	})
	slog.Info("platform_image_started", "package", caller.release.Manifest.ID, "command", input.CommandID)
	return op.receipt.Result, nil
}

func saveGeneratedImage(ctx context.Context, directory, command string, image ImageBytes) (*GeneratedImage, error) {
	mimeType, ext, err := detectMediaType(image.Data, MaxAssetBytes, false, "UNSUPPORTED")
	if err != nil {
		return nil, err
	}
	name := stableID(command) + ext
	if _, err := revisionfile.ReplaceIfRevision(ctx, filepath.Join(directory, "assets", name), revisionfile.MissingRevision, image.Data, defaultFileOpts); err != nil {
		return nil, err
	}
	return &GeneratedImage{Asset: AssetRef{Kind: "generated", Path: name}, MIMEType: mimeType, SizeBytes: len(image.Data), RevisedPrompt: image.RevisedPrompt}, nil
}

func (s *ResourceService) finishImage(key string, op *imageOperation, image *GeneratedImage, runErr error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer op.cancel()
	defer delete(s.live, key)
	if s.live[key] != op {
		return
	}
	defer close(op.done)
	res := &op.receipt.Result
	res.Status = "completed"
	if image != nil {
		res.Images = append(res.Images, *image)
	}
	if runErr != nil {
		res.Status = "failed"
		if errors.Is(runErr, context.Canceled) || errors.Is(op.ctx.Err(), context.Canceled) {
			res.Status = "cancelled"
		}
		slog.Warn("platform_image_generation_failed", "command", res.CommandID, "error", runErr)
		pub := failure("RUNTIME_FAILED", "Image generation did not complete")
		var known *Error
		if errors.As(runErr, &known) && known.Code == "UNSUPPORTED" {
			pub = failure("UNSUPPORTED", "Selected image model does not support these image inputs")
		}
		_, res.Error = ErrorResponse(pub)
	}
	if err := writeJSON(key, op.receipt); err != nil {
		slog.Error("platform_image_receipt_commit_failed", "command", res.CommandID, "error", err)
	}
	slog.Info("platform_image_settled", "command", res.CommandID, "status", res.Status)
}
