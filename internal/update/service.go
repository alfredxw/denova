package update

import (
	"archive/tar"
	"archive/zip"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/cavaliergopher/grab/v3"
	"github.com/gofrs/flock"

	"denova/internal/buildinfo"
	"denova/internal/hostruntime"
)

const (
	MaxLocalArchiveBytes           int64 = 512 << 20
	MaxChangelogBytes                    = 4 << 20
	githubAPIBase                        = "https://api.github.com/repos"
	updateInstallTimeout                 = 30 * time.Minute
	updateDownloadTimeout                = 20 * time.Minute
	automaticCheckInterval               = 6 * time.Hour
	automaticDownloadRetryInterval       = time.Hour
)

var (
	ErrInvalidPackage  = errors.New("invalid release package")
	ErrPackagePlatform = errors.New("release package does not match this platform")
	ErrPackageVersion  = errors.New("release package must be newer than the running release")
	ErrPackageTooLarge = errors.New("release package exceeds the size limit")
	ErrUpdateBusy      = errors.New("another update operation is in progress")
	updateOperation    sync.Mutex
	archiveNamePattern = regexp.MustCompile(`^denova-(?:webui-)?v?([0-9]+\.[0-9]+\.[0-9]+)-(macos|darwin|linux|windows)-(x64|arm64)\.(zip|tar\.gz)$`)
)

type Phase string

const (
	PhaseStaged      Phase = "staged"
	phaseWaiting     Phase = "waiting"
	phaseBackingUp   Phase = "backing_up"
	phaseApplying    Phase = "applying"
	phaseStarting    Phase = "starting"
	phaseRollingBack Phase = "rolling_back"
	phaseSucceeded   Phase = "succeeded"
	phaseFailed      Phase = "failed"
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
type Policy struct{ Check, Download bool }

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
	mu, clientMu                  sync.Mutex
	operation, operationError     string
	progress                      *InstallProgress
	check                         *CheckResult
	checkedAt, downloadAttempt    time.Time
	repository, currentVersion    string
	executablePath, githubAPIBase string
	githubRawBase                 string
	httpClient                    *http.Client
}

func NewService() *Service {
	exe, _ := os.Executable()
	return &Service{
		repository: buildinfo.Repository, currentVersion: buildinfo.Version, executablePath: exe,
		githubAPIBase: githubAPIBase, githubRawBase: "https://raw.githubusercontent.com",
	}
}

func (s *Service) updateDir() string { return updateDataDir(filepath.Dir(s.executablePath)) }

func (s *Service) pendingManifest() (string, applyManifest, error) {
	p, err := readPendingManifestRef(s.updateDir())
	if err != nil {
		return "", applyManifest{}, err
	}
	m, err := readManifest(p)
	return p, m, err
}

func (s *Service) withOperation(op string, fn func() error) (err error) {
	if buildinfo.Distribution == "desktop" && op != "checking" {
		return errors.New("desktop updates are managed by the desktop application")
	}
	s.mu.Lock()
	if s.operation != "" {
		s.mu.Unlock()
		return ErrUpdateBusy
	}
	s.operation, s.operationError, s.progress = op, "", nil
	if op == "downloading" {
		s.downloadAttempt = time.Now()
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.operation = ""
		if err != nil {
			s.operationError = err.Error()
		}
		s.mu.Unlock()
	}()
	return fn()
}

func (s *Service) withLockedOperation(op string, fn func(Status, func()) error) error {
	run := func() error {
		if !updateOperation.TryLock() {
			return ErrUpdateBusy
		}
		defer updateOperation.Unlock()
		unlock, status, err := s.lockOperation()
		if err != nil {
			return err
		}
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(unlock) }
		defer release()
		return fn(status, release)
	}
	if op != "" {
		return s.withOperation(op, run)
	}
	if buildinfo.Distribution == "desktop" {
		return errors.New("desktop updates are managed by the desktop application")
	}
	return run()
}

func (s *Service) fetchReleaseCheck(ctx context.Context) (githubRelease, CheckResult, error) {
	release, err := s.latestRelease(ctx)
	if err != nil {
		return githubRelease{}, CheckResult{}, err
	}
	res := s.checkRelease(release)
	s.mu.Lock()
	s.check, s.checkedAt = &res, time.Now()
	s.mu.Unlock()
	return release, res, nil
}

