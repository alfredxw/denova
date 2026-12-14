package update

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cavaliergopher/grab/v3"

	"denova/internal/hostruntime"
)

const MaxLocalArchiveBytes int64 = 512 << 20

var (
	ErrInvalidPackage  = errors.New("invalid release package")
	ErrPackagePlatform = errors.New("release package does not match this platform")
	ErrPackageVersion  = errors.New("release package must be newer than the running release")
	ErrPackageTooLarge = errors.New("release package exceeds the size limit")
	ErrUpdateBusy      = errors.New("another update operation is in progress")
	updateOperation    sync.Mutex
	archiveNamePattern = regexp.MustCompile(`^denova-(?:webui-)?v?([0-9]+\.[0-9]+\.[0-9]+)-(macos|darwin|linux|windows)-(x64|arm64)\.(zip|tar\.gz)$`)
)

func (s *Service) Install(ctx context.Context) (InstallResult, error) {
	return s.InstallWithProgress(ctx, nil)
}

func (s *Service) InstallWithProgress(ctx context.Context, progress func(InstallProgress)) (result InstallResult, err error) {
	if err = s.beginOperation("downloading"); err != nil {
		return result, err
	}
	defer func() { s.endOperation(err) }()
	listener := progress
	progress = func(p InstallProgress) {
		s.mu.Lock()
		s.progress = &p
		s.mu.Unlock()
		reportInstallProgress(listener, p)
	}
	if !updateOperation.TryLock() {
		return InstallResult{}, ErrUpdateBusy
	}
	defer updateOperation.Unlock()
	releaseLock, err := s.lockOperation()
	if err != nil {
		return InstallResult{}, err
	}
	defer releaseLock()
	status, err := s.Status()
	if err != nil {
		return InstallResult{}, err
	}
	if status.Phase == PhaseStaged {
		return InstallResult{}, ErrUpdateBusy
	}
	installCtx, cancel := context.WithTimeout(ctx, updateInstallTimeout)
	defer cancel()

	reportInstallProgress(progress, InstallProgress{Phase: "checking"})
	release, err := s.latestRelease(installCtx)
	if err != nil {
		return InstallResult{}, err
	}
	check := s.checkRelease(release)
	s.rememberCheck(check)
	if !check.UpdateAvailable {
		return InstallResult{}, errors.New("no update is available")
	}
	if check.Asset == nil {
		return InstallResult{}, errors.New("no release asset matches the current platform")
	}
	if s.executablePath == "" {
		return InstallResult{}, errors.New("cannot locate the current executable")
	}
	downloadDir := filepath.Join(updateDataDir(filepath.Dir(s.executablePath)), "downloads")
	if err := os.MkdirAll(downloadDir, 0o755); err != nil {
		return InstallResult{}, fmt.Errorf("create update download directory: %w", err)
	}
	digest, err := s.releaseChecksum(installCtx, release, check.Asset.Name)
	if err != nil {
		return InstallResult{}, err
	}
	archivePath := filepath.Join(downloadDir, digest, check.Asset.Name)
	if err := s.downloadAsset(installCtx, assetDownloadURL(check.Asset.BrowserDownloadURL, check.Asset.DownloadURL), archivePath, check.Asset.Size, digest, progress); err != nil {
		return InstallResult{}, err
	}
	reportInstallProgress(progress, InstallProgress{Phase: "verifying", AssetName: check.Asset.Name, ArchivePath: archivePath, Percent: 100})
	return s.stageArchive(installCtx, archivePath, check.LatestVersion, progress)
}

func (s *Service) InstallLocal(ctx context.Context, name string, archive io.Reader) (result InstallResult, err error) {
	if err = s.beginOperation("uploading"); err != nil {
		return result, err
	}
	defer func() { s.endOperation(err) }()
	if !updateOperation.TryLock() {
		return InstallResult{}, ErrUpdateBusy
	}
	defer updateOperation.Unlock()
	releaseLock, err := s.lockOperation()
	if err != nil {
		return InstallResult{}, err
	}
	defer releaseLock()
	if isDevVersion(s.currentVersion) {
		return InstallResult{}, ErrPackageVersion
	}
	match := archiveNamePattern.FindStringSubmatch(name)
	if len(match) != 5 {
		return InstallResult{}, ErrInvalidPackage
	}
	version := match[1]
	if platformKey(match[2], match[3]) != platformKey(runtime.GOOS, runtime.GOARCH) {
		return InstallResult{}, ErrPackagePlatform
	}
	if compareVersions(s.currentVersion, version) >= 0 {
		return InstallResult{}, ErrPackageVersion
	}
	wantExt := "tar.gz"
	if runtime.GOOS == "windows" {
		wantExt = "zip"
	}
	if match[4] != wantExt {
		return InstallResult{}, ErrInvalidPackage
	}
	if s.executablePath == "" {
		return InstallResult{}, errors.New("cannot locate the current executable")
	}
	updateDir := updateDataDir(filepath.Dir(s.executablePath))
	if err := os.MkdirAll(updateDir, 0o755); err != nil {
		return InstallResult{}, err
	}
	tempDir, err := os.MkdirTemp(updateDir, "local-")
	if err != nil {
		return InstallResult{}, err
	}
	defer os.RemoveAll(tempDir)
	archivePath := filepath.Join(tempDir, name)
	file, err := os.Create(archivePath)
	if err != nil {
		return InstallResult{}, err
	}
	size, copyErr := io.Copy(file, io.LimitReader(archive, MaxLocalArchiveBytes+1))
	closeErr := file.Close()
	if copyErr != nil {
		return InstallResult{}, copyErr
	}
	if closeErr != nil {
		return InstallResult{}, closeErr
	}
	if size > MaxLocalArchiveBytes {
		return InstallResult{}, ErrPackageTooLarge
	}
	if err := ctx.Err(); err != nil {
		return InstallResult{}, err
	}
	slog.InfoContext(ctx, "Preparing local update package", "asset", name, "version", version, "size", size)
	return s.stageArchive(ctx, archivePath, version, nil)
}

