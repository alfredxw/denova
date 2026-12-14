package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"denova/internal/hostruntime"
	"denova/internal/platform/assets"
	"denova/internal/portablepath"
	"denova/internal/project"
	"github.com/google/uuid"
)

type (
	GitHubSource struct {
		URL    string `json:"url"`
		Ref    string `json:"ref"`
		Path   string `json:"path"`
		Commit string `json:"commit,omitempty"`
	}
	GitHubUpdate struct {
		Status string       `json:"status"`
		Source GitHubSource `json:"source"`
	}
	Development struct {
		Source       *GitHubSource `json:"source,omitempty"`
		ID           string        `json:"developmentId"`
		Kind         Kind          `json:"kind"`
		ProjectID    string        `json:"projectId"`
		RelativePath string        `json:"relativePath"`
	}
	DevelopmentSource struct {
		Development
		ProjectName string    `json:"projectName"`
		Manifest    *Manifest `json:"manifest,omitempty"`
		MessageKey  string    `json:"messageKey,omitempty"`
	}
	CreateDevelopment struct {
		Kind         Kind          `json:"kind"`
		ProjectID    string        `json:"projectId"`
		RelativePath string        `json:"relativePath"`
		ID           string        `json:"id"`
		Name         LocalizedText `json:"name"`
	}
	githubCachedResponse struct {
		etag string
		data []byte
	}
)

var (
	githubName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	githubCommit = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

func (m *Manager) ConfigureGitHubToken(resolve func() string) { m.githubToken = resolve }

func (m *Manager) githubAPIToken() string {
	if m.githubToken != nil {
		if token := strings.TrimSpace(m.githubToken()); token != "" {
			return token
		}
	}
	for _, key := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
		if token := strings.TrimSpace(os.Getenv(key)); token != "" {
			return token
		}
	}
	return ""
}

func newGitHubClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = hostruntime.NewHTTPProxy()
	return &http.Client{Transport: transport, Timeout: 3 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !githubDownloadURL(req.URL) {
			return failure("GITHUB_UNAVAILABLE", "GitHub redirected outside the supported download origins")
		}
		if req.URL.Hostname() != "api.github.com" {
			req.Header.Del("Authorization")
			req.Header.Del("If-None-Match")
		}
		return nil
	}}
}

func githubDownloadURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Port() == "" &&
		slices.Contains([]string{"api.github.com", "github.com", "codeload.github.com"}, u.Hostname())
}

func normalizeGitHubSource(source GitHubSource) (GitHubSource, error) {
	u, err := url.Parse(strings.TrimSpace(source.URL))
	if err != nil || u.Scheme != "https" || !strings.EqualFold(u.Host, "github.com") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return source, failure("GITHUB_URL_INVALID", "Expected a public https://github.com/owner/repository URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 {
		return source, failure("GITHUB_URL_INVALID", "Specify the repository URL and use the separate ref and path fields")
	}
	parts[1] = strings.TrimSuffix(parts[1], ".git")
	if !githubName.MatchString(parts[0]) || !githubName.MatchString(parts[1]) || len(parts[0]) > 39 || len(parts[1]) > 100 {
		return source, failure("GITHUB_URL_INVALID", "Invalid GitHub repository identity")
	}
	source.URL, source.Ref = "https://github.com/"+strings.ToLower(strings.Join(parts, "/")), strings.TrimSpace(source.Ref)
	if len(source.Ref) > 256 || strings.ContainsFunc(source.Ref, unicode.IsControl) {
		return source, failure("GITHUB_REF_INVALID", "Invalid GitHub branch, tag or commit")
	}
	if source.Path = strings.TrimSpace(source.Path); source.Path == "" {
		source.Path = "."
	}
	if err := validateDevelopmentPath(source.Path); err != nil {
		return source, failure("GITHUB_PATH_INVALID", "Invalid repository package path: %v", err)
	}
	if source.Commit != "" && !githubCommit.MatchString(source.Commit) {
		return source, failure("GITHUB_REF_INVALID", "Expected a full Git commit ID")
	}
	source.Commit = strings.ToLower(source.Commit)
	return source, nil
}

