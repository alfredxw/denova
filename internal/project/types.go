// Package project owns Denova's user-level Project identity and storage layout.
// Project IDs remain stable across display-name changes and directory relinks.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"denova/internal/portablepath"
	workspacelayout "denova/internal/workspace"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	ContentDirectoryName       = "projects"
	AgentsProjectID            = "agents"
	storeDirectoryName         = "stores"
	legacyProjectStateDirName  = "project-state"
	agentsStoreDirName         = "Agents"
	defaultStoreDirName        = "Project"
	maxStoreDirectoryNameBytes = 128
)

var (
	ErrNotFound    = errors.New("project not found")
	ErrArchived    = errors.New("project is archived")
	ErrUnavailable = errors.New("project directory is unavailable")
)

type Type string

const (
	TypeBook    Type = "book"
	TypeGeneral Type = "general"
	TypeAgents  Type = "agents"
)

func (kind Type) Valid() bool {
	return kind == TypeBook || kind == TypeGeneral || kind == TypeAgents
}

type Status string

const (
	StatusAvailable Status = "available"
	StatusMissing   Status = "missing"
	StatusArchived  Status = "archived"
)

type SortMode string

const (
	SortRecent SortMode = "recent"
	SortManual SortMode = "manual"
)

type LocationKind string

const (
	LocationManaged  LocationKind = "managed"
	LocationExternal LocationKind = "external"
)

func (kind LocationKind) Valid() bool {
	return kind == LocationManaged || kind == LocationExternal
}

// ProjectLocation is the durable content locator: managed paths use slash-relative
// syntax beneath the Denova data root; external paths are preserved verbatim.
type ProjectLocation struct {
	Kind LocationKind `json:"kind"`
	Path string       `json:"path"`
}

