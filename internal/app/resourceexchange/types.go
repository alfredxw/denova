// Package resourceexchange coordinates portable resource delivery. Domain
// libraries and the extension platform remain the owners of installed content.
package resourceexchange

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"denova/config"
	"denova/internal/app/resourcecatalog"
	"denova/internal/book/character"
	"denova/internal/platform"
	"denova/internal/project"
)

// Sentinel errors identify decisions the user can resolve without exposing host paths.
var (
	ErrCreatorInvalid       = errors.New("creator instructions must be valid non-empty UTF-8 text within the Project context limit")
	ErrLocalModified        = errors.New("local resource changed; explicit replacement required")
	ErrResourceOwned        = errors.New("resource belongs to another tracked installation")
	ErrSkillExists          = errors.New("Skill already exists; choose another name")
	ErrSourceChanged        = errors.New("source identity changed; stop tracking before adopting another source")
	ErrBundleOwned          = errors.New("extension belongs to a resource bundle; update that installation")
	ErrResourcesBusy        = errors.New("resources are in use by a running task")
	ErrReferenceChanged     = errors.New("referenced extension changed or is unavailable")
	ErrImportReviewRequired = errors.New("character card import requires duplicate review")
)

const (
	CatalogURL      = config.DefaultMarketRegistryURL
	maxCatalogBytes = 4 << 20
)

type Service struct {
	root     string
	registry *project.Registry
	catalog  *resourcecatalog.Service
	platform *platform.Manager
	mu       sync.Mutex
}

func New(root string, registry *project.Registry, catalog *resourcecatalog.Service, extensions *platform.Manager) *Service {
	return &Service{root: root, registry: registry, catalog: catalog, platform: extensions}
}

type Source struct {
	Kind     string `json:"kind"`
	URL      string `json:"url,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Path     string `json:"path,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Filename string `json:"filename,omitempty"`
}

type PackageInfo struct {
	ID            string                        `json:"id"`
	Name          string                        `json:"name"`
	Description   string                        `json:"description,omitempty"`
	Version       string                        `json:"version,omitempty"`
	Author        string                        `json:"author,omitempty"`
	MinVersion    string                        `json:"min_denova_version,omitempty"`
	Locale        string                        `json:"locale,omitempty"`
	Translations  map[string]PackageTranslation `json:"translations,omitempty"`
	Tags          []string                      `json:"tags,omitempty"`
	Cover         string                        `json:"cover,omitempty"`
	Usage         string                        `json:"usage,omitempty"`
	Compatibility string                        `json:"compatibility,omitempty"`
	UpdatedAt     string                        `json:"updated_at,omitempty"`
}

type PackageTranslation struct {
	Name          string `json:"name,omitempty"`
	Description   string `json:"description,omitempty"`
	Usage         string `json:"usage,omitempty"`
	Compatibility string `json:"compatibility,omitempty"`
}

type Resource struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"`
	Path     string   `json:"path"`
	Requires []string `json:"requires,omitempty"`
	Assets   []string `json:"assets,omitempty"`
}

type Manifest struct {
	Format        string               `json:"format"`
	SchemaVersion int                  `json:"schema_version"`
	Package       PackageInfo          `json:"package"`
	Resources     []Resource           `json:"resources"`
	GameDefaults  *PackageGameDefaults `json:"game_defaults,omitempty"`
}

type PackageGameDefaults struct {
	NarrativeStyleID   string                    `json:"narrative_style_id,omitempty"`
	ImagePresetID      string                    `json:"image_preset_id,omitempty"`
	PlanningTemplateID string                    `json:"planning_template_id,omitempty"`
	ActorStateID       string                    `json:"actor_state_id,omitempty"`
	RuleSystemID       string                    `json:"rule_system_id,omitempty"`
	EventPackageIDs    []string                  `json:"event_package_ids,omitempty"`
	DefaultBackground  *PackageDefaultBackground `json:"default_background,omitempty"`
}

type PackageDefaultBackground struct {
	ResourceID string `json:"resource_id"`
	ItemID     string `json:"item_id"`
	AssetPath  string `json:"asset_path"`
}

type PreviewResource struct {
	ItemCount int `json:"item_count,omitempty"`
	Resource
	Root        string              `json:"package_root"`
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Extension   *platform.Candidate `json:"extension,omitempty"`
	Digest      string              `json:"digest"`
}