func (m *Manager) githubGet(ctx context.Context, address, mediaType string, limit int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	if !githubDownloadURL(req.URL) {
		return nil, failure("GITHUB_URL_INVALID", "Unsupported GitHub download origin")
	}
	req.Header.Set("Accept", mediaType)
	req.Header.Set("User-Agent", "Denova")
	var cached githubCachedResponse
	cacheKey, isAPI := address+"\n"+mediaType, req.URL.Hostname() == "api.github.com"
	if isAPI {
		m.githubMu.Lock()
		defer m.githubMu.Unlock()
		token := m.githubAPIToken()
		if strings.ContainsFunc(token, unicode.IsSpace) || strings.ContainsFunc(token, unicode.IsControl) {
			return nil, failure("GITHUB_AUTH_FAILED", "GitHub token contains whitespace or control characters")
		}
		if hash := sha256.Sum256([]byte(token)); m.githubCache == nil || hash != m.githubTokenHash {
			m.githubCache, m.githubTokenHash = map[string]githubCachedResponse{}, hash
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cached = m.githubCache[cacheKey]; cached.etag != "" {
			req.Header.Set("If-None-Match", cached.etag)
		}
	}
	resp, err := m.githubHTTP.Do(req)
	if err != nil {
		return nil, failure("GITHUB_UNAVAILABLE", "GitHub request failed: %v", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		if cached.etag != "" && len(cached.data) <= limit {
			return cached.data, nil
		}
		return nil, failure("GITHUB_UNAVAILABLE", "GitHub returned HTTP 304 without a cached response")
	case http.StatusNotFound:
		return nil, failure("GITHUB_NOT_FOUND", "GitHub repository or ref is unavailable: %s", address)
	default:
		return nil, githubResponseError(resp)
	}
	if resp.ContentLength > int64(limit) {
		return nil, failure("LIMIT_EXCEEDED", "GitHub response exceeds %d bytes", limit)
	}
	data, err := readLimited(resp.Body, limit, "GitHub response")
	if err != nil {
		if _, ok := err.(*Error); ok {
			return nil, err
		}
		return nil, failure("GITHUB_UNAVAILABLE", "GitHub download failed: %v", err)
	}
	if isAPI {
		delete(m.githubCache, cacheKey)
		if len(m.githubCache) >= 32 {
			clear(m.githubCache)
		}
		if etag := resp.Header.Get("ETag"); etag != "" && len(data) <= MaxDefinitionBytes {
			m.githubCache[cacheKey] = githubCachedResponse{etag: etag, data: data}
		}
	}
	return data, nil
}

func githubResponseError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &body)
	rem, reset, retryAfter := resp.Header.Get("X-RateLimit-Remaining"), resp.Header.Get("X-RateLimit-Reset"), resp.Header.Get("Retry-After")
	slog.WarnContext(resp.Request.Context(), "platform_github_request_rejected", "host", resp.Request.URL.Hostname(), "path", resp.Request.URL.Path, "status", resp.StatusCode, "remaining", rem, "reset", reset, "retry_after", retryAfter)
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusForbidden && (rem == "0" || retryAfter != "" || strings.Contains(strings.ToLower(body.Message), "rate limit")) {
		problem := &Error{Code: "GITHUB_RATE_LIMIT", MessageKey: "platform.errors.GITHUB_RATE_LIMIT", Diagnostic: "GitHub request limit was reached; retry after the limit resets"}
		var until time.Time
		if sec, err := strconv.ParseInt(retryAfter, 10, 64); err == nil && sec > 0 {
			until = time.Now().Add(time.Duration(sec) * time.Second)
		} else if date, err := http.ParseTime(retryAfter); err == nil {
			until = date
		} else if epoch, err := strconv.ParseInt(reset, 10, 64); err == nil && epoch > 0 {
			until = time.Unix(epoch, 0)
		}
		if !until.IsZero() {
			problem.RetryAt = until.UTC().Format(time.RFC3339)
		}
		return problem
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return failure("GITHUB_AUTH_FAILED", "GitHub refused the configured token")
	}
	if resp.StatusCode == http.StatusForbidden {
		return failure("GITHUB_FORBIDDEN", "GitHub denied access with HTTP 403")
	}
	return failure("GITHUB_UNAVAILABLE", "GitHub returned HTTP %d", resp.StatusCode)
}

