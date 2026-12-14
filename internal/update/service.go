package update

import (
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
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/gofrs/flock"

	"denova/internal/buildinfo"
	"denova/internal/hostruntime"
)

const (
	githubAPIBase                  = "https://api.github.com/repos"
	updateInstallTimeout           = 30 * time.Minute
	updateDownloadTimeout          = 20 * time.Minute
	automaticCheckInterval         = 6 * time.Hour
	automaticDownloadRetryInterval = time.Hour
	MaxChangelogBytes              = 4 << 20
)

type Phase string

const (
	PhaseStaged      Phase = "staged"
	PhaseWaiting     Phase = "waiting"
	PhaseBackingUp   Phase = "backing_up"
	PhaseApplying    Phase = "applying"
	PhaseStarting    Phase = "starting"
	PhaseRollingBack Phase = "rolling_back"
	PhaseSucceeded   Phase = "succeeded"
	PhaseFailed      Phase = "failed"
)

type Asset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	DownloadURL        string `json:"download_url"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type CheckResult struct {
	CurrentVersion  string    `json:"current_version"`
	LatestVersion   string    `json:"latest_version"`
	UpdateAvailable bool      `json:"update_available"`
	CanInstall      bool      `json:"can_install"`
	Platform        string    `json:"platform"`
	ReleaseURL      string    `json:"release_url"`
	PublishedAt     time.Time `json:"published_at"`
	ReleaseNotes    string    `json:"release_notes,omitempty"`
	Asset           *Asset    `json:"asset,omitempty"`
}

type InstallResult struct {
	PreviousVersion  string `json:"previous_version"`
	InstalledVersion string `json:"installed_version"`
	Status           string `json:"status"`
	Installed        bool   `json:"installed"`
	Staged           bool   `json:"staged"`
	ApplyReady       bool   `json:"apply_ready"`
	RestartRequired  bool   `json:"restart_required"`
	BackupPath       string `json:"backup_path,omitempty"`
	StagedPath       string `json:"staged_path,omitempty"`
	ApplyLogPath     string `json:"apply_log_path,omitempty"`
}

type ApplyResult struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Version string `json:"version"`
	LogPath string `json:"log_path,omitempty"`
}

type InstallProgress struct {
	Phase           string  `json:"phase"`
	AssetName       string  `json:"asset_name,omitempty"`
	ArchivePath     string  `json:"archive_path,omitempty"`
	DownloadedBytes int64   `json:"downloaded_bytes,omitempty"`
	TotalBytes      int64   `json:"total_bytes,omitempty"`
	Percent         float64 `json:"percent,omitempty"`
}

type CompletedUpdate struct {
	ID              string    `json:"id"`
	PreviousVersion string    `json:"previous_version"`
	Version         string    `json:"version"`
	CompletedAt     time.Time `json:"completed_at"`
}

// Status is the stable UI boundary; internal filesystem transaction fields stay private.
type Status struct {
	Distribution    string           `json:"distribution"`
	CompletedUpdate *CompletedUpdate `json:"completed_update,omitempty"`
	Check           *CheckResult     `json:"check,omitempty"`
	CheckedAt       time.Time        `json:"checked_at,omitempty"`
	Operation       string           `json:"operation,omitempty"`
	Progress        *InstallProgress `json:"progress,omitempty"`
	OperationError  string           `json:"operation_error,omitempty"`
	RestartWaiting  bool             `json:"restart_waiting,omitempty"`
	Busy            bool             `json:"busy,omitempty"`
	CurrentVersion  string           `json:"current_version"`
	ID              string           `json:"id,omitempty"`
	Version         string           `json:"version,omitempty"`
	Phase           Phase            `json:"phase"`
	Error           string           `json:"error,omitempty"`
	LogPath         string           `json:"log_path,omitempty"`
}

// Policy is user-wide. Checking never grants permission to download or restart.
type Policy struct {
	Check    bool
	Download bool
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	HTMLURL     string        `json:"html_url"`
	Body        string        `json:"body"`
	PublishedAt time.Time     `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	DownloadURL        string `json:"url"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type Service struct {
	mu              sync.Mutex
	operation       string
	progress        *InstallProgress
	check           *CheckResult
	checkedAt       time.Time
	downloadAttempt time.Time
	operationError  string
	clientMu        sync.Mutex
	repository      string
	currentVersion  string
	httpClient      *http.Client
	executablePath  string
	githubAPIBase   string
	githubRawBase   string
}

func NewService() *Service {
	exe, _ := os.Executable()
	return &Service{
		repository:     buildinfo.Repository,
		currentVersion: buildinfo.Version,
		executablePath: exe,
		githubAPIBase:  githubAPIBase,
		githubRawBase:  "https://raw.githubusercontent.com",
	}
}

func normalizeVersion(v string) string {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(v, "refs/tags/")
	v = strings.TrimPrefix(v, "release-")
	return strings.TrimPrefix(v, "v")
}

func isDevVersion(v string) bool {
	v = strings.TrimSpace(strings.ToLower(v))
	return v == "" || v == "dev" || v == "development" || strings.Contains(v, "dirty")
}

func sameVersion(a, b string) bool { return normalizeVersion(a) == normalizeVersion(b) }

func compareVersions(a, b string) int {
	a, b = normalizeVersion(a), normalizeVersion(b)
	va, errA := semver.NewVersion(strings.Split(a, "-")[0])
	vb, errB := semver.NewVersion(strings.Split(b, "-")[0])
	if errA != nil || errB != nil {
		return strings.Compare(a, b)
	}
	return va.Compare(vb)
}

func (s *Service) beginOperation(operation string) error {
	if buildinfo.Distribution == "desktop" && operation != "checking" {
		return errors.New("desktop updates are managed by the desktop application")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.operation != "" {
		return ErrUpdateBusy
	}
	s.operation, s.operationError, s.progress = operation, "", nil
	if operation == "downloading" {
		s.downloadAttempt = time.Now()
	}
	return nil
}

func (s *Service) endOperation(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.operation = ""
	if err != nil {
		s.operationError = err.Error()
	}
}

func (s *Service) rememberCheck(check CheckResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.check, s.checkedAt = &check, time.Now()
}

func (s *Service) Check(ctx context.Context) (result CheckResult, err error) {
	if err = s.beginOperation("checking"); err != nil {
		return result, err
	}
	defer func() { s.endOperation(err) }()
	s.mu.Lock()
	s.checkedAt = time.Now()
	s.mu.Unlock()
	release, err := s.latestRelease(ctx)
	if err != nil {
		return CheckResult{}, err
	}
	result = s.checkRelease(release)
	s.rememberCheck(result)
	return result, nil
}

func (s *Service) checkRelease(release githubRelease) CheckResult {
	platform := platformKey(runtime.GOOS, runtime.GOARCH)
	asset := selectAsset(release.Assets, platform)
	current, latest := s.currentVersion, normalizeVersion(release.TagName)
	updateAvailable := !isDevVersion(current) && latest != "" && compareVersions(current, latest) < 0
	result := CheckResult{
		CurrentVersion:  current,
		LatestVersion:   latest,
		UpdateAvailable: updateAvailable,
		CanInstall:      buildinfo.Distribution == "web" && updateAvailable && asset != nil && selectChecksumAsset(release.Assets) != nil,
		Platform:        platform,
		ReleaseURL:      release.HTMLURL,
		PublishedAt:     release.PublishedAt,
		ReleaseNotes:    release.Body,
	}
	if asset != nil {
		result.Asset = &Asset{Name: asset.Name, Size: asset.Size, DownloadURL: asset.DownloadURL, BrowserDownloadURL: asset.BrowserDownloadURL}
	}
	return result
}

func (s *Service) Status() (Status, error) {
	status := Status{CurrentVersion: s.currentVersion, Phase: "idle", Distribution: buildinfo.Distribution}
	if buildinfo.Distribution == "desktop" {
		return status, nil
	}
	completed, err := s.CompletedUpdate()
	if err != nil {
		return status, err
	}
	status.CompletedUpdate = completed
	s.mu.Lock()
	status.Check, status.CheckedAt = s.check, s.checkedAt
	status.Operation, status.Progress, status.OperationError = s.operation, s.progress, s.operationError
	s.mu.Unlock()
	path, err := readPendingManifestRef(updateDataDir(filepath.Dir(s.executablePath)))
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	m, err := readManifest(path)
	if err != nil {
		return status, err
	}
	status.ID, status.Version, status.Phase, status.Error, status.LogPath = m.ID, m.Version, m.State, m.Error, m.LogPath
	if rel, err := filepath.Rel(m.InstallDir, m.LogPath); err == nil {
		status.LogPath = filepath.ToSlash(rel)
	}
	return status, nil
}

// RunAutomatic is an App-owned worker: its caller owns cancellation, panic recovery and joining.
func (s *Service) RunAutomatic(ctx context.Context, policy func() (Policy, error)) {
	if isDevVersion(s.currentVersion) {
		return
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			p, err := policy()
			if err == nil {
				err = s.updateDue(ctx, p, time.Now())
			}
			if err != nil && !errors.Is(err, ErrUpdateBusy) && ctx.Err() == nil {
				slog.WarnContext(ctx, "automatic_update_failed", "error", err)
			}
			timer.Reset(time.Minute)
		}
	}
}

func (s *Service) updateDue(ctx context.Context, policy Policy, now time.Time) error {
	if !policy.Check {
		return nil
	}
	status, err := s.Status()
	if err != nil || status.Operation != "" {
		return err
	}
	switch status.Phase {
	case "idle", PhaseSucceeded, PhaseFailed:
	case PhaseStaged, PhaseWaiting, PhaseBackingUp, PhaseApplying, PhaseStarting, PhaseRollingBack:
		return nil
	default:
		return fmt.Errorf("unsupported update phase %q", status.Phase)
	}
	check := status.Check
	if now.Sub(status.CheckedAt) >= automaticCheckInterval {
		result, err := s.Check(ctx)
		if err != nil {
			return err
		}
		check = &result
	}
	if !policy.Download || check == nil || !check.CanInstall {
		return nil
	}
	if status.Phase == PhaseFailed && sameVersion(status.Version, check.LatestVersion) {
		return nil
	}
	s.mu.Lock()
	attempt := s.downloadAttempt
	s.mu.Unlock()
	if now.Sub(attempt) < automaticDownloadRetryInterval {
		return nil
	}
	_, err = s.Install(ctx)
	return err
}

func (s *Service) ensureHTTPClient() {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if s.httpClient != nil {
		return
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		s.httpClient = &http.Client{Timeout: 60 * time.Second}
		return
	}
	transport := base.Clone()
	transport.Proxy = hostruntime.NewHTTPProxy()
	s.httpClient = &http.Client{Timeout: 60 * time.Second, Transport: transport}
}

func (s *Service) downloadHTTPClient() *http.Client {
	s.ensureHTTPClient()
	client := *s.httpClient
	client.Timeout = 0
	return &client
}

func (s *Service) githubLatestReleaseURL() string {
	base := strings.TrimRight(s.githubAPIBase, "/")
	if base == "" {
		base = githubAPIBase
	}
	return base + "/" + strings.Trim(s.repository, "/") + "/releases/latest"
}

func (s *Service) latestRelease(ctx context.Context) (githubRelease, error) {
	s.ensureHTTPClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.githubLatestReleaseURL(), nil)
	if err != nil {
		return githubRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "denova-update-checker")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return githubRelease{}, fmt.Errorf("check GitHub release: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return githubRelease{}, fmt.Errorf("check GitHub release: HTTP %d %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var release githubRelease
	if err := json.NewDecoder(resp.Body).Decode(&release); err != nil {
		return githubRelease{}, fmt.Errorf("decode GitHub release response: %w", err)
	}
	return release, nil
}

func (s *Service) CompletedUpdate() (*CompletedUpdate, error) {
	root := updateDataDir(filepath.Dir(s.executablePath))
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read completed updates: %w", err)
	}
	var completed *CompletedUpdate
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "pending-") {
			continue
		}
		path := filepath.Join(root, entry.Name(), manifestFileName)
		m, err := readManifest(path)
		if err != nil || m.State != PhaseSucceeded || m.PreviousVersion == "" || !sameVersion(m.Version, s.currentVersion) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("stat completed update: %w", err)
		}
		if completed == nil || info.ModTime().After(completed.CompletedAt) {
			completed = &CompletedUpdate{ID: m.ID, PreviousVersion: m.PreviousVersion, Version: m.Version, CompletedAt: info.ModTime().UTC()}
		}
	}
	return completed, nil
}

// Changelog reads an already staged package when possible, or fetches the target tag.
func (s *Service) Changelog(ctx context.Context, version string) (string, error) {
	if path, err := readPendingManifestRef(updateDataDir(filepath.Dir(s.executablePath))); err == nil {
		if m, err := readManifest(path); err == nil && sameVersion(m.Version, version) {
			data, err := os.ReadFile(filepath.Join(m.SourceDir, "CHANGELOG.md"))
			if err == nil {
				if len(data) > MaxChangelogBytes {
					return "", fmt.Errorf("staged changelog exceeds %d bytes", MaxChangelogBytes)
				}
				return string(data), nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("read staged changelog: %w", err)
			}
		}
	}
	s.ensureHTTPClient()
	endpoint := strings.TrimRight(s.githubRawBase, "/") + "/" + strings.Trim(s.repository, "/") + "/" + url.PathEscape("v"+normalizeVersion(version)) + "/CHANGELOG.md"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "denova-update-checker")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("read release changelog: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("read release changelog: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxChangelogBytes+1))
	if err != nil {
		return "", fmt.Errorf("read release changelog: %w", err)
	}
	if len(data) > MaxChangelogBytes {
		return "", fmt.Errorf("release changelog exceeds %d bytes", MaxChangelogBytes)
	}
	return string(data), nil
}

func (s *Service) releaseChecksum(ctx context.Context, release githubRelease, assetName string) (string, error) {
	asset := selectChecksumAsset(release.Assets)
	if asset == nil {
		return "", fmt.Errorf("release is missing checksums.txt; refusing to install %q", assetName)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetDownloadURL(asset.BrowserDownloadURL, asset.DownloadURL), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/octet-stream")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download checksums: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == assetName {
			if digest, err := hex.DecodeString(fields[0]); err != nil || len(digest) != sha256.Size {
				return "", fmt.Errorf("invalid SHA-256 for %s", assetName)
			}
			return strings.ToLower(fields[0]), nil
		}
	}
	return "", fmt.Errorf("checksums.txt is missing %s", assetName)
}

func platformKey(goos, goarch string) string {
	if goos == "macos" {
		goos = "darwin"
	}
	if goarch == "amd64" {
		goarch = "x64"
	}
	return goos + "-" + goarch
}

func selectAsset(assets []githubAsset, platform string) *githubAsset {
	var legacy *githubAsset
	for i := range assets {
		name := strings.ToLower(assets[i].Name)
		match := archiveNamePattern.FindStringSubmatch(name)
		if len(match) != 5 || platformKey(match[2], match[3]) != platform {
			continue
		}
		if strings.HasPrefix(name, "denova-webui-") {
			return &assets[i]
		}
		if legacy == nil {
			legacy = &assets[i]
		}
	}
	return legacy
}

func selectChecksumAsset(assets []githubAsset) *githubAsset {
	for i := range assets {
		if strings.EqualFold(assets[i].Name, "checksums.txt") {
			return &assets[i]
		}
	}
	return nil
}

func assetDownloadURL(browserURL, apiURL string) string {
	if strings.TrimSpace(browserURL) != "" {
		return browserURL
	}
	return apiURL
}

func setPhase(path string, m *ApplyManifest, phase Phase, cause error) error {
	m.State, m.Error = phase, ""
	if cause != nil {
		m.Error = cause.Error()
	}
	slog.Info("update_state_changed", "id", m.ID, "version", m.Version, "phase", phase, "error", m.Error)
	return writeManifest(path, *m)
}

func lockInstallation(installDir string) (func(), error) {
	root := updateDataDir(installDir)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	lock := flock.New(filepath.Join(root, "update.lock"), flock.SetPermissions(0o600))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, ErrUpdateBusy
	}
	return func() {
		if err := lock.Unlock(); err != nil {
			slog.Error("update_unlock_failed", "error", err)
		}
	}, nil
}

func (s *Service) lockOperation() (func(), error) {
	if s.executablePath == "" {
		return nil, fmt.Errorf("cannot locate current executable")
	}
	unlock, err := lockInstallation(filepath.Dir(s.executablePath))
	if err != nil {
		return nil, err
	}
	status, err := s.Status()
	if err == nil {
		switch status.Phase {
		case "idle", PhaseStaged, PhaseSucceeded, PhaseFailed:
		case PhaseWaiting, PhaseBackingUp, PhaseApplying, PhaseStarting, PhaseRollingBack:
			err = ErrUpdateBusy
		default:
			err = fmt.Errorf("unsupported update phase %q", status.Phase)
		}
	}
	if err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func pruneCompletedUpdates(m ApplyManifest, logger *slog.Logger) {
	root := updateDataDir(m.InstallDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		logger.Warn("update_cleanup_failed", "error", err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || (entry.Name() != "downloads" && !strings.HasPrefix(entry.Name(), "pending-")) {
			continue
		}
		path := filepath.Join(root, entry.Name())
		if filepath.Clean(path) == filepath.Dir(m.SourceDir) {
			continue
		}
		if err := os.RemoveAll(path); err != nil {
			logger.Warn("update_cleanup_failed", "path", path, "error", err)
		}
	}
}
