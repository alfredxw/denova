// Package portablepath defines the filename subset Denova may create inside a
// movable data directory. The rules intentionally use the strictest common
// behavior of Windows, WSL, Linux, and macOS.
package portablepath

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	MaxComponentBytes    = 240
	MaxRelativePathBytes = 2048
)

var fold = cases.Fold()

// NormalizeComponent prepares a user-visible name for a newly created path.
// Existing durable paths are validated, never silently normalized.
func NormalizeComponent(value string) (string, error) {
	value = norm.NFC.String(strings.TrimSpace(value))
	return value, ValidateComponent(value)
}

func isASCII(value string) bool {
	for i := range len(value) {
		if value[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func equalFoldComponent(entryName, component, foldedComponent string, componentASCII bool) bool {
	if entryName == component {
		return true
	}
	if componentASCII && isASCII(entryName) {
		return strings.EqualFold(entryName, component)
	}
	return FoldKey(entryName) == foldedComponent
}

func Validate(relative string) error {
	if relative == "" || relative == "." || len(relative) > MaxRelativePathBytes ||
		strings.Contains(relative, `\`) || !fs.ValidPath(relative) {
		return fmt.Errorf("path is not a portable slash-relative path: %q", relative)
	}
	ascii := isASCII(relative)
	if !ascii {
		if !utf8.ValidString(relative) {
			return fmt.Errorf("path is not a portable slash-relative path: %q", relative)
		}
		if norm.NFC.String(relative) != relative {
			return fmt.Errorf("path is not Unicode NFC normalized: %q", relative)
		}
	}
	for component := range strings.SplitSeq(relative, "/") {
		if err := validateComponent(component, ascii); err != nil {
			return fmt.Errorf("path component %q: %w", component, err)
		}
	}
	return nil
}

func ValidateComponent(component string) error {
	return validateComponent(component, isASCII(component))
}

func validateComponent(component string, ascii bool) error {
	if component == "" || component == "." || component == ".." {
		return fmt.Errorf("filename is empty, invalid UTF-8, or reserved")
	}
	if len(component) > MaxComponentBytes {
		return fmt.Errorf("filename exceeds %d bytes", MaxComponentBytes)
	}
	if !ascii {
		if !utf8.ValidString(component) {
			return fmt.Errorf("filename is empty, invalid UTF-8, or reserved")
		}
		if norm.NFC.String(component) != component {
			return fmt.Errorf("filename is not Unicode NFC normalized")
		}
	}
	if strings.ContainsAny(component, `<>:"/\|?*`) {
		return fmt.Errorf("filename contains a cross-platform reserved character")
	}
	for _, char := range component {
		if char == 0 || unicode.IsControl(char) {
			return fmt.Errorf("filename contains a control character")
		}
	}
	if strings.HasSuffix(component, " ") || strings.HasSuffix(component, ".") {
		return fmt.Errorf("filename ends with a space or period")
	}
	base, _, _ := strings.Cut(component, ".")
	if isWindowsDeviceName(base) {
		return fmt.Errorf("filename uses the reserved device name %q", base)
	}
	return nil
}

func FoldKey(component string) string {
	if isASCII(component) {
		return strings.ToLower(component)
	}
	return fold.String(norm.NFC.String(component))
}

func readDirUnsorted(directory string) ([]fs.DirEntry, error) {
	file, err := os.Open(directory)
	if err != nil {
		return nil, err
	}
	entries, readErr := file.ReadDir(-1)
	if closeErr := file.Close(); readErr == nil && closeErr != nil {
		return nil, closeErr
	}
	return entries, readErr
}

// CheckDirectory checks one root without enumerating its contents.
func CheckDirectory(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("portable tree root must be a regular directory: %s", root)
	}
	return nil
}

// CheckNoCollision checks only the requested path and its siblings. Parents
// must be ordinary directories. Callers may rename or remove a symlink leaf
// itself without following it; reads and writes use CheckPath instead.
func CheckNoCollision(root, relative string) error {
	if err := Validate(relative); err != nil {
		return err
	}
	if err := CheckDirectory(root); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	_, err := checkRelative(filepath.Clean(root), relative, nil)
	return err
}

// PathChecker validates multiple relative paths under the same root while
// caching visited directory listings for the lifetime of a single operation.
type PathChecker struct {
	cleanRoot   string
	rootChecked bool
	rootMissing bool
	dirCache    map[string][]fs.DirEntry
}

// NewPathChecker creates a reusable validator bound to root.
func NewPathChecker(root string) *PathChecker {
	return &PathChecker{cleanRoot: filepath.Clean(root), dirCache: make(map[string][]fs.DirEntry, 16)}
}

// SeedDir populates the checker's directory listing cache when the caller has
// already read the directory, avoiding a redundant ReadDir during child checks.
func (c *PathChecker) SeedDir(relative string, entries []fs.DirEntry) {
	if c == nil || c.dirCache == nil {
		return
	}
	dir := c.cleanRoot
	if relative != "" {
		dir = filepath.Join(c.cleanRoot, filepath.FromSlash(relative))
	}
	if _, exists := c.dirCache[dir]; !exists {
		c.dirCache[dir] = entries
	}
}

// CheckPath validates relative under the checker's root using cached directory listings.
func (c *PathChecker) CheckPath(relative string) error {
	if c == nil {
		return nil
	}
	if err := Validate(relative); err != nil {
		return err
	}
	if !c.rootChecked {
		c.rootChecked = true
		if err := CheckDirectory(c.cleanRoot); err != nil {
			if os.IsNotExist(err) {
				c.rootMissing = true
				return nil
			}
			return err
		}
	}
	if c.rootMissing {
		return nil
	}
	leaf, err := checkRelative(c.cleanRoot, relative, c.dirCache)
	if err != nil {
		return err
	}
	if leaf == nil {
		return nil
	}
	if modeType := leaf.Type(); modeType&os.ModeSymlink != 0 || (!modeType.IsDir() && !modeType.IsRegular()) {
		return fmt.Errorf("portable path contains a symbolic link or special file: %s", relative)
	}
	return nil
}

func CheckPath(root, relative string) error { return CheckPaths(root, relative) }

// CheckPaths validates one or more sibling or nested relative paths under root,
// reading each visited directory at most once during the call.
func CheckPaths(root string, relatives ...string) error {
	if len(relatives) == 0 {
		return nil
	}
	for _, relative := range relatives {
		if err := Validate(relative); err != nil {
			return err
		}
	}
	if err := CheckDirectory(root); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	cleanRoot := filepath.Clean(root)
	var dirCache map[string][]fs.DirEntry
	if len(relatives) > 1 {
		dirCache = make(map[string][]fs.DirEntry, len(relatives))
	}
	for _, relative := range relatives {
		leaf, err := checkRelative(cleanRoot, relative, dirCache)
		if err != nil {
			return err
		}
		if leaf == nil {
			continue
		}
		if modeType := leaf.Type(); modeType&os.ModeSymlink != 0 || (!modeType.IsDir() && !modeType.IsRegular()) {
			return fmt.Errorf("portable path contains a symbolic link or special file: %s", relative)
		}
	}
	return nil
}

func checkRelative(cleanRoot, relative string, dirCache map[string][]fs.DirEntry) (fs.DirEntry, error) {
	current := cleanRoot
	var leaf fs.DirEntry
	components := strings.Split(relative, "/")
	for i, component := range components {
		isLeaf := i == len(components)-1
		entries, ok := dirCache[current]
		if !ok {
			var err error
			entries, err = readDirUnsorted(current)
			if os.IsNotExist(err) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			if dirCache != nil {
				dirCache[current] = entries
			}
		}
		componentASCII, foldedKey := isASCII(component), ""
		if !componentASCII {
			foldedKey = FoldKey(component)
		}
		var matched string
		var matchedEntry fs.DirEntry
		for _, entry := range entries {
			name := entry.Name()
			if (!componentASCII || !isASCII(name)) && foldedKey == "" {
				foldedKey = FoldKey(component)
			}
			if !equalFoldComponent(name, component, foldedKey, componentASCII) {
				continue
			}
			if matched != "" && matched != name {
				return nil, fmt.Errorf("portable filename collision between %q and %q", matched, name)
			}
			matched, matchedEntry = name, entry
			if !isLeaf && !entry.IsDir() {
				return nil, fmt.Errorf("portable path parent is not a directory: %s", filepath.Join(current, name))
			}
		}
		if matched == "" {
			return nil, nil
		}
		if matched != component {
			return nil, fmt.Errorf("portable filename collision between %q and %q", matched, component)
		}
		if isLeaf {
			leaf = matchedEntry
		}
		current = filepath.Join(current, component)
	}
	return leaf, nil
}

// PreflightTree validates an existing movable tree without changing it.
func PreflightTree(root string) error {
	if err := CheckDirectory(root); err != nil {
		return err
	}
	return preflightDirectory(root, "")
}

func preflightDirectory(current, relative string) error {
	entries, err := os.ReadDir(current)
	if err != nil {
		return err
	}
	seen := make(map[string]string, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(current, name)
		if err := ValidateComponent(name); err != nil {
			return fmt.Errorf("portable preflight %s: %w", full, err)
		}
		key := FoldKey(name)
		if previous := seen[key]; previous != "" && previous != name {
			return fmt.Errorf("portable preflight filename collision in %s: %q and %q", current, previous, name)
		}
		seen[key] = name
		relativePath := name
		if relative != "" {
			relativePath = relative + "/" + name
		}
		if len(relativePath) > MaxRelativePathBytes {
			return fmt.Errorf("portable preflight %s: path exceeds %d bytes", full, MaxRelativePathBytes)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("portable preflight rejects symbolic links: %s", full)
		}
		if entry.IsDir() {
			if err := preflightDirectory(full, relativePath); err != nil {
				return err
			}
			continue
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("portable preflight rejects non-regular entries: %s", full)
		}
	}
	return nil
}

func isWindowsDeviceName(base string) bool {
	switch strings.ToUpper(base) {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"COM¹", "COM²", "COM³", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9",
		"LPT¹", "LPT²", "LPT³":
		return true
	default:
		return false
	}
}
