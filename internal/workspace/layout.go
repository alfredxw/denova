package workspace

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

const (
	DataDirName       = ".denova"
	LegacyDataDirName = ".nova"
)

// IsUserDataRoot identifies a user-level Denova data directory by its registry file.
func IsUserDataRoot(directory string) bool {
	for _, name := range []string{"projects.json", "books.json"} {
		if info, err := os.Stat(filepath.Join(directory, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

// DirName returns the active workspace-private directory name (.denova or legacy .nova).
func DirName(workspace string) string { return dirNameFor(workspace) }

func Dir(workspace string) string { return filepath.Join(workspace, DirName(workspace)) }

func Path(workspace string, elem ...string) string {
	return filepath.Join(append([]string{filepath.Join(workspace, dirNameFor(workspace, elem...))}, elem...)...)
}

func Rel(workspace string, elem ...string) string {
	return filepath.ToSlash(filepath.Join(append([]string{dirNameFor(workspace, elem...)}, elem...)...))
}

func CurrentRel(elem ...string) string {
	return filepath.ToSlash(filepath.Join(append([]string{DataDirName}, elem...)...))
}

func LegacyRel(elem ...string) string {
	return filepath.ToSlash(filepath.Join(append([]string{LegacyDataDirName}, elem...)...))
}

func dirNameFor(workspace string, elem ...string) string {
	if workspace = strings.TrimSpace(workspace); workspace == "" {
		return DataDirName
	}
	cur, leg := filepath.Join(workspace, DataDirName), filepath.Join(workspace, LegacyDataDirName)
	curExists, legExists := isDir(cur), isDir(leg)
	if curExists && legExists {
		if len(elem) > 0 && preferLegacyTarget(cur, leg, elem...) {
			return LegacyDataDirName
		}
		if hasWorkspaceData(leg, true) && !hasWorkspaceData(cur, true) {
			return LegacyDataDirName
		}
		return DataDirName
	}
	if !curExists && legExists {
		return LegacyDataDirName
	}
	return DataDirName
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func preferLegacyTarget(curDir, legDir string, elem ...string) bool {
	legTarget := filepath.Join(append([]string{legDir}, elem...)...)
	legInfo, err := os.Stat(legTarget)
	if err != nil {
		return false
	}
	curTarget := filepath.Join(append([]string{curDir}, elem...)...)
	curInfo, err := os.Stat(curTarget)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	return hasWorkspaceDataWithInfo(legTarget, legInfo, false) && !hasWorkspaceDataWithInfo(curTarget, curInfo, false)
}

func hasWorkspaceData(p string, ignoreEphemeral bool) bool {
	info, err := os.Stat(p)
	return err == nil && hasWorkspaceDataWithInfo(p, info, ignoreEphemeral)
}

func hasWorkspaceDataWithInfo(root string, info os.FileInfo, ignoreEphemeral bool) bool {
	if !info.IsDir() {
		return fileHasWorkspaceData(root, info)
	}
	found := false
	_ = filepath.WalkDir(root, func(child string, entry os.DirEntry, err error) error {
		if err != nil || found || child == root {
			return nil
		}
		if entry.IsDir() {
			if ignoreEphemeral {
				if rel, relErr := filepath.Rel(root, child); relErr == nil {
					if s := filepath.ToSlash(rel); s == "runs" || s == "checkpoints" {
						return filepath.SkipDir
					}
				}
			}
			return nil
		}
		if fi, err := entry.Info(); err == nil && fileHasWorkspaceData(child, fi) {
			found = true
		}
		return nil
	})
	return found
}

func fileHasWorkspaceData(p string, info os.FileInfo) bool {
	if info.Size() == 0 || filepath.Base(p) == ".DS_Store" {
		return false
	}
	return !isEmptyLoreItemsFile(p, info.Size())
}

func isEmptyLoreItemsFile(p string, size int64) bool {
	if filepath.Base(p) != "items.json" || filepath.Base(filepath.Dir(p)) != "lore" || size > 256*1024 {
		return false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	if strings.TrimSpace(string(data)) == "" {
		return true
	}
	var col struct {
		Items json.RawMessage `json:"items"`
	}
	raw := json.RawMessage(data)
	if json.Unmarshal(data, &col) == nil && col.Items != nil {
		if s := strings.TrimSpace(string(col.Items)); s == "" || s == "null" {
			return true
		}
		raw = col.Items
	}
	var items []json.RawMessage
	return json.Unmarshal(raw, &items) == nil && len(items) == 0
}