func (s *Service) downloadAsset(ctx context.Context, url, target string, expectedSize int64, digest string, progress func(InstallProgress)) error {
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
	var downloadErr error
	for attempt := 1; attempt <= 3; attempt++ {
		req, err := grab.NewRequest(target+".download", url)
		if err != nil {
			return err
		}
		req = req.WithContext(ctx)
		req.Size = expectedSize
		req.SetChecksum(sha256.New(), checksum, true)
		req.HTTPRequest.Header.Set("Accept", "application/octet-stream")
		req.HTTPRequest.Header.Set("User-Agent", "denova-updater")
		slog.InfoContext(ctx, "update_download_started", "asset", filepath.Base(target), "attempt", attempt)
		resp := client.Do(req)
		ticker := time.NewTicker(200 * time.Millisecond)
		for done := false; !done; {
			select {
			case <-ticker.C:
				reportInstallProgress(progress, downloadProgress(filepath.Base(target), target, resp, expectedSize))
			case <-resp.Done:
				done = true
			}
		}
		ticker.Stop()
		if downloadErr = resp.Err(); downloadErr == nil {
			if err := renameUpdatePath(target+".download", target); err != nil {
				return err
			}
			reportInstallProgress(progress, downloadProgress(filepath.Base(target), target, resp, expectedSize))
			return nil
		}
		if errors.Is(downloadErr, grab.ErrBadLength) {
			_ = os.Remove(target + ".download")
		}
		var netErr net.Error
		var status grab.StatusCodeError
		retryable := errors.Is(downloadErr, io.ErrUnexpectedEOF) || errors.Is(downloadErr, grab.ErrBadChecksum) || errors.Is(downloadErr, grab.ErrBadLength) || errors.As(downloadErr, &netErr) || (errors.As(downloadErr, &status) && (status == 429 || status >= 500))
		if !retryable || attempt == 3 || ctx.Err() != nil {
			break
		}
		slog.WarnContext(ctx, "update_download_retry", "attempt", attempt, "error", downloadErr)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		}
	}
	return fmt.Errorf("download update package: %w", downloadErr)
}

func downloadProgress(assetName, archivePath string, resp *grab.Response, expectedSize int64) InstallProgress {
	total, downloaded := max(resp.Size(), expectedSize), resp.BytesComplete()
	percent := resp.Progress() * 100
	if total > 0 && downloaded > 0 {
		percent = float64(downloaded) / float64(total) * 100
	}
	return InstallProgress{Phase: "downloading", AssetName: assetName, ArchivePath: archivePath, DownloadedBytes: downloaded, TotalBytes: total, Percent: min(100, max(0, percent))}
}

func (s *Service) stageArchive(ctx context.Context, archivePath, version string, progress func(InstallProgress)) (InstallResult, error) {
	extractDir, err := os.MkdirTemp(filepath.Dir(archivePath), "extract-")
	if err != nil {
		return InstallResult{}, err
	}
	defer os.RemoveAll(extractDir)
	assetName := filepath.Base(archivePath)
	reportInstallProgress(progress, InstallProgress{Phase: "extracting", AssetName: assetName, ArchivePath: archivePath, Percent: 100})
	if err := extractArchive(archivePath, extractDir); err != nil {
		return InstallResult{}, fmt.Errorf("%w: %v", ErrInvalidPackage, err)
	}
	if err := ctx.Err(); err != nil {
		return InstallResult{}, err
	}
	reportInstallProgress(progress, InstallProgress{Phase: "staging", AssetName: assetName, ArchivePath: archivePath, Percent: 100})
	result, err := s.stageUpdate(filepath.Join(extractDir, releasePackageRootName), version)
	if err == nil {
		reportInstallProgress(progress, InstallProgress{Phase: "staged", AssetName: assetName, ArchivePath: archivePath, Percent: 100})
	}
	return result, err
}

