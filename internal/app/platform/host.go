// Package platform adapts native application services to the extension platform.
// It owns public projections and protocol translation, not App lifecycle locks,
// runtime selection, or the native Story execution and commit pipeline.
package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/agents/modelio"
	agentrun "denova/internal/agents/run"
	"denova/internal/app/projectfiles"
	appsettings "denova/internal/app/settings"
	apptask "denova/internal/app/task"
	booklore "denova/internal/book/lore"
	imagegen "denova/internal/image/generation"
	"denova/internal/interactive"
	"denova/internal/platform"
	"denova/internal/portablepath"
	"denova/internal/project"
	"denova/internal/revisionfile"
	agentmodel "github.com/alfredxw/denova/agent/model"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

type (
	// Lease pins a foreground workspace until Release. ProjectLease additionally
	// pins an immutable Project layout and may address a background Project.
	Lease interface {
		Context() context.Context
		Release()
	}
	ProjectLease interface {
		Lease
		Layout() project.Layout
	}
	// ResourceHost supplies native configuration and leased access. Config
	// snapshots must be detached from mutable App state; credentials stay in-process.
	ResourceHost interface {
		AcquireProject(context.Context, string) (ProjectLease, error)
		WithLoreStore(context.Context, string, func(*booklore.Store) error) (string, error)
		ImageConfigSnapshot() config.Config
		ProjectFiles() *projectfiles.Service
	}
	// StoryActivity pairs the observed runtime with its matching live task.
	StoryActivity struct {
		Runtime               agentrun.RuntimeStatus
		RuntimeProjectionOK   bool
		PendingInterruptionID string
		Task                  *apptask.Task
	}
	StartRequest struct {
		CommandID, StoryID, BranchID, Message, ResumeInterruptionID, RegenerateFromTurnID, Locale string
		InputVisibility                                                                           agentrun.InputVisibility
	}
	SuspendRequest struct {
		CommandID, StoryID, BranchID, Reason string
		OperationID                          agentrun.OperationID
	}
	// Opening is valid only inside WithStoryOpening while native admission is held.
	Opening interface {
		Store() *interactive.Store
		ResolveProtagonist(context.Context, interactive.StoryProtagonist) (interactive.StoryProtagonist, error)
		PrepareUpdate(interactive.UpdateStoryRequest) (interactive.UpdateStoryRequest, error)
		Commit(context.Context, string, interactive.UpdateStoryRequest) error
	}
	// StoryHost is the native boundary; OpenStoryStore supports background Projects.
	StoryHost interface {
		AcquireStory(context.Context, string) (Lease, error)
		OpenStoryStore(context.Context, string) (*StoryStore, error)
		CurrentProjectID() string
		DataDir() string
		Projects() ([]project.Record, error)
		StoryActivity(context.Context, string, string) StoryActivity
		StartStory(context.Context, StartRequest) error
		SuspendStory(context.Context, SuspendRequest) error
		WithStoryOpening(context.Context, string, func(Opening) error) error
		InteractiveSnapshot(string, string) (interactive.Snapshot, error)
		CreateInteractiveStoryContext(context.Context, interactive.CreateStoryRequest) (interactive.StorySummary, error)
		UpdateInteractiveStory(string, interactive.UpdateStoryRequest) (interactive.StorySummary, error)
		CreateInteractiveBranch(string, interactive.CreateBranchRequest) (interactive.BranchSummary, error)
		SwitchInteractiveBranch(string, string) error
		SwitchInteractiveTurnVersion(string, interactive.SwitchTurnVersionRequest) error
	}
	// StoryStore owns a Project lease; Close releases it and closes background stores only.
	StoryStore struct {
		*interactive.Store
		Operation ProjectLease
		OwnsStore bool
	}
	Stories   struct{ host StoryHost }
	Resources struct{ host ResourceHost }
	modelHost interface{ ModelConfigSnapshot() config.Config }
	Models    struct{ host modelHost }
)

func (store *StoryStore) Close() {
	if store.OwnsStore {
		_ = store.Store.Close()
	}
	store.Operation.Release()
}

func NewStories(host StoryHost) *Stories        { return &Stories{host: host} }
func NewResources(host ResourceHost) *Resources { return &Resources{host: host} }
func NewModels(host modelHost) *Models          { return &Models{host: host} }

func (resolver Models) Resolve(ctx context.Context, profileID string) (agentmodel.BaseChatModel, agentschema.CapabilityIdentity, error) {
	cfg := resolver.host.ModelConfigSnapshot()
	if err := config.ApplyAgentModelSelection(&cfg, "general", profileID, ""); err != nil {
		return nil, agentschema.CapabilityIdentity{}, err
	}
	resolved := config.ResolveAgentModel(&cfg, "general")
	modelConfig, err := modelio.ConfigFromResolved(resolved)
	if err != nil {
		return nil, agentschema.CapabilityIdentity{}, err
	}
	model, err := modelio.NewChatModel(ctx, modelConfig)
	if err != nil {
		return nil, agentschema.CapabilityIdentity{}, err
	}
	// Credential rotation does not change Session behavior; model changes do.
	resolved.APIKey, resolved.Headers = "", nil
	encoded, err := json.Marshal(resolved)
	if err != nil {
		return nil, agentschema.CapabilityIdentity{}, err
	}
	digest := sha256.Sum256(encoded)
	return model, agentschema.CapabilityIdentity{Kind: "denova.platform.model", Version: 1, ConfigHash: hex.EncodeToString(digest[:])}, nil
}