type PackagePreview struct {
	ID           string               `json:"candidate_id"`
	Package      PackageInfo          `json:"package"`
	Format       string               `json:"format"`
	Resources    []PreviewResource    `json:"resources"`
	GameDefaults *PackageGameDefaults `json:"game_defaults,omitempty"`
}

type Preview struct {
	Character  *character.ImportResult `json:"character,omitempty"`
	ID         string                  `json:"preview_id"`
	Source     Source                  `json:"source"`
	ExpiresAt  time.Time               `json:"expires_at"`
	Candidates []PackagePreview        `json:"candidates"`
}

type LocalRef struct {
	Kind      string `json:"kind"`
	Scope     string `json:"scope"`
	ProjectID string `json:"project_id,omitempty"`
	ID        string `json:"id"`
}

type CollectionMember struct {
	ID              string `json:"id"`
	Digest          string `json:"digest"`
	SourceDigest    string `json:"source_digest,omitempty"`
	UpstreamRemoved bool   `json:"upstream_removed,omitempty"`
}

type Binding struct {
	AppliedRelease  string                      `json:"applied_release,omitempty"`
	Requires        []string                    `json:"requires,omitempty"`
	Members         map[string]CollectionMember `json:"members,omitempty"`
	UpstreamRemoved bool                        `json:"upstream_removed,omitempty"`
	ResourceID      string                      `json:"resource_id"`
	Local           LocalRef                    `json:"local"`
	Ownership       string                      `json:"ownership"`
	SourceDigest    string                      `json:"source_digest"`
	Baseline        map[string]string           `json:"baseline"`
}

type Installation struct {
	ReviewedSource   string                       `json:"reviewed_source,omitempty"`
	GameDefaults     *config.GameCreationDefaults `json:"game_defaults,omitempty"`
	PendingPreviewID string                       `json:"pending_preview_id,omitempty"`
	ID               string                       `json:"installation_id"`
	Package          PackageInfo                  `json:"package"`
	Source           Source                       `json:"source"`
	ProjectID        string                       `json:"project_id,omitempty"`
	Tracking         string                       `json:"tracking"`
	UpdateMode       string                       `json:"update_mode"`
	Bindings         []Binding                    `json:"bindings"`
	CreatedAt        time.Time                    `json:"created_at"`
	UpdatedAt        time.Time                    `json:"updated_at"`
	CheckedAt        time.Time                    `json:"checked_at,omitempty"`
	RemoteState      string                       `json:"remote_state,omitempty"`
	LocalState       string                       `json:"local_state,omitempty"`
}

type PlanRequest struct {
	SharedResources    string                       `json:"shared_resources,omitempty"`
	Resolutions        map[string]map[string]string `json:"resolutions,omitempty"`
	GameDefaultsFields []string                     `json:"game_defaults_fields,omitempty"`
	automatic          bool
	PreviewID          string              `json:"preview_id"`
	CandidateID        string              `json:"candidate_id"`
	Resources          []string            `json:"resources"`
	ProjectID          string              `json:"project_id,omitempty"`
	SkillScope         string              `json:"skill_scope,omitempty"`
	UpdateMode         string              `json:"update_mode,omitempty"`
	InstallationID     string              `json:"installation_id,omitempty"`
	Grants             map[string][]string `json:"grants,omitempty"`
	Names              map[string]string   `json:"names,omitempty"`
	ReplaceModified    bool                `json:"replace_modified,omitempty"`
	OverrideByDetail   bool                `json:"-"`
	ConfirmReview      *ConfirmReview      `json:"-"`
}

type ConfirmReview struct {
	Duplicates []ImportDuplicate `json:"duplicates"`
	Choices    map[string]string `json:"choices"`
}

type PlanItem struct {
	ResourceID string              `json:"resource_id"`
	Name       string              `json:"name"`
	Local      LocalRef            `json:"local"`
	Action     string              `json:"action"`
	Extension  *platform.Candidate `json:"extension,omitempty"`
	Grants     []string            `json:"grants,omitempty"`
}

type UpdateItem struct {
	ResourceID string `json:"resource_id"`
	MemberID   string `json:"member_id,omitempty"`
	Name       string `json:"name"`
	State      string `json:"state"`
	Conflict   bool   `json:"conflict,omitempty"`
	Resolution string `json:"resolution,omitempty"`
	Missing    bool   `json:"missing,omitempty"`
}

type ImportDuplicate struct {
	Name            string `json:"name"`
	ExistingPreview string `json:"existing_preview"`
	IncomingPreview string `json:"incoming_preview"`
	Suggested       string `json:"suggested"`
	ExistingID      string `json:"existing_id"`
	ExistingVersion string `json:"existing_version"`
}