// Record is the durable Project definition. WorkspacePath and Status are runtime
// projections cleared before registry persistence.
type Record struct {
	ID            string          `json:"id"`
	Type          Type            `json:"type"`
	Name          string          `json:"name"`
	StoreDirName  string          `json:"store_dir"`
	Location      ProjectLocation `json:"location"`
	WorkspacePath string          `json:"path,omitempty"`
	Status        Status          `json:"status,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	LastOpenedAt  time.Time       `json:"last_opened_at,omitempty"`
	ArchivedAt    *time.Time      `json:"archived_at,omitempty"`
}

func (record *Record) UnmarshalJSON(data []byte) error {
	type wireRecord Record
	decoded := struct {
		*wireRecord
		LegacyStateDirName string `json:"state_dir"`
	}{wireRecord: (*wireRecord)(record)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if record.StoreDirName == "" {
		record.StoreDirName = decoded.LegacyStateDirName
	}
	return nil
}

// CreateDirectoryRequest creates a new General Project.
type CreateDirectoryRequest struct {
	Name            string `json:"name"`
	ParentDirectory string `json:"parent_directory,omitempty"`
}

// Layout separates Project content from its Denova Project Store.
type Layout struct {
	ProjectID   string
	Type        Type
	ContentRoot string
	StoreRoot   string
}

func (l Layout) SessionsDir() string    { return filepath.Join(l.StoreRoot, "sessions") }
func (l Layout) ConfigPath() string     { return filepath.Join(l.StoreRoot, "config.toml") }
func (l Layout) ChangesDir() string     { return filepath.Join(l.StoreRoot, "changes") }
func (l Layout) ReviewsDir() string     { return filepath.Join(l.StoreRoot, "reviews") }
func (l Layout) RunsDir() string        { return filepath.Join(l.StoreRoot, "runs") }
func (l Layout) ArtifactsDir() string   { return filepath.Join(l.StoreRoot, "artifacts") }
func (l Layout) AutomationsDir() string { return filepath.Join(l.StoreRoot, "automations") }
func (l Layout) VersionRepositoryDir() string {
	return filepath.Join(l.StoreRoot, "versions", "repository")
}

// ValidateID validates a stable project identifier.
func ValidateID(id string) error {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return fmt.Errorf("invalid project ID")
	}
	for _, c := range id {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_') {
			return fmt.Errorf("invalid project ID %q", id)
		}
	}
	return nil
}

// DetectType classifies a newly added directory as Book or General.
func DetectType(dir string) (Type, error) {
	canonical, err := canonicalDirectory(dir, true)
	if err != nil {
		return "", err
	}
	if isBookWorkspace(canonical) {
		return TypeBook, nil
	}
	return TypeGeneral, nil
}

func isBookWorkspace(dir string) bool {
	for _, marker := range []string{"book.json", "ideas.md", "brainstorm.md", "chapters", "setting"} {
		if _, err := os.Stat(filepath.Join(dir, marker)); err == nil {
			return true
		}
	}
	for _, name := range []string{workspacelayout.DataDirName, workspacelayout.LegacyDataDirName} {
		d := filepath.Join(dir, name)
		if info, err := os.Stat(d); err == nil && info.IsDir() && !workspacelayout.IsUserDataRoot(d) {
			return true
		}
	}
	return false
}

// BookCreationParent places books under <denovaDir>/projects when denovaDir is selected.
func BookCreationParent(parentDir, denovaDir string) (string, error) {
	parent, err := filepath.Abs(parentDir)
	if err != nil {
		return "", err
	}
	if denovaDir = strings.TrimSpace(denovaDir); denovaDir != "" {
		if dataRoot, err := filepath.Abs(denovaDir); err == nil && parent == dataRoot {
			return filepath.Join(parent, ContentDirectoryName), nil
		}
	}
	return parent, nil
}

func normalizeManagedLocationPath(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.Contains(value, `\`) || path.IsAbs(value) {
		return "", fmt.Errorf("invalid managed Project location %q", value)
	}
	clean := path.Clean(value)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("managed Project location escapes the data directory: %q", value)
	}
	if clean != "." {
		if err := portablepath.Validate(clean); err != nil {
			return "", fmt.Errorf("managed Project location is not portable: %w", err)
		}
	}
	return clean, nil
}

func projectLocationKey(loc ProjectLocation) (string, error) {
	switch loc.Kind {
	case LocationManaged:
		managed, err := normalizeManagedLocationPath(loc.Path)
		if err != nil {
			return "", err
		}
		return string(LocationManaged) + "\x00" + storeDirNameKey(managed), nil
	case LocationExternal:
		if ext := strings.TrimSpace(loc.Path); ext != "" {
			return string(LocationExternal) + "\x00" + ext, nil
		}
		return "", fmt.Errorf("external Project location is required")
	default:
		return "", fmt.Errorf("invalid Project location kind %q", loc.Kind)
	}
}

func projectLocationBase(loc ProjectLocation) string {
	base := strings.TrimSpace(path.Base(strings.ReplaceAll(strings.TrimSpace(loc.Path), `\`, "/")))
	if base == "" || base == "." || base == "/" {
		return defaultStoreDirName
	}
	return base
}

func storeDirNameKey(name string) string { return norm.NFC.String(cases.Fold().String(name)) }

func storeDirNameBase(name string) string {
	var b strings.Builder
	pendingDash := false
	for _, r := range norm.NFC.String(strings.TrimSpace(name)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			if pendingDash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			pendingDash = false
		} else if b.Len() > 0 {
			pendingDash = true
		}
	}
	res := truncateStoreDirName(strings.Trim(b.String(), "-"), maxStoreDirectoryNameBytes)
	if res == "" {
		res = defaultStoreDirName
	}
	if portablepath.ValidateComponent(res) != nil {
		res = defaultStoreDirName + "-" + res
	}
	return res
}

func truncateStoreDirName(name string, maxBytes int) string {
	for len(name) > maxBytes {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return strings.TrimRight(name, "-")
}

func availableStoreDirName(name string, used map[string]bool) string {
	base := storeDirNameBase(name)
	if !used[storeDirNameKey(base)] {
		return base
	}
	for suffix := 2; ; suffix++ {
		tail := fmt.Sprintf("-%d", suffix)
		candidate := strings.TrimRight(truncateStoreDirName(base, maxStoreDirectoryNameBytes-len(tail)), "-") + tail
		if !used[storeDirNameKey(candidate)] {
			return candidate
		}
	}
}

func validateStoreDirName(name string) error {
	if name == "" || len(name) > maxStoreDirectoryNameBytes {
		return fmt.Errorf("invalid Project Store directory %q", name)
	}
	if isCanonicalASCIIStoreDirName(name) && portablepath.ValidateComponent(name) == nil {
		return nil
	}
	if storeDirNameBase(name) != name {
		return fmt.Errorf("invalid Project Store directory %q", name)
	}
	return nil
}

func isCanonicalASCIIStoreDirName(name string) bool {
	if name[0] == '-' || name[len(name)-1] == '-' {
		return false
	}
	prevDash := false
	for i := range len(name) {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			prevDash = false
		} else if c == '-' && !prevDash {
			prevDash = true
		} else {
			return false
		}
	}
	return true
}

func validateStoreDirNames(projects []Record) error {
	seen := make(map[string]string, len(projects))
	for _, r := range projects {
		if err := validateStoreDirName(r.StoreDirName); err != nil {
			return fmt.Errorf("project %s: %w", r.ID, err)
		}
		if r.Type == TypeAgents && r.StoreDirName != agentsStoreDirName {
			return fmt.Errorf("Agents project must use Store directory %q", agentsStoreDirName)
		}
		key := storeDirNameKey(r.StoreDirName)
		if existing := seen[key]; existing != "" {
			return fmt.Errorf("projects %s and %s share Store directory %q", existing, r.ID, r.StoreDirName)
		}
		seen[key] = r.ID
	}
	return nil
}