func (s *Service) Check(ctx context.Context) (CheckResult, error) {
	var result CheckResult
	err := s.withOperation("checking", func() error {
		s.mu.Lock()
		s.checkedAt = time.Now()
		s.mu.Unlock()
		var err error
		_, result, err = s.fetchReleaseCheck(ctx)
		return err
	})
	return result, err
}

func (s *Service) checkRelease(release githubRelease) CheckResult {
	platform := platformKey(runtime.GOOS, runtime.GOARCH)
	asset := selectAsset(release.Assets, platform)
	current, latest := s.currentVersion, normalizeVersion(release.TagName)
	avail := !isDevVersion(current) && latest != "" && compareVersions(current, latest) < 0
	res := CheckResult{
		CurrentVersion: current, LatestVersion: latest, UpdateAvailable: avail,
		CanInstall: buildinfo.Distribution == "web" && avail && asset != nil && selectChecksumAsset(release.Assets) != nil,
		Platform:   platform, ReleaseURL: release.HTMLURL, PublishedAt: release.PublishedAt, ReleaseNotes: release.Body,
	}
	if asset != nil {
		res.Asset = &Asset{Name: asset.Name, Size: asset.Size, DownloadURL: asset.DownloadURL, BrowserDownloadURL: asset.BrowserDownloadURL}
	}
	return res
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
	status.Check, status.CheckedAt, status.Operation, status.Progress, status.OperationError = s.check, s.checkedAt, s.operation, s.progress, s.operationError
	s.mu.Unlock()
	_, m, err := s.pendingManifest()
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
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

func checkPhaseState(p Phase) (active bool, err error) {
	switch p {
	case "idle", PhaseStaged, phaseSucceeded, phaseFailed:
		return false, nil
	case phaseWaiting, phaseBackingUp, phaseApplying, phaseStarting, phaseRollingBack:
		return true, nil
	default:
		return false, fmt.Errorf("unsupported update phase %q", p)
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
	if active, err := checkPhaseState(status.Phase); err != nil || active || status.Phase == PhaseStaged {
		return err
	}
	check := status.Check
	if now.Sub(status.CheckedAt) >= automaticCheckInterval {
		result, err := s.Check(ctx)
		if err != nil {
			return err
		}
		check = &result
	}
	if !policy.Download || check == nil || !check.CanInstall || (status.Phase == phaseFailed && sameVersion(status.Version, check.LatestVersion)) {
		return nil
	}
	s.mu.Lock()
	attempt := s.downloadAttempt
	s.mu.Unlock()
	if now.Sub(attempt) < automaticDownloadRetryInterval {
		return nil
	}
	_, err = s.InstallWithProgress(ctx, nil)
	return err
}

func (s *Service) InstallWithProgress(ctx context.Context, listener func(InstallProgress)) (InstallResult, error) {
	var result InstallResult
	err := s.withLockedOperation("downloading", func(status Status, _ func()) error {
		if status.Phase == PhaseStaged {
			return ErrUpdateBusy
		}
		progress := func(p InstallProgress) {
			s.mu.Lock()
			s.progress = &p
			s.mu.Unlock()
			if listener != nil {
				listener(p)
			}
		}
		installCtx, cancel := context.WithTimeout(ctx, updateInstallTimeout)
		defer cancel()
		progress(InstallProgress{Phase: "checking"})
		release, check, err := s.fetchReleaseCheck(installCtx)
		if err != nil {
			return err
		}
		if !check.UpdateAvailable {
			return errors.New("no update is available")
		}
		if check.Asset == nil {
			return errors.New("no release asset matches the current platform")
		}
		downloadDir := filepath.Join(s.updateDir(), "downloads")
		if err := os.MkdirAll(downloadDir, 0o755); err != nil {
			return fmt.Errorf("create update download directory: %w", err)
		}
		digest, err := s.releaseChecksum(installCtx, release, check.Asset.Name)
		if err != nil {
			return err
		}
		archivePath := filepath.Join(downloadDir, digest, check.Asset.Name)
		if err := s.downloadAsset(installCtx, cmp.Or(strings.TrimSpace(check.Asset.BrowserDownloadURL), check.Asset.DownloadURL), archivePath, check.Asset.Size, digest, progress); err != nil {
			return err
		}
		progress(InstallProgress{Phase: "verifying", AssetName: check.Asset.Name, ArchivePath: archivePath, Percent: 100})
		result, err = s.stageArchive(installCtx, archivePath, check.LatestVersion, progress)
		return err
	})
	return result, err
}

func (s *Service) InstallLocal(ctx context.Context, name string, archive io.Reader) (InstallResult, error) {
	var result InstallResult
	err := s.withLockedOperation("uploading", func(_ Status, _ func()) error {
		if isDevVersion(s.currentVersion) {
			return ErrPackageVersion
		}
		match := archiveNamePattern.FindStringSubmatch(name)
		if len(match) != 5 {
			return ErrInvalidPackage
		}
		version := match[1]
		if platformKey(match[2], match[3]) != platformKey(runtime.GOOS, runtime.GOARCH) {
			return ErrPackagePlatform
		}
		if compareVersions(s.currentVersion, version) >= 0 {
			return ErrPackageVersion
		}
		if (runtime.GOOS == "windows" && match[4] != "zip") || (runtime.GOOS != "windows" && match[4] != "tar.gz") {
			return ErrInvalidPackage
		}
		updateDir := s.updateDir()
		if err := os.MkdirAll(updateDir, 0o755); err != nil {
			return err
		}
		tempDir, err := os.MkdirTemp(updateDir, "local-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tempDir)
		archivePath := filepath.Join(tempDir, name)
		file, err := os.Create(archivePath)
		if err != nil {
			return err
		}
		size, copyErr := io.Copy(file, io.LimitReader(archive, MaxLocalArchiveBytes+1))
		if err := errors.Join(copyErr, file.Close()); err != nil {
			return err
		}
		if size > MaxLocalArchiveBytes {
			return ErrPackageTooLarge
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		slog.InfoContext(ctx, "Preparing local update package", "asset", name, "version", version, "size", size)
		result, err = s.stageArchive(ctx, archivePath, version, nil)
		return err
	})
	return result, err
}

func (s *Service) CompletedUpdate() (*CompletedUpdate, error) {
	root := s.updateDir()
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
		p := filepath.Join(root, entry.Name(), manifestFileName)
		m, err := readManifest(p)
		if err != nil || m.State != phaseSucceeded || m.PreviousVersion == "" || !sameVersion(m.Version, s.currentVersion) {
			continue
		}
		info, err := os.Stat(p)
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
	if _, m, err := s.pendingManifest(); err == nil && sameVersion(m.Version, version) {
		if data, err := os.ReadFile(filepath.Join(m.SourceDir, "CHANGELOG.md")); err == nil {
			if len(data) > MaxChangelogBytes {
				return "", fmt.Errorf("staged changelog exceeds %d bytes", MaxChangelogBytes)
			}
			return string(data), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read staged changelog: %w", err)
		}
	}
	endpoint := strings.TrimRight(s.githubRawBase, "/") + "/" + strings.Trim(s.repository, "/") + "/" + url.PathEscape("v"+normalizeVersion(version)) + "/CHANGELOG.md"
	data, err := s.httpGetBytes(ctx, endpoint, "", MaxChangelogBytes, "read release changelog")
	return string(data), err
}

func (s *Service) ensureHTTPClient() {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if s.httpClient != nil {
		return
	}
	var transport http.RoundTripper
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		t := base.Clone()
		t.Proxy = hostruntime.NewHTTPProxy()
		transport = t
	}
	s.httpClient = &http.Client{Timeout: 60 * time.Second, Transport: transport}
}

func (s *Service) downloadHTTPClient() *http.Client {
	s.ensureHTTPClient()
	client := *s.httpClient
	client.Timeout = 0
	return &client
}

func (s *Service) httpGetBytes(ctx context.Context, endpoint, accept string, maxBytes int64, op string) ([]byte, error) {
	s.ensureHTTPClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "denova-update-checker")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("%s: HTTP %d %s", op, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", op, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", op, maxBytes)
	}
	return data, nil
}

func (s *Service) githubLatestReleaseURL() string {
	return cmp.Or(strings.TrimRight(s.githubAPIBase, "/"), githubAPIBase) + "/" + strings.Trim(s.repository, "/") + "/releases/latest"
}

func (s *Service) latestRelease(ctx context.Context) (githubRelease, error) {
	data, err := s.httpGetBytes(ctx, s.githubLatestReleaseURL(), "application/vnd.github+json", 4<<20, "check GitHub release")
	if err != nil {
		return githubRelease{}, err
	}
	var release githubRelease
	if err := json.Unmarshal(data, &release); err != nil {
		return githubRelease{}, fmt.Errorf("decode GitHub release response: %w", err)
	}
	return release, nil
}

func (s *Service) releaseChecksum(ctx context.Context, release githubRelease, assetName string) (string, error) {
	asset := selectChecksumAsset(release.Assets)
	if asset == nil {
		return "", fmt.Errorf("release is missing checksums.txt; refusing to install %q", assetName)
	}
	data, err := s.httpGetBytes(ctx, cmp.Or(strings.TrimSpace(asset.BrowserDownloadURL), asset.DownloadURL), "application/octet-stream", 1<<20, "download checksums")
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

func (s *Service) downloadAsset(ctx context.Context, endpoint, target string, expectedSize int64, digest string, progress func(InstallProgress)) error {
	if actual, err := fileSHA256(target); err == nil && actual == digest {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, updateDownloadTimeout)
	defer cancel()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	checksum, err := hex.DecodeString(digest)
	if err != nil || len(checksum) != sha256.Size {
		return fmt.Errorf("invalid update checksum")
	}
	client := grab.NewClient()
	client.HTTPClient = s.downloadHTTPClient()
	report := func(resp *grab.Response) {
		if progress == nil {
			return
		}
		total, dl := max(resp.Size(), expectedSize), resp.BytesComplete()
		pct := resp.Progress() * 100
		if total > 0 && dl > 0 {
			pct = float64(dl) / float64(total) * 100
		}
		progress(InstallProgress{Phase: "downloading", AssetName: filepath.Base(target), ArchivePath: target, DownloadedBytes: dl, TotalBytes: total, Percent: min(100, max(0, pct))})
	}
	var dlErr error
	for attempt := 1; attempt <= 3; attempt++ {
		req, err := grab.NewRequest(target+".download", endpoint)
		if err != nil {
			return err
		}
		req, req.Size = req.WithContext(ctx), expectedSize
		req.SetChecksum(sha256.New(), checksum, true)
		req.HTTPRequest.Header.Set("Accept", "application/octet-stream")
		req.HTTPRequest.Header.Set("User-Agent", "denova-updater")
		slog.InfoContext(ctx, "update_download_started", "asset", filepath.Base(target), "attempt", attempt)
		resp, ticker := client.Do(req), time.NewTicker(200*time.Millisecond)
		for done := false; !done; {
			select {
			case <-ticker.C:
				report(resp)
			case <-resp.Done:
				done = true
			}
		}
		ticker.Stop()
		if dlErr = resp.Err(); dlErr == nil {
			if err := renameUpdatePath(target+".download", target); err != nil {
				return err
			}
			report(resp)
			return nil
		}
		if errors.Is(dlErr, grab.ErrBadLength) {
			_ = os.Remove(target + ".download")
		}
		var netErr net.Error
		var status grab.StatusCodeError
		retryable := errors.Is(dlErr, io.ErrUnexpectedEOF) || errors.Is(dlErr, grab.ErrBadChecksum) || errors.Is(dlErr, grab.ErrBadLength) || errors.As(dlErr, &netErr) || (errors.As(dlErr, &status) && (status == 429 || status >= 500))
		if !retryable || attempt == 3 || ctx.Err() != nil {
			break
		}
		slog.WarnContext(ctx, "update_download_retry", "attempt", attempt, "error", dlErr)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		}
	}
	return fmt.Errorf("download update package: %w", dlErr)
}

func (s *Service) stageArchive(ctx context.Context, archivePath, version string, progress func(InstallProgress)) (InstallResult, error) {
	extractDir, err := os.MkdirTemp(filepath.Dir(archivePath), "extract-")
	if err != nil {
		return InstallResult{}, err
	}
	defer os.RemoveAll(extractDir)
	emit := func(phase string) {
		if progress != nil {
			progress(InstallProgress{Phase: phase, AssetName: filepath.Base(archivePath), ArchivePath: archivePath, Percent: 100})
		}
	}
	emit("extracting")
	if err := extractArchive(archivePath, extractDir); err != nil {
		return InstallResult{}, fmt.Errorf("%w: %v", ErrInvalidPackage, err)
	}
	if err := ctx.Err(); err != nil {
		return InstallResult{}, err
	}
	emit("staging")
	result, err := s.stageUpdate(filepath.Join(extractDir, releasePackageRootName), version)
	if err == nil {
		emit("staged")
	}
	return result, err
}

func (s *Service) stageUpdate(packageRoot, version string) (InstallResult, error) {
	if err := validateReleasePackage(packageRoot, filepath.Base(s.executablePath), updaterExecutableName()); err != nil {
		return InstallResult{}, fmt.Errorf("%w: %v", ErrInvalidPackage, err)
	}
	installDir, updateDir := filepath.Dir(s.executablePath), s.updateDir()
	if err := os.MkdirAll(updateDir, 0o755); err != nil {
		return InstallResult{}, err
	}
	stagedRoot, err := os.MkdirTemp(updateDir, "pending-"+safeUpdateName(version)+"-")
	if err != nil {
		return InstallResult{}, err
	}
	stagedDir, backupDir, staged := filepath.Join(stagedRoot, releasePackageRootName), filepath.Join(stagedRoot, "backup"), false
	defer func() {
		if !staged {
			_ = os.RemoveAll(stagedRoot)
		}
	}()
	if err := renameUpdatePath(packageRoot, stagedDir); err != nil {
		return InstallResult{}, fmt.Errorf("stage update package: %w", err)
	}
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return InstallResult{}, err
	}
	manifestPath := filepath.Join(stagedRoot, manifestFileName)
	manifest := applyManifest{
		ID: rand.Text(), State: PhaseStaged, PreviousVersion: s.currentVersion,
		SourceDir: stagedDir, InstallDir: installDir, BackupDir: backupDir, CurrentPID: os.Getpid(),
		TargetExecutable: s.executablePath, UpdaterExecutable: filepath.Join(stagedDir, updaterExecutableName()),
		RelaunchArgs: relaunchArgs(os.Args, s.executablePath), Version: version, LogPath: filepath.Join(stagedRoot, applyLogFileName),
	}
	if err := writeManifest(manifestPath, manifest); err != nil {
		return InstallResult{}, err
	}
	if err := writePendingManifestRef(updateDir, manifestPath); err != nil {
		return InstallResult{}, err
	}
	staged = true
	slog.InfoContext(context.Background(), fmt.Sprintf("[update] Update staged old=%s new=%s staged=%s manifest=%s", s.currentVersion, version, stagedDir, manifestPath))
	return InstallResult{
		PreviousVersion: s.currentVersion, InstalledVersion: version, Status: "staged",
		Staged: true, ApplyReady: true, RestartRequired: true, BackupPath: backupDir, StagedPath: stagedDir, ApplyLogPath: manifest.LogPath,
	}, nil
}

