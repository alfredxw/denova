package workspace

import (
	"cmp"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"denova/internal/localfs"
)

const (
	DataDirName       = ".denova"
	LegacyDataDirName = ".nova"
)

// RootWriteOptions configures WriteRootFileAtomic permissions and overwrite policy.
type RootWriteOptions struct {
	Mode      os.FileMode
	ForceMode bool
	Exclusive bool
}

// IsUserDataRoot identifies a user-level Denova data directory by its registry file.
func IsUserDataRoot(directory string) bool {
	for _, name := range []string{"projects.json", "books.json"} {
		if info, err := os.Stat(filepath.Join(directory, name)); err == nil && !info.IsDir() {
			return true
		}
	}
	return false
}

func Dir(workspace string) string      { return filepath.Join(workspace, dirNameFor(workspace)) }
func CurrentRel(elem ...string) string { return relWithPrefix(DataDirName, elem...) }
func LegacyRel(elem ...string) string  { return relWithPrefix(LegacyDataDirName, elem...) }
func relWithPrefix(p string, e ...string) string {
	return filepath.ToSlash(filepath.Join(append([]string{p}, e...)...))
}

func Path(workspace string, elem ...string) string {
	return filepath.Join(append([]string{filepath.Join(workspace, dirNameFor(workspace, elem...))}, elem...)...)
}

// CanonicalPath returns a cleaned absolute path with any existing ancestor symlinks resolved.
func CanonicalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved), nil
	}
	var suffix []string
	for curr := abs; ; {
		parent := filepath.Dir(curr)
		if parent == curr {
			return abs, nil
		}
		suffix, curr = append(suffix, filepath.Base(curr)), parent
		if resolved, err := filepath.EvalSymlinks(curr); err == nil {
			slices.Reverse(suffix)
			return filepath.Clean(filepath.Join(append([]string{resolved}, suffix...)...)), nil
		}
	}
}

// WriteRootFileAtomic writes data to slash-relative rel under root via a synced sibling temp file.
func WriteRootFileAtomic(ctx context.Context, root *os.Root, rel string, data []byte, opts RootWriteOptions) error {
	parent := cmp.Or(path.Dir(rel), ".")
	tmpOS, targetOS := filepath.FromSlash(path.Join(parent, ".denova-"+cryptorand.Text()+".tmp")), filepath.FromSlash(rel)
	mode := cmp.Or(opts.Mode.Perm(), os.FileMode(0o600))
	f, err := root.OpenFile(tmpOS, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	removeTmp := true
	defer func() {
		_ = f.Close()
		if removeTmp {
			_ = root.Remove(tmpOS)
		}
	}()
	if opts.ForceMode {
		if err := f.Chmod(mode); err != nil {
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if opts.Exclusive {
		if _, err := root.Lstat(targetOS); err == nil {
			return os.ErrExist
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := root.Rename(tmpOS, targetOS); err != nil {
		return err
	}
	removeTmp = false
	return localfs.SyncRootDirectory(root, parent)
}

func dirNameFor(workspace string, elem ...string) string {
	if workspace = strings.TrimSpace(workspace); workspace == "" {
		return DataDirName
	}
	cur, leg := filepath.Join(workspace, DataDirName), filepath.Join(workspace, LegacyDataDirName)
	curInfo, curErr := os.Stat(cur)
	legInfo, legErr := os.Stat(leg)
	curOK, legOK := curErr == nil && curInfo.IsDir(), legErr == nil && legInfo.IsDir()
	if curOK && legOK {
		if (len(elem) > 0 && preferLegacyTarget(cur, leg, elem...)) || (hasWorkspaceData(leg, true) && !hasWorkspaceData(cur, true)) {
			return LegacyDataDirName
		}
		return DataDirName
	}
	if !curOK && legOK {
		return LegacyDataDirName
	}
	return DataDirName
}

func preferLegacyTarget(curDir, legDir string, elem ...string) bool {
	legTarget, curTarget := filepath.Join(append([]string{legDir}, elem...)...), filepath.Join(append([]string{curDir}, elem...)...)
	if _, err := os.Stat(legTarget); err != nil {
		return false
	}
	if _, err := os.Stat(curTarget); os.IsNotExist(err) {
		return true
	} else if err != nil {
		return false
	}
	return hasWorkspaceData(legTarget, false) && !hasWorkspaceData(curTarget, false)
}

func hasWorkspaceData(root string, ignoreEphemeral bool) bool {
	info, err := os.Stat(root)
	if err != nil {
		return false
	}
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
				if rel, err := filepath.Rel(root, child); err == nil && (filepath.ToSlash(rel) == "runs" || filepath.ToSlash(rel) == "checkpoints") {
					return filepath.SkipDir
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
	if filepath.Base(p) != "items.json" || filepath.Base(filepath.Dir(p)) != "lore" || info.Size() > 256*1024 {
		return true
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return true
	}
	var col struct {
		Items json.RawMessage `json:"items"`
	}
	if json.Unmarshal(data, &col) == nil && col.Items != nil {
		data = col.Items
	}
	s := strings.TrimSpace(string(data))
	var items []json.RawMessage
	return !(s == "" || s == "null" || (json.Unmarshal(data, &items) == nil && len(items) == 0))
}