type Plan struct {
	Updates                 []UpdateItem                 `json:"updates,omitempty"`
	SkillGuards             []Binding                    `json:"skill_guards,omitempty"`
	GameDefaultsBefore      *config.GameCreationDefaults `json:"game_defaults_before,omitempty"`
	GameDefaultsApplied     *config.GameCreationDefaults `json:"game_defaults_applied,omitempty"`
	BackupID                string                       `json:"backup_id,omitempty"`
	ID                      string                       `json:"plan_id"`
	PreviewID               string                       `json:"preview_id"`
	CandidateID             string                       `json:"candidate_id"`
	ExpiresAt               time.Time                    `json:"expires_at"`
	Installation            Installation                 `json:"installation"`
	Items                   []PlanItem                   `json:"items"`
	PlatformState           string                       `json:"platform_state,omitempty"`
	Changes                 []fileChange                 `json:"changes,omitempty"`
	ImportOverrides         []string                     `json:"import_overrides,omitempty"`
	ImportSkipped           []string                     `json:"import_skipped,omitempty"`
	ImportDuplicates        []ImportDuplicate            `json:"import_duplicates,omitempty"`
	ImportChanged           []string                     `json:"import_changed,omitempty"`
	ImportUnreviewed        []string                     `json:"import_unreviewed,omitempty"`
	GameDefaultsUnavailable []string                     `json:"game_defaults_unavailable,omitempty"`
}

// PublicPlan excludes staged bytes and filesystem locations from API responses.
func (p Plan) PublicPlan() Plan { p.Changes = nil; p.SkillGuards = nil; return p }

// NeedsImportReview reports whether a character card plan is awaiting review.
func (p Plan) NeedsImportReview() bool {
	return len(p.ImportDuplicates) > 0 || len(p.ImportChanged) > 0 || len(p.ImportUnreviewed) > 0
}

type ExportResource struct {
	ItemCount   int      `json:"item_count,omitempty"`
	Local       LocalRef `json:"local"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
}

type ExportRequest struct {
	InstallationID string      `json:"installation_id,omitempty"`
	Package        PackageInfo `json:"package"`
	Resources      []LocalRef  `json:"resources"`
	Native         bool        `json:"native,omitempty"`
}

type ExportDefinition struct {
	ExportRequest
	Revision string `json:"revision,omitempty"`
}

type ExportPlan struct {
	ID        string      `json:"export_id"`
	Package   PackageInfo `json:"package"`
	Resources []Resource  `json:"resources"`
	Files     int         `json:"files"`
	Bytes     int         `json:"bytes"`
	ExpiresAt time.Time   `json:"expires_at"`
}

type Backup struct {
	ID        string    `json:"backup_id"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	Files     int       `json:"files"`
}

type PreviewFile struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}

type CollectionPreviewItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"brief_description,omitempty"`
}

type ResourceFiles struct {
	Items     []CollectionPreviewItem `json:"items,omitempty"`
	Files     []PreviewFile           `json:"files"`
	Path      string                  `json:"path,omitempty"`
	Content   string                  `json:"content,omitempty"`
	Truncated bool                    `json:"truncated"`
	Binary    bool                    `json:"binary"`
}

type MarketEntry struct {
	ID            string            `json:"id"`
	Name          map[string]string `json:"name"`
	Description   map[string]string `json:"description"`
	Author        string            `json:"author"`
	Format        string            `json:"format"`
	Kinds         []string          `json:"kinds"`
	Tags          []string          `json:"tags"`
	Source        Source            `json:"source"`
	UpdatedAt     string            `json:"updated_at"`
	Featured      bool              `json:"featured,omitempty"`
	Discovery     string            `json:"discovery,omitempty"`
	Cover         string            `json:"cover,omitempty"`
	Compatibility map[string]string `json:"compatibility,omitempty"`
	Usage         map[string]string `json:"usage,omitempty"`
}

type Catalog struct {
	SchemaVersion int           `json:"schema_version"`
	Entries       []MarketEntry `json:"entries"`
}

type MarketSnapshot struct {
	Catalog
	RegistryURL string    `json:"registry_url"`
	FetchedAt   time.Time `json:"fetched_at"`
	Stale       bool      `json:"stale"`
	ErrorKey    string    `json:"error_key,omitempty"`
}

type Market struct {
	path   string
	mu     sync.Mutex
	client *http.Client
}