func (s *Service) lockOperation() (func(), Status, error) {
	if s.executablePath == "" {
		return nil, Status{}, fmt.Errorf("cannot locate current executable")
	}
	unlock, err := lockInstallation(filepath.Dir(s.executablePath))
	if err != nil {
		return nil, Status{}, err
	}
	status, err := s.Status()
	if err == nil {
		if active, phaseErr := checkPhaseState(status.Phase); phaseErr != nil {
			err = phaseErr
		} else if active {
			err = ErrUpdateBusy
		}
	}
	if err != nil {
		unlock()
		return nil, Status{}, err
	}
	return unlock, status, nil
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

func normalizeVersion(v string) string {
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(v), "refs/tags/"), "release-"), "v")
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
		if match := archiveNamePattern.FindStringSubmatch(name); len(match) == 5 && platformKey(match[2], match[3]) == platform {
			if strings.HasPrefix(name, "denova-webui-") {
				return &assets[i]
			}
			if legacy == nil {
				legacy = &assets[i]
			}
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

func safeUpdateName(version string) string {
	return strings.NewReplacer("/", "-", "\\", "-", ":", "-", " ", "-").Replace(cmp.Or(strings.TrimSpace(version), "unknown"))
}

func validateReleasePackage(packageRoot, exeName, updaterName string) error {
	for _, name := range []string{exeName, updaterName} {
		if fi, err := os.Stat(filepath.Join(packageRoot, name)); err != nil {
			return fmt.Errorf("update package is missing executable %s: %w", name, err)
		} else if fi.IsDir() {
			return fmt.Errorf("update executable is a directory: %s", name)
		}
	}
	if fi, err := os.Stat(filepath.Join(packageRoot, "skills")); err != nil || !fi.IsDir() {
		return fmt.Errorf("update package is missing directory skills: %w", err)
	}
	if hostruntime.DiscoverForExecutable(filepath.Join(packageRoot, exeName)).Ripgrep == "" {
		return fmt.Errorf("update package is missing executable bundled ripgrep")
	}
	for _, name := range []string{"LICENSE-MIT", "UNLICENSE"} {
		if info, err := os.Stat(filepath.Join(packageRoot, "licenses", "ripgrep", name)); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("update package is missing ripgrep license %s: %w", name, err)
		}
	}
	return nil
}