func (m *Manager) resolveGitHubSource(ctx context.Context, source GitHubSource) (GitHubSource, error) {
	source, err := normalizeGitHubSource(source)
	if err != nil {
		return source, err
	}
	endpoint := "https://api.github.com/repos/" + strings.TrimPrefix(source.URL, "https://github.com/")
	if source.Ref == "" {
		data, err := m.githubGet(ctx, endpoint, "application/vnd.github+json", MaxDefinitionBytes)
		if err != nil {
			return source, err
		}
		var repo struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := json.Unmarshal(data, &repo); err != nil || repo.DefaultBranch == "" {
			return source, failure("GITHUB_UNAVAILABLE", "GitHub did not return a default branch")
		}
		source.Ref = repo.DefaultBranch
	}
	if source.Commit != "" {
		return source, nil
	}
	if githubCommit.MatchString(source.Ref) {
		source.Commit = strings.ToLower(source.Ref)
		return source, nil
	}
	data, err := m.githubGet(ctx, endpoint+"/commits/"+url.PathEscape(source.Ref), "application/vnd.github.sha", 1024)
	if err != nil {
		return source, err
	}
	if commit := strings.TrimSpace(string(data)); githubCommit.MatchString(commit) {
		source.Commit = strings.ToLower(commit)
		return source, nil
	}
	return source, failure("GITHUB_UNAVAILABLE", "GitHub did not return a valid commit")
}

func (m *Manager) downloadGitHubSource(ctx context.Context, source GitHubSource, subtree string) (GitHubSource, map[string][]byte, error) {
	source, err := m.resolveGitHubSource(ctx, source)
	if err != nil {
		return source, nil, err
	}
	address := "https://codeload.github.com/" + strings.TrimPrefix(source.URL, "https://github.com/") + "/zip/" + source.Commit
	data, err := m.githubGet(ctx, address, "application/zip", MaxPackageBytes)
	if err != nil {
		return source, nil, err
	}
	slog.Info("platform_github_source_downloaded", "repository", source.URL, "ref", source.Ref, "commit", source.Commit, "path", source.Path)
	if subtree == "" {
		subtree = "."
	}
	files, err := readGitHubSubtree(data, subtree)
	return source, files, err
}

func (m *Manager) SourceFiles(ctx context.Context, source GitHubSource) (GitHubSource, map[string][]byte, error) {
	norm, err := normalizeGitHubSource(source)
	if err != nil {
		return source, nil, err
	}
	return m.downloadGitHubSource(ctx, norm, norm.Path)
}

func readGitHubSubtree(raw []byte, relative string) (map[string][]byte, error) {
	root := ""
	return readZIPFiles(raw, MaxFileBytes, func(entryName string) (string, bool, error) {
		parent, name, found := strings.Cut(entryName, "/")
		if !found || parent == "" || (root != "" && parent != root) {
			return "", false, failure("INVALID_ARGUMENT", "GitHub archive must contain exactly one enclosing directory")
		}
		root = parent
		if name == "" || (relative != "." && name != relative && !strings.HasPrefix(name, relative+"/")) {
			return "", false, nil
		}
		return name, true, nil
	})
}