// --- ResourceHost adapter ---

func withProjectLease[T any](ctx context.Context, host ResourceHost, projectID string, fn func(context.Context, project.Layout) (T, error)) (T, error) {
	var zero T
	op, err := host.AcquireProject(ctx, projectID)
	if err != nil {
		return zero, err
	}
	defer op.Release()
	return fn(op.Context(), op.Layout())
}

func (r Resources) imageConfig(layout project.Layout) (config.Config, error) {
	return appsettings.RefreshProject(r.host.ImageConfigSnapshot(), layout.ContentRoot, layout.StoreRoot)
}

func publicLibraryItem(item booklore.Item) platform.LibraryItem {
	result := platform.LibraryItem{
		ID: item.ID, Type: item.Type, Name: item.Name, Enabled: item.Enabled,
		Tags: item.Tags, BriefDescription: item.BriefDescription, Keywords: item.Keywords,
		Content: item.Content, UpdatedAt: item.UpdatedAt,
	}
	if item.Image != nil && strings.HasPrefix(item.Image.ImagePath, "assets/") && portablepath.Validate(item.Image.ImagePath) == nil {
		result.Image = &platform.AssetRef{Kind: "project", Path: item.Image.ImagePath}
	}
	return result
}

func (r Resources) LibraryCategories(ctx context.Context, projectID string) ([]platform.LibraryCategory, error) {
	result := []platform.LibraryCategory{}
	_, err := r.host.WithLoreStore(ctx, projectID, func(store *booklore.Store) error {
		categories, err := store.Categories()
		for _, c := range categories {
			result = append(result, platform.LibraryCategory{ID: c.ID, Name: c.DisplayName()})
		}
		return err
	})
	return result, err
}

func (r Resources) LibraryItems(ctx context.Context, projectID string) ([]platform.LibraryItem, error) {
	result := []platform.LibraryItem{}
	_, err := r.host.WithLoreStore(ctx, projectID, func(store *booklore.Store) error {
		items, err := store.ListAll()
		if err != nil {
			return err
		}
		for _, item := range items {
			result = append(result, publicLibraryItem(item))
		}
		return ctx.Err()
	})
	return result, err
}

func (r Resources) WriteLibraryItem(ctx context.Context, projectID string, input platform.LibraryWrite) (platform.LibraryItem, error) {
	return withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, layout project.Layout) (platform.LibraryItem, error) {
		var result platform.LibraryItem
		_, err := r.host.WithLoreStore(opCtx, projectID, func(store *booklore.Store) error {
			old, readErr := store.Get(input.Item.ID)
			exists := readErr == nil
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return readErr
			}
			item := input.Item
			item.Type, item.Name = strings.TrimSpace(item.Type), strings.TrimSpace(item.Name)
			item.Content, item.BriefDescription = strings.TrimSpace(item.Content), strings.TrimSpace(item.BriefDescription)
			if exists && item.Type == "" {
				item.Type = old.Type
			}
			if exists && old.Name == item.Name && old.Type == item.Type && old.Content == item.Content &&
				(item.BriefDescription == "" || old.BriefDescription == item.BriefDescription) &&
				slices.Equal(old.Tags, item.Tags) && slices.Equal(old.Keywords, item.Keywords) && old.Enabled == item.Enabled {
				result = publicLibraryItem(old)
				return nil
			}
			if exists && (input.BaseRevision == "" || input.BaseRevision != old.UpdatedAt) || !exists && input.BaseRevision != "" {
				return storyErr("DOCUMENT_CONFLICT", "Library item changed since it was read")
			}
			mutation := booklore.ItemInput{
				ID: item.ID, Enabled: &item.Enabled, Type: item.Type, Name: item.Name,
				Tags: item.Tags, BriefDescription: item.BriefDescription, Keywords: item.Keywords,
				Content: item.Content, BaseRevision: input.BaseRevision,
			}
			var saved booklore.Item
			var err error
			if exists {
				data, marshalErr := json.MarshalIndent(old, "", "  ")
				if marshalErr != nil {
					return marshalErr
				}
				backup := filepath.Join(layout.StoreRoot, "backups", "extension-library", revisionfile.Revision(data)[7:]+".json")
				if _, err = revisionfile.ReplaceIfRevision(opCtx, backup, revisionfile.MissingRevision, data, revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700}); err != nil && !errors.Is(err, revisionfile.ErrRevisionConflict) {
					return err
				}
				mutation.Importance, mutation.LoadMode = old.Importance, old.LoadMode
				saved, err = store.Update(item.ID, mutation)
			} else {
				mutation.Provenance = &booklore.Provenance{Kind: "extension", SourceName: input.SourceName, SourceRecordID: input.SourceID, SourceHash: input.SourceHash}
				saved, err = store.Create(mutation)
			}
			if errors.Is(err, booklore.ErrRevisionConflict) {
				return storyErr("DOCUMENT_CONFLICT", "Library item changed during save")
			}
			if err == nil {
				result = publicLibraryItem(saved)
			}
			return err
		})
		return result, err
	})
}