func (s *Service) stageUpdate(packageRoot, version string) (InstallResult, error) {
	if err := validateReleasePackage(packageRoot, filepath.Base(s.executablePath), updaterExecutableName()); err != nil {
		return InstallResult{}, fmt.Errorf("%w: %v", ErrInvalidPackage, err)
	}
	installDir := filepath.Dir(s.executablePath)
	updateDir := updateDataDir(installDir)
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
	manifest := ApplyManifest{
		ID: rand.Text(), State: PhaseStaged, PreviousVersion: s.currentVersion,
		SourceDir: stagedDir, InstallDir: installDir, BackupDir: backupDir,
		CurrentPID: os.Getpid(), TargetExecutable: s.executablePath,
		UpdaterExecutable: filepath.Join(stagedDir, updaterExecutableName()),
		RelaunchArgs:      relaunchArgs(os.Args, s.executablePath),
		Version:           version, LogPath: filepath.Join(stagedRoot, applyLogFileName),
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
		Staged: true, ApplyReady: true, RestartRequired: true,
		BackupPath: backupDir, StagedPath: stagedDir, ApplyLogPath: manifest.LogPath,
	}, nil
}

func reportInstallProgress(progress func(InstallProgress), event InstallProgress) {
	if progress != nil {
		progress(event)
	}
}

func safeUpdateName(version string) string {
	if name := strings.TrimSpace(version); name != "" {
		return strings.NewReplacer("/", "-", "\\", "-", ":", "-", " ", "-").Replace(name)
	}
	return "unknown"
}

func validateReleasePackage(packageRoot, exeName, updaterName string) error {
	for _, name := range []string{exeName, updaterName} {
		fi, err := os.Stat(filepath.Join(packageRoot, name))
		if err != nil {
			return fmt.Errorf("update package is missing executable %s: %w", name, err)
		}
		if fi.IsDir() {
			return fmt.Errorf("update executable is a directory: %s", name)
		}
	}
	if fi, err := os.Stat(filepath.Join(packageRoot, "skills")); err != nil {
		return fmt.Errorf("update package is missing directory skills: %w", err)
	} else if !fi.IsDir() {
		return fmt.Errorf("update package entry skills is not a directory")
	}
	if hostruntime.DiscoverForExecutable(filepath.Join(packageRoot, exeName)).Ripgrep == "" {
		return fmt.Errorf("update package is missing executable bundled ripgrep")
	}
	for _, name := range []string{"LICENSE-MIT", "UNLICENSE"} {
		info, err := os.Stat(filepath.Join(packageRoot, "licenses", "ripgrep", name))
		if err != nil {
			return fmt.Errorf("update package is missing ripgrep license %s: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("invalid ripgrep license in update package: %s", name)
		}
	}
	return nil
}

func extractArchive(archivePath, targetDir string) error {
	switch {
	case strings.HasSuffix(archivePath, ".zip"):
		return extractZip(archivePath, targetDir)
	case strings.HasSuffix(archivePath, ".tar.gz"):
		return extractTarGz(archivePath, targetDir)
	default:
		return fmt.Errorf("unsupported update archive format: %s", filepath.Base(archivePath))
	}
}

func extractZip(archivePath, targetDir string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("open zip update archive: %w", err)
	}
	defer reader.Close()
	var expanded uint64
	for _, f := range reader.File {
		if f.UncompressedSize64 > (2<<30)-expanded || len(reader.File) > 30000 || (!f.Mode().IsRegular() && !f.FileInfo().IsDir()) {
			return errors.New("update archive exceeds extraction limits or contains special files")
		}
		expanded += f.UncompressedSize64
		target, err := safeJoin(targetDir, f.Name)
		if err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		err = writeExtractedFile(target, rc, f.FileInfo().Mode())
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func extractTarGz(archivePath, targetDir string) error {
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
	reader := tar.NewReader(gz)
	var expanded int64
	for entries := 1; ; entries++ {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Size < 0 || header.Size > (2<<30)-expanded || entries > 30000 {
			return errors.New("update archive exceeds extraction limits")
		}
		expanded += header.Size
		target, err := safeJoin(targetDir, header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if err := writeExtractedFile(target, reader, header.FileInfo().Mode()); err != nil {
				return err
			}
		default:
			return errors.New("update archive contains special files")
		}
	}
}

func safeJoin(root, name string) (string, error) {
	if strings.Contains(name, `\`) || strings.Contains(name, ":") || strings.HasPrefix(name, "/") {
		return "", fmt.Errorf("update archive contains an invalid path: %s", name)
	}
	target := filepath.Join(root, filepath.Clean(name))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("update archive contains an invalid path: %s", name)
	}
	return target, nil
}

func writeExtractedFile(target string, reader io.Reader, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, reader)
	return err
}
