package update

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"denova/internal/localfs"
)

const (
	updateDataDirName      = ".denova-updates"
	releasePackageRootName = "denova"
	manifestFileName       = "manifest.json"
	pendingManifestRefName = "pending-manifest.json"
	applyLogFileName       = "apply.log"
)

// ApplyManifest is the updater contract written by Denova and consumed by
// denova-updater. Only transaction data is persisted; runtime paths are derived
// from the manifest's location, so the whole installation remains portable.
type ApplyManifest struct {
	ID                string   `json:"id,omitempty"`
	State             Phase    `json:"state,omitempty"`
	Error             string   `json:"error,omitempty"`
	PreviousVersion   string   `json:"previous_version,omitempty"`
	OriginalEntries   []string `json:"original_entries,omitempty"`
	ExecutableName    string   `json:"executable_name"`
	SourceDir         string   `json:"-"`
	InstallDir        string   `json:"-"`
	BackupDir         string   `json:"-"`
	CurrentPID        int      `json:"current_pid"`
	TargetExecutable  string   `json:"-"`
	UpdaterExecutable string   `json:"-"`
	RelaunchArgs      []string `json:"relaunch_args"`
	Version           string   `json:"version"`
	LogPath           string   `json:"-"`
}

type pendingManifestRef struct {
	ManifestPath string `json:"manifest_path"`
}

func updaterExecutableName() string {
	if runtime.GOOS == "windows" {
		return "denova-updater.exe"
	}
	return "denova-updater"
}

func relaunchArgs(args []string, executable string) []string {
	next := []string{executable}
	for _, arg := range args[min(1, len(args)):] {
		if arg == "--no-open" || arg == "-no-open" || strings.HasPrefix(arg, "--no-open=") || strings.HasPrefix(arg, "-no-open=") {
			continue
		}
		next = append(next, arg)
	}
	return append(next, "--no-open")
}

func installUpdaterTarget(installDir, stagedUpdater string) string {
	return filepath.Join(installDir, filepath.Base(stagedUpdater))
}

func updateDataDir(installDir string) string { return filepath.Join(installDir, updateDataDirName) }

func writeManifest(path string, manifest ApplyManifest) error {
	manifest.ExecutableName = filepath.Base(manifest.TargetExecutable)
	if len(manifest.RelaunchArgs) > 0 {
		manifest.RelaunchArgs = append([]string{manifest.ExecutableName}, manifest.RelaunchArgs[1:]...)
	}
	if err := writeJSONFile(path, manifest, 0o644); err != nil {
		return fmt.Errorf("write update manifest: %w", err)
	}
	return nil
}

func readManifest(path string) (ApplyManifest, error) {
	var m ApplyManifest
	if err := readJSONFile(path, &m); err != nil {
		return ApplyManifest{}, fmt.Errorf("read update manifest: %w", err)
	}
	if m.State == "" {
		// v0.5.1 invokes the new staged helper with its old absolute-path record.
		if m.ExecutableName == "" {
			var legacy struct {
				TargetExecutable string `json:"target_executable"`
			}
			if err := readJSONFile(path, &legacy); err != nil {
				return ApplyManifest{}, err
			}
			m.ExecutableName = filepath.Base(legacy.TargetExecutable)
		}
		m.State, m.PreviousVersion = PhaseStaged, "0.5.1"
	}
	if m.ID == "" {
		m.ID = rand.Text()
	}
	switch m.State {
	case PhaseStaged, PhaseWaiting, PhaseBackingUp, PhaseApplying, PhaseStarting, PhaseRollingBack, PhaseSucceeded, PhaseFailed:
	default:
		return ApplyManifest{}, fmt.Errorf("unsupported update state %q", m.State)
	}
	if !filepath.IsLocal(m.ExecutableName) || filepath.Base(m.ExecutableName) != m.ExecutableName || m.ExecutableName == "." {
		return ApplyManifest{}, fmt.Errorf("invalid update executable name %q", m.ExecutableName)
	}
	root := filepath.Dir(path)
	if filepath.Base(filepath.Dir(root)) != updateDataDirName || !strings.HasPrefix(filepath.Base(root), "pending-") {
		return ApplyManifest{}, fmt.Errorf("manifest is outside an update transaction: %s", path)
	}
	m.InstallDir = filepath.Dir(filepath.Dir(root))
	m.SourceDir = filepath.Join(root, releasePackageRootName)
	m.BackupDir = filepath.Join(root, "backup")
	m.TargetExecutable = filepath.Join(m.InstallDir, m.ExecutableName)
	m.UpdaterExecutable = filepath.Join(m.SourceDir, updaterExecutableName())
	m.LogPath = filepath.Join(root, applyLogFileName)
	if len(m.RelaunchArgs) > 0 {
		m.RelaunchArgs[0] = m.TargetExecutable
	}
	return m, nil
}

func writePendingManifestRef(updateDir, manifestPath string) error {
	rel, err := filepath.Rel(updateDir, manifestPath)
	if err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("manifest is outside update directory: %s", manifestPath)
	}
	if err := writeJSONFile(filepath.Join(updateDir, pendingManifestRefName), pendingManifestRef{ManifestPath: filepath.ToSlash(rel)}, 0o644); err != nil {
		return fmt.Errorf("record pending update: %w", err)
	}
	return nil
}

func readPendingManifestRef(updateDir string) (string, error) {
	var ref pendingManifestRef
	if err := readJSONFile(filepath.Join(updateDir, pendingManifestRefName), &ref); err != nil {
		return "", fmt.Errorf("read pending update: %w", err)
	}
	if filepath.IsAbs(ref.ManifestPath) {
		ref.ManifestPath = filepath.Join(filepath.Base(filepath.Dir(ref.ManifestPath)), manifestFileName)
	}
	dir := filepath.Dir(ref.ManifestPath)
	if !filepath.IsLocal(ref.ManifestPath) || filepath.Base(ref.ManifestPath) != manifestFileName || !strings.HasPrefix(dir, "pending-") || filepath.Base(dir) != dir {
		return "", fmt.Errorf("invalid pending update reference %q", ref.ManifestPath)
	}
	return filepath.Join(updateDir, ref.ManifestPath), nil
}

func writeFileAtomic(target string, mode os.FileMode, write func(*os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(target), ".update-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if err := out.Chmod(mode); err != nil {
		return err
	}
	if err := write(out); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := renameUpdatePath(out.Name(), target); err != nil {
		return err
	}
	return localfs.SyncDirectory(filepath.Dir(target))
}

func writeJSONFile(path string, value any, mode os.FileMode) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, mode, func(out *os.File) error {
		_, err := out.Write(append(data, '\n'))
		return err
	})
}

func readJSONFile(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func copyFile(source, target string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeFileAtomic(target, mode, func(out *os.File) error {
		_, err := io.Copy(out, in)
		return err
	})
}

func copyDir(source, target string) error {
	return filepath.WalkDir(source, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(target, rel)
		if d.IsDir() {
			return os.MkdirAll(dest, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported update entry: %s", path)
		}
		return copyFile(path, dest, info.Mode().Perm())
	})
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