func (r Resources) ReadAsset(ctx context.Context, projectID, name string) ([]byte, error) {
	if !strings.HasPrefix(name, "assets/") || portablepath.Validate(name) != nil {
		return nil, fmt.Errorf("asset path must be a portable path inside assets/")
	}
	return r.ReadProjectAsset(ctx, projectID, name)
}

func (r Resources) ReadProjectAsset(ctx context.Context, projectID, path string) ([]byte, error) {
	return withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, layout project.Layout) ([]byte, error) {
		if err := opCtx.Err(); err != nil {
			return nil, err
		}
		return platform.ReadRasterAsset(layout.ContentRoot, path)
	})
}

func (r Resources) ImageModels(ctx context.Context, projectID string) ([]platform.ImageModel, error) {
	return withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, layout project.Layout) ([]platform.ImageModel, error) {
		cfg, err := r.imageConfig(layout)
		if err != nil {
			return nil, err
		}
		ids := []string{config.DefaultImageAPIProfileID}
		for _, p := range cfg.ImageAPIProfiles {
			if p.ID != "" && p.ID != config.DefaultImageAPIProfileID {
				ids = append(ids, p.ID)
			}
		}
		models := []platform.ImageModel{}
		for _, id := range ids {
			if profile, err := config.ResolveImageAPIProfile(&cfg, id); err == nil {
				name := profile.Name
				if name == "" {
					name = profile.Model
				}
				models = append(models, platform.ImageModel{ID: profile.ProfileID, Name: name, ImageInput: profile.Protocol != config.ImageProtocolComfyUI})
			}
		}
		return models, opCtx.Err()
	})
}

func (r Resources) GenerateImage(ctx context.Context, projectID, profileID string, req platform.ImageRequest) (platform.ImageBytes, error) {
	return withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, layout project.Layout) (platform.ImageBytes, error) {
		cfg, err := r.imageConfig(layout)
		if err != nil {
			return platform.ImageBytes{}, fmt.Errorf("resolve extension image Project settings: %w", err)
		}
		cfg.ProjectID = projectID
		result, err := imagegen.NewService().Generate(opCtx, &cfg, imagegen.GenerateRequest{
			Images: req.Inputs, Mask: req.InputMask, Selection: req.Selection,
			ProfileID: profileID, Prompt: req.Prompt, N: 1, Size: req.Size,
			AspectRatio: req.AspectRatio, Resolution: req.Resolution, Quality: req.Quality, OutputFormat: req.OutputFormat,
		})
		if errors.Is(err, imagegen.ErrUnsupportedImageInput) {
			return platform.ImageBytes{}, storyErr("UNSUPPORTED", "Selected image model does not support these image inputs")
		}
		if err != nil {
			return platform.ImageBytes{}, err
		}
		if err := opCtx.Err(); err != nil {
			return platform.ImageBytes{}, err
		}
		if len(result.Images) == 0 {
			return platform.ImageBytes{}, fmt.Errorf("image provider returned no images")
		}
		return platform.ImageBytes{Data: result.Images[0].Data, RevisedPrompt: result.Images[0].RevisedPrompt}, nil
	})
}

func (r Resources) ReadProjectContent(ctx context.Context, projectID, path string) (platform.FileSnapshot, error) {
	return withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, _ project.Layout) (platform.FileSnapshot, error) {
		doc, err := r.host.ProjectFiles().ReadFile(opCtx, projectID, path)
		if err != nil {
			return platform.FileSnapshot{}, err
		}
		if !doc.Editable || doc.Size > platform.MaxDefinitionBytes/2 {
			return platform.FileSnapshot{}, fmt.Errorf("Project content must be bounded text")
		}
		return platform.FileSnapshot{Content: doc.Content, Revision: doc.Revision}, nil
	})
}

func (r Resources) SaveProjectContent(ctx context.Context, projectID string, input platform.ContentDocument) (string, error) {
	return withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, _ project.Layout) (string, error) {
		base := "missing"
		if input.ExpectedRevision != nil {
			base = *input.ExpectedRevision
		}
		saved, err := r.host.ProjectFiles().SaveFile(opCtx, projectID, projectfiles.SaveRequest{Path: input.Path, Content: input.Content, BaseRevision: base})
		return saved.Revision, err
	})
}

func (r Resources) CreateProjectAsset(ctx context.Context, projectID, path string, data []byte) error {
	_, err := withProjectLease(ctx, r.host, projectID, func(opCtx context.Context, _ project.Layout) (struct{}, error) {
		_, err := r.host.ProjectFiles().CreateAsset(opCtx, projectID, path, data)
		return struct{}{}, err
	})
	return err
}