func githubPackageRoot(relative string, repository map[string][]byte) (Kind, Manifest, map[string][]byte, error) {
	files := stripSubtree(repository, relative)
	kind, err := detectManifestKind(slices.Collect(maps.Keys(files)))
	if err != nil {
		return "", Manifest{}, nil, failure("GITHUB_MANIFEST_MISSING", "Select a directory with exactly one Denova manifest: %s", relative)
	}
	raw := files[kind.manifestFile()]
	if len(raw) > MaxDefinitionBytes {
		return "", Manifest{}, nil, failure("LIMIT_EXCEEDED", "Source manifest is too large")
	}
	manifest, err := decodeAs[Manifest](raw)
	return kind, manifest, files, err
}

func (m *Manager) PreviewGitHub(ctx context.Context, source GitHubSource) (Candidate, error) {
	source, files, err := m.downloadGitHubSource(ctx, source, ".")
	if err != nil {
		return Candidate{}, err
	}
	kind, manifest, files, err := githubPackageRoot(source.Path, files)
	if err != nil {
		return Candidate{}, err
	}
	if files, err = filterDistributionFiles(kind, manifest, files, "GITHUB_BUILD_REQUIRED", "Distributed path %s is absent; build the source in Workbench"); err != nil {
		return Candidate{}, err
	}
	candidate, err := m.freeze(kind, files)
	if err != nil {
		return Candidate{}, err
	}
	m.mu.Lock()
	m.candidates[candidate.ID].Source, candidate.Source = &source, &source
	m.mu.Unlock()
	return candidate, nil
}

