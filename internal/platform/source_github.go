package platform

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"denova/internal/hostruntime"
	"denova/internal/project"
	"github.com/google/uuid"
)

type GitHubSource struct {
	URL    string `json:"url"`
	Ref    string `json:"ref"`
	Path   string `json:"path"`
	Commit string `json:"commit,omitempty"`
}

type GitHubUpdate struct {
	Status string       `json:"status"`
	Source GitHubSource `json:"source"`
}

var (
	githubName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	githubCommit = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
)

type githubCachedResponse struct {
	etag string
	data []byte
}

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
	return &http.Client{Transport: transport, Timeout: 3 * time.Minute, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !githubDownloadURL(request.URL) {
			return failure("GITHUB_UNAVAILABLE", "GitHub redirected outside the supported download origins")
		}
		if request.URL.Hostname() != "api.github.com" {
			request.Header.Del("Authorization")
			request.Header.Del("If-None-Match")
		}
		return nil
	}}
}

func githubDownloadURL(value *url.URL) bool {
	if value.Scheme != "https" || value.User != nil || value.Port() != "" {
		return false
	}
	switch value.Hostname() {
	case "api.github.com", "github.com", "codeload.github.com":
		return true
	default:
		return false
	}
}

func normalizeGitHubSource(source GitHubSource) (GitHubSource, error) {
	value, err := url.Parse(strings.TrimSpace(source.URL))
	if err != nil || value.Scheme != "https" || !strings.EqualFold(value.Host, "github.com") || value.User != nil || value.RawQuery != "" || value.Fragment != "" {
		return source, failure("GITHUB_URL_INVALID", "Expected a public https://github.com/owner/repository URL")
	}
	parts := strings.Split(strings.TrimSuffix(strings.TrimPrefix(value.Path, "/"), "/"), "/")
	if len(parts) != 2 {
		return source, failure("GITHUB_URL_INVALID", "Specify the repository URL and use the separate ref and path fields")
	}
	parts[1] = strings.TrimSuffix(parts[1], ".git")
	if !githubName.MatchString(parts[0]) || !githubName.MatchString(parts[1]) || len(parts[0]) > 39 || len(parts[1]) > 100 {
		return source, failure("GITHUB_URL_INVALID", "Invalid GitHub repository identity")
	}
	source.URL = "https://github.com/" + strings.ToLower(strings.Join(parts, "/"))
	source.Ref = strings.TrimSpace(source.Ref)
	if len(source.Ref) > 256 || strings.ContainsFunc(source.Ref, unicode.IsControl) {
		return source, failure("GITHUB_REF_INVALID", "Invalid GitHub branch, tag or commit")
	}
	source.Path = strings.TrimSpace(source.Path)
	if source.Path == "" {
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

func (m *Manager) githubGet(ctx context.Context, address, mediaType string, limit int64) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	if !githubDownloadURL(request.URL) {
		return nil, failure("GITHUB_URL_INVALID", "Unsupported GitHub download origin")
	}
	request.Header.Set("Accept", mediaType)
	request.Header.Set("User-Agent", "Denova")
	var cached githubCachedResponse
	cacheKey := address + "\n" + mediaType
	if request.URL.Hostname() == "api.github.com" {
		m.githubMu.Lock()
		defer m.githubMu.Unlock()
		token := m.githubAPIToken()
		if strings.ContainsFunc(token, unicode.IsSpace) || strings.ContainsFunc(token, unicode.IsControl) {
			return nil, failure("GITHUB_AUTH_FAILED", "GitHub token contains whitespace or control characters")
		}
		hash := sha256.Sum256([]byte(token))
		if m.githubCache == nil || hash != m.githubTokenHash {
			m.githubCache = make(map[string]githubCachedResponse)
			m.githubTokenHash = hash
		}
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		if cached = m.githubCache[cacheKey]; cached.etag != "" {
			request.Header.Set("If-None-Match", cached.etag)
		}
	}
	response, err := m.githubHTTP.Do(request)
	if err != nil {
		return nil, failure("GITHUB_UNAVAILABLE", "GitHub request failed: %v", err)
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		if cached.etag != "" && int64(len(cached.data)) <= limit {
			return cached.data, nil
		}
		return nil, failure("GITHUB_UNAVAILABLE", "GitHub returned HTTP 304 without a cached response")
	case http.StatusNotFound:
		return nil, failure("GITHUB_NOT_FOUND", "GitHub repository or ref is unavailable: %s", address)
	default:
		return nil, githubResponseError(response)
	}
	if response.ContentLength > limit {
		return nil, failure("LIMIT_EXCEEDED", "GitHub response exceeds %d bytes", limit)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, failure("GITHUB_UNAVAILABLE", "GitHub download failed: %v", err)
	}
	if int64(len(data)) > limit {
		return nil, failure("LIMIT_EXCEEDED", "GitHub response exceeds %d bytes", limit)
	}
	if request.URL.Hostname() == "api.github.com" {
		delete(m.githubCache, cacheKey)
		if len(m.githubCache) >= 32 {
			clear(m.githubCache)
		}
		if etag := response.Header.Get("ETag"); etag != "" && len(data) <= MaxDefinitionBytes {
			m.githubCache[cacheKey] = githubCachedResponse{etag: etag, data: data}
		}
	}
	return data, nil
}

func githubResponseError(response *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(response.Body, 8<<10))
	var body struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(data, &body)
	remaining, reset, retryAfter := response.Header.Get("X-RateLimit-Remaining"), response.Header.Get("X-RateLimit-Reset"), response.Header.Get("Retry-After")
	slog.WarnContext(response.Request.Context(), "platform_github_request_rejected", "host", response.Request.URL.Hostname(), "path", response.Request.URL.Path,
		"status", response.StatusCode, "remaining", remaining, "reset", reset, "retry_after", retryAfter)
	limited := response.StatusCode == http.StatusTooManyRequests || response.StatusCode == http.StatusForbidden &&
		(remaining == "0" || retryAfter != "" || strings.Contains(strings.ToLower(body.Message), "rate limit"))
	if limited {
		problem := &Error{Code: "GITHUB_RATE_LIMIT", MessageKey: "platform.errors.GITHUB_RATE_LIMIT", Diagnostic: "GitHub request limit was reached; retry after the limit resets"}
		var until time.Time
		if seconds, err := strconv.ParseInt(retryAfter, 10, 64); err == nil && seconds > 0 {
			until = time.Now().Add(time.Duration(seconds) * time.Second)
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
	switch response.StatusCode {
	case http.StatusUnauthorized:
		return failure("GITHUB_AUTH_FAILED", "GitHub refused the configured token")
	case http.StatusForbidden:
		return failure("GITHUB_FORBIDDEN", "GitHub denied access with HTTP 403")
	default:
		return failure("GITHUB_UNAVAILABLE", "GitHub returned HTTP %d", response.StatusCode)
	}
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
	commit := strings.TrimSpace(string(data))
	if !githubCommit.MatchString(commit) {
		return source, failure("GITHUB_UNAVAILABLE", "GitHub did not return a valid commit")
	}
	source.Commit = strings.ToLower(commit)
	return source, nil
}

func (m *Manager) downloadGitHubArchive(ctx context.Context, source GitHubSource) (GitHubSource, []byte, error) {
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
	return source, data, nil
}

func (m *Manager) downloadGitHubSource(ctx context.Context, source GitHubSource) (GitHubSource, map[string][]byte, error) {
	source, data, err := m.downloadGitHubArchive(ctx, source)
	if err != nil {
		return source, nil, err
	}
	files, err := readGitHubSubtree(data, ".")
	return source, files, err
}

func readGitHubArchive(raw []byte) (map[string][]byte, error) {
	return readGitHubSubtree(raw, ".")
}

func readGitHubSubtree(raw []byte, relative string) (map[string][]byte, error) {
	if len(raw) > MaxPackageBytes {
		return nil, failure("LIMIT_EXCEEDED", "Archive is too large")
	}
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, failure("INVALID_ARGUMENT", "Invalid GitHub archive: %v", err)
	}
	if len(reader.File) > MaxPackageFiles {
		return nil, failure("LIMIT_EXCEEDED", "Archive exceeds entry limits")
	}
	entries := []*zip.File{}
	root := ""
	for _, entry := range reader.File {
		parent, name, found := strings.Cut(entry.Name, "/")
		if !found || parent == "" || (root != "" && parent != root) {
			return nil, failure("INVALID_ARGUMENT", "GitHub archive must contain exactly one enclosing directory")
		}
		root = parent
		if name == "" || (relative != "." && name != relative && !strings.HasPrefix(name, relative+"/")) {
			continue
		}
		selected := *entry
		selected.Name = name
		entries = append(entries, &selected)
	}
	return readPackageEntries(entries, MaxFileBytes)
}

func githubPackageRoot(relative string, repository map[string][]byte) (Kind, Manifest, map[string][]byte, error) {
	files := repository
	if relative != "." {
		files = map[string][]byte{}
		for name, data := range repository {
			if strings.HasPrefix(name, relative+"/") {
				files[strings.TrimPrefix(name, relative+"/")] = data
			}
		}
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	kind, err := detectManifestKind(names)
	if err != nil {
		return "", Manifest{}, nil, failure("GITHUB_MANIFEST_MISSING", "Select a directory with exactly one Denova manifest: %s", relative)
	}
	raw := files[kind.manifestFile()]
	if len(raw) > MaxDefinitionBytes {
		return "", Manifest{}, nil, failure("LIMIT_EXCEEDED", "Source manifest is too large")
	}
	var manifest Manifest
	if err := decodeJSON(raw, &manifest); err != nil {
		return "", Manifest{}, nil, err
	}
	return kind, manifest, files, nil
}

func (m *Manager) PreviewGitHub(ctx context.Context, source GitHubSource) (Candidate, error) {
	source, files, err := m.downloadGitHubSource(ctx, source)
	if err != nil {
		return Candidate{}, err
	}
	kind, manifest, files, err := githubPackageRoot(source.Path, files)
	if err != nil {
		return Candidate{}, err
	}
	files, err = filterDistributionFiles(kind, manifest, files, "GITHUB_BUILD_REQUIRED", "Distributed path %s is absent; build the source in Workbench")
	if err != nil {
		return Candidate{}, err
	}
	candidate, err := m.freeze(kind, files)
	if err != nil {
		return Candidate{}, err
	}
	m.mu.Lock()
	m.candidates[candidate.ID].Source = &source
	candidate.Source = &source
	m.mu.Unlock()
	return candidate, nil
}

func (m *Manager) CheckGitHubUpdate(ctx context.Context, ref PackageRef) (GitHubUpdate, error) {
	_, item, err := m.currentPackage(ref.Kind, ref.ID)
	if err != nil {
		return GitHubUpdate{}, err
	}
	if item.Source == nil {
		return GitHubUpdate{}, failure("UNSUPPORTED", "Extension has no GitHub update source")
	}
	source := *item.Source
	source.Commit = ""
	if source, err = m.resolveGitHubSource(ctx, source); err != nil {
		return GitHubUpdate{}, err
	}
	status := "current"
	if source.Commit != item.Source.Commit {
		status = "available"
	}
	slog.Info("platform_github_update_checked", "kind", ref.Kind, "package", ref.ID, "status", status, "commit", source.Commit)
	return GitHubUpdate{Status: status, Source: source}, nil
}

func (m *Manager) PreviewGitHubUpdate(ctx context.Context, ref PackageRef, commit string) (Candidate, error) {
	current, item, err := m.currentPackage(ref.Kind, ref.ID)
	if err != nil {
		return Candidate{}, err
	}
	if item.Source == nil || !githubCommit.MatchString(commit) {
		return Candidate{}, failure("GITHUB_REF_INVALID", "A GitHub update requires an installed source and reviewed commit")
	}
	source := *item.Source
	source.Commit = commit
	candidate, err := m.PreviewGitHub(ctx, source)
	if err != nil {
		return Candidate{}, err
	}
	if candidate.Kind != ref.Kind || candidate.Manifest.ID != ref.ID {
		m.DiscardCandidate(candidate.ID)
		return Candidate{}, failure("GITHUB_IDENTITY_CHANGED", "GitHub update changed the extension identity")
	}
	m.mu.Lock()
	m.candidates[candidate.ID].replaces = &current.Ref
	m.mu.Unlock()
	return candidate, nil
}

func (m *Manager) ImportGitHub(ctx context.Context, source GitHubSource) (DevelopmentSource, error) {
	source, files, err := m.downloadGitHubSource(ctx, source)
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
		if err := root.MkdirAll(filepath.ToSlash(filepath.Dir(name)), 0o700); err != nil {
			return DevelopmentSource{}, err
		}
		file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return DevelopmentSource{}, err
		}
		_, writeErr := file.Write(data)
		closeErr := file.Close()
		if writeErr != nil {
			return DevelopmentSource{}, writeErr
		}
		if closeErr != nil {
			return DevelopmentSource{}, closeErr
		}
	}
	dev := Development{ID: uuid.NewString(), Kind: kind, ProjectID: record.ID, RelativePath: source.Path, Source: &source}
	if err := writeJSON(filepath.Join(layout.StoreRoot, "development.json"), []Development{dev}); err != nil {
		return DevelopmentSource{}, err
	}
	slog.Info("platform_github_source_imported", "project", record.ID, "repository", source.URL, "commit", source.Commit)
	return DevelopmentSource{Development: dev, ProjectName: record.Name, Manifest: &manifest}, nil
}