type archiveExtractor struct {
	targetDir string
	entries   int
	expanded  uint64
}

func (e *archiveExtractor) extract(name string, size uint64, isDir bool, mode os.FileMode, src io.Reader) error {
	if e.entries++; size > (2<<30)-e.expanded || e.entries > 30000 {
		return errors.New("update archive exceeds extraction limits")
	}
	e.expanded += size
	target, err := safeJoin(e.targetDir, name)
	if err != nil {
		return err
	}
	if isDir {
		return os.MkdirAll(target, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, src)
	return errors.Join(copyErr, out.Close())
}

func extractArchive(archivePath, targetDir string) error {
	ex := archiveExtractor{targetDir: targetDir}
	switch {
	case strings.HasSuffix(archivePath, ".zip"):
		r, err := zip.OpenReader(archivePath)
		if err != nil {
			return fmt.Errorf("open zip update archive: %w", err)
		}
		defer r.Close()
		for _, f := range r.File {
			if !f.Mode().IsRegular() && !f.FileInfo().IsDir() {
				return errors.New("update archive contains special files")
			}
			var src io.ReadCloser
			if !f.FileInfo().IsDir() {
				if src, err = f.Open(); err != nil {
					return err
				}
			}
			err = ex.extract(f.Name, f.UncompressedSize64, f.FileInfo().IsDir(), f.FileInfo().Mode(), src)
			if src != nil {
				_ = src.Close()
			}
			if err != nil {
				return err
			}
		}
		return nil
	case strings.HasSuffix(archivePath, ".tar.gz"):
		f, err := os.Open(archivePath)
		if err != nil {
			return fmt.Errorf("open tar.gz update archive: %w", err)
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("read gzip update archive: %w", err)
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
			if h.Size < 0 {
				return errors.New("update archive exceeds extraction limits")
			}
			if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA {
				return errors.New("update archive contains special files")
			}
			if err := ex.extract(h.Name, uint64(h.Size), h.Typeflag == tar.TypeDir, h.FileInfo().Mode(), tr); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported update archive format: %s", filepath.Base(archivePath))
	}
}

func safeJoin(root, name string) (string, error) {
	if strings.ContainsAny(name, `\:`) || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("update archive contains an invalid path: %s", name)
	}
	target := filepath.Join(root, filepath.Clean(name))
	if rel, err := filepath.Rel(root, target); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("update archive contains an invalid path: %s", name)
	}
	return target, nil
}