func writeRootFile(root *os.Root, rel string, data []byte, sync bool) error {
	if err := root.MkdirAll(filepath.ToSlash(filepath.Dir(rel)), 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil && sync {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (m *Manager) ImportGitHub(ctx context.Context, source GitHubSource) (DevelopmentSource, error) {
	source, files, err := m.downloadGitHubSource(ctx, source, ".")
	if err != nil {
		return DevelopmentSource{}, err
	}
	kind, manifest, _, err := githubPackageRoot(source.Path, files)
	if err != nil {
		return DevelopmentSource{}, err
	}
	_, repoName, _ := strings.Cut(strings.TrimPrefix(source.URL, "https://github.com/"), "/")
	record, err := m.registry.CreateDirectory(project.CreateDirectoryRequest{Name: repoName + "-" + uuid.NewString()[:8]})
	if err != nil {
		return DevelopmentSource{}, err
	}
	layout, err := m.registry.Layout(record)
	if err != nil {
		return DevelopmentSource{}, err
	}
	root, err := os.OpenRoot(layout.ContentRoot)
	if err != nil {
		return DevelopmentSource{}, err
	}
	defer root.Close()
	for name, data := range files {
		if err := ctx.Err(); err != nil {
			return DevelopmentSource{}, err
		}
		if err := writeRootFile(root, name, data, false); err != nil {
			return DevelopmentSource{}, err
		}
	}
	dev := Development{ID: uuid.NewString(), Kind: kind, ProjectID: record.ID, RelativePath: source.Path, Source: &source}
	if err := writeJSON(filepath.Join(layout.StoreRoot, "development.json"), []Development{dev}); err != nil {
		return DevelopmentSource{}, err
	}
	slog.Info("platform_github_source_imported", "project", record.ID, "repository", source.URL, "commit", source.Commit)
	return DevelopmentSource{Development: dev, ProjectName: record.Name, Manifest: &manifest}, nil
}

// --- Local development sources & impact ---

func validateDevelopmentPath(p string) error {
	if p == "." {
		return nil
	}
	return portablepath.Validate(p)
}

func (m *Manager) openDevelopmentRoot(kind Kind, projectID, relative string) (*os.Root, project.Layout, error) {
	if !kind.valid() {
		return nil, project.Layout{}, failure("INVALID_ARGUMENT", "Invalid development kind")
	}
	if err := validateDevelopmentPath(relative); err != nil {
		return nil, project.Layout{}, failure("INVALID_ARGUMENT", "%v", err)
	}
	_, layout, err := m.registry.Resolve(projectID, true)
	if err != nil {
		return nil, layout, err
	}
	if relative != "." {
		if err := portablepath.CheckNoCollision(layout.ContentRoot, relative); err != nil {
			return nil, layout, failure("INVALID_ARGUMENT", "%v", err)
		}
	}
	root, err := os.OpenRoot(layout.ContentRoot)
	return root, layout, err
}

func (m *Manager) developments() ([]Development, error) {
	projects, err := m.registry.List(false)
	if err != nil {
		return nil, err
	}
	items := []Development{}
	for _, record := range projects {
		layout, err := m.registry.Layout(record)
		if err != nil {
			return nil, err
		}
		var linked []Development
		if err := readJSON(filepath.Join(layout.StoreRoot, "development.json"), &linked); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		items = append(items, linked...)
		if !slices.ContainsFunc(linked, func(d Development) bool { return d.RelativePath == "." }) {
			if kind, err := detectKind(layout.ContentRoot); err == nil {
				items = append(items, Development{ID: record.ID, Kind: kind, ProjectID: record.ID, RelativePath: "."})
			}
		}
	}
	return items, nil
}

func (m *Manager) development(id string) (Development, string, error) {
	items, err := m.developments()
	if err != nil {
		return Development{}, "", err
	}
	idx := slices.IndexFunc(items, func(d Development) bool { return d.ID == id })
	if idx < 0 {
		return Development{}, "", failure("NOT_FOUND", "Development binding is unavailable")
	}
	item := items[idx]
	_, layout, err := m.registry.Resolve(item.ProjectID, true)
	if err != nil {
		return Development{}, "", err
	}
	if err := validateDevelopmentPath(item.RelativePath); err != nil {
		return Development{}, "", err
	}
	return item, filepath.Join(layout.ContentRoot, filepath.FromSlash(item.RelativePath)), nil
}

func (m *Manager) DevelopmentSources() ([]DevelopmentSource, error) {
	items, err := m.developments()
	if err != nil {
		return nil, err
	}
	result := make([]DevelopmentSource, 0, len(items))
	for _, item := range items {
		src := DevelopmentSource{Development: item}
		record, layout, err := m.registry.Resolve(item.ProjectID, true)
		if err == nil {
			src.ProjectName = record.Name
			err = validateDevelopmentPath(item.RelativePath)
		}
		if err == nil {
			if mf, merr := readBoundedManifest(filepath.Join(layout.ContentRoot, filepath.FromSlash(item.RelativePath)), item.Kind); merr == nil {
				src.Manifest = &mf
			} else {
				err = merr
			}
		}
		if err != nil {
			src.MessageKey = "platform.sourceInvalid"
			slog.Warn("platform_source_read_failed", "project", item.ProjectID, "source", item.RelativePath, "error", err)
		}
		result = append(result, src)
	}
	return result, nil
}

func (m *Manager) LinkDevelopment(kind Kind, projectID, relative string) (Development, error) {
	root, layout, err := m.openDevelopmentRoot(kind, projectID, relative)
	if err != nil {
		return Development{}, err
	}
	defer root.Close()
	file, err := root.Open(filepath.ToSlash(filepath.Join(relative, kind.manifestFile())))
	if err != nil {
		return Development{}, err
	}
	_ = file.Close()
	if relative == "." {
		return Development{ID: projectID, Kind: kind, ProjectID: projectID, RelativePath: "."}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	p := filepath.Join(layout.StoreRoot, "development.json")
	items := []Development{}
	if err := readJSON(p, &items); err != nil && !os.IsNotExist(err) {
		return Development{}, err
	}
	for _, item := range items {
		if item.RelativePath == relative {
			if item.Kind != kind {
				return Development{}, failure("INVALID_ARGUMENT", "Directory is already linked to another product kind")
			}
			return item, nil
		}
	}
	item := Development{ID: uuid.NewString(), Kind: kind, ProjectID: projectID, RelativePath: relative}
	return item, writeJSON(p, append(items, item))
}

func (m *Manager) CreateDevelopment(req CreateDevelopment) (Development, error) {
	if err := validateID(req.ID); err != nil {
		return Development{}, err
	}
	if req.Name.Chinese == "" || req.Name.English == "" {
		return Development{}, failure("INVALID_ARGUMENT", "Both localized names are required")
	}
	root, _, err := m.openDevelopmentRoot(req.Kind, req.ProjectID, req.RelativePath)
	if err != nil {
		return Development{}, err
	}
	defer root.Close()
	if err := root.MkdirAll(req.RelativePath, 0o700); err != nil {
		return Development{}, err
	}
	dir, err := root.OpenRoot(req.RelativePath)
	if err != nil {
		return Development{}, err
	}
	defer dir.Close()
	if entries, err := fs.ReadDir(dir.FS(), "."); err != nil {
		return Development{}, err
	} else if len(entries) != 0 {
		return Development{}, failure("DOCUMENT_CONFLICT", "Development directory must be empty")
	}
	starterRoot, starterFiles := "starters/"+string(req.Kind), assets.Files()
	if err := fs.WalkDir(starterFiles, starterRoot, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, data := strings.TrimPrefix(p, starterRoot+"/"), []byte(nil)
		if data, err = starterFiles.ReadFile(p); err != nil {
			return err
		}
		if rel == req.Kind.manifestFile() {
			mf, err := decodeAs[Manifest](data)
			if err != nil {
				return err
			}
			mf.ID, mf.Name = req.ID, req.Name
			if data, err = json.MarshalIndent(mf, "", "  "); err != nil {
				return err
			}
		}
		return writeRootFile(dir, rel, data, true)
	}); err != nil {
		return Development{}, err
	}
	shared := []string{"starters/DEVELOPMENT.md", "sdk/client.mjs", "sdk/client.d.mts"}
	if req.Kind == Plugin {
		shared = append(shared, "sdk/runtime.mjs")
	}
	for _, s := range shared {
		data, err := starterFiles.ReadFile(s)
		if err != nil {
			return Development{}, err
		}
		if err := writeRootFile(dir, filepath.Base(s), data, true); err != nil {
			return Development{}, err
		}
	}
	dev, err := m.LinkDevelopment(req.Kind, req.ProjectID, req.RelativePath)
	if err == nil {
		slog.Info("platform_development_initialized", "kind", req.Kind, "project", req.ProjectID, "package", req.ID)
	}
	return dev, err
}

func (m *Manager) BuildRecipe(id string) (*Command, string, error) {
	item, directory, err := m.development(id)
	if err != nil {
		return nil, "", err
	}
	manifest, err := readBoundedManifest(directory, item.Kind)
	if err != nil || manifest.Development == nil || manifest.Development.Build == nil {
		return nil, directory, err
	}
	cmd := *manifest.Development.Build
	if strings.TrimSpace(cmd.Command) == "" || filepath.IsAbs(cmd.Command) {
		return nil, "", failure("INVALID_ARGUMENT", "Build command must name a host executable")
	}
	return &cmd, directory, nil
}

func (m *Manager) CheckDevelopment(id string) (Candidate, error) {
	item, directory, err := m.development(id)
	if err != nil {
		return Candidate{}, err
	}
	return m.PreviewDirectory(item.Kind, directory)
}

func (m *Manager) Impact(kind Kind, id string) ([]string, error) {
	instances, err := m.Instances()
	if err != nil {
		return nil, err
	}
	affected := []string{}
	for _, inst := range instances {
		if kind == Game && inst.GameID == id || kind == Plugin && slices.ContainsFunc(inst.Dependencies, func(pin DependencyPin) bool { return pin.PluginID == id }) {
			affected = append(affected, inst.Title)
		}
	}
	for _, rt := range m.RuntimeSnapshots() {
		if rt.Context.Source.Package == (PackageRef{Kind: kind, ID: id}) && rt.Context.Scope.Kind != "game-instance" {
			affected = append(affected, fmt.Sprintf("%s / %s", rt.Context.Scope.ProjectID, rt.Context.Scope.SessionID))
		}
	}
	return affected, nil
}
