package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"denova/config"
	"denova/internal/app/projectfiles"
	appsettings "denova/internal/app/settings"
	booklore "denova/internal/book/lore"
	imagegen "denova/internal/image/generation"
	"denova/internal/platform"
	"denova/internal/portablepath"
	"denova/internal/revisionfile"
)

type projectFilesHost interface{ ProjectFiles() *projectfiles.Service }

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

func (host Resources) LibraryCategories(ctx context.Context, projectID string) ([]platform.LibraryCategory, error) {
	result := []platform.LibraryCategory{}
	_, err := host.host.WithLoreStore(ctx, projectID, func(store *booklore.Store) error {
		categories, err := store.Categories()
		if err != nil {
			return err
		}
		for _, category := range categories {
			result = append(result, platform.LibraryCategory{ID: category.ID, Name: category.DisplayName()})
		}
		return nil
	})
	return result, err
}

func (host Resources) LibraryItems(ctx context.Context, projectID string) ([]platform.LibraryItem, error) {
	result := []platform.LibraryItem{}
	_, err := host.host.WithLoreStore(ctx, projectID, func(store *booklore.Store) error {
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

func (host Resources) WriteLibraryItem(ctx context.Context, projectID string, input platform.LibraryWrite) (platform.LibraryItem, error) {
	var result platform.LibraryItem
	operation, err := host.host.AcquireProject(ctx, projectID)
	if err != nil {
		return result, err
	}
	defer operation.Release()
	_, err = host.host.WithLoreStore(operation.Context(), projectID, func(store *booklore.Store) error {
		old, readErr := store.Get(input.Item.ID)
		exists := readErr == nil
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
		item := input.Item
		item.Type, item.Name = strings.TrimSpace(item.Type), strings.TrimSpace(item.Name)
		if exists && item.Type == "" {
			item.Type = old.Type
		}
		item.Content, item.BriefDescription = strings.TrimSpace(item.Content), strings.TrimSpace(item.BriefDescription)
		if exists && old.Name == item.Name && old.Type == item.Type && old.Content == item.Content &&
			(item.BriefDescription == "" || old.BriefDescription == item.BriefDescription) &&
			slices.Equal(old.Tags, item.Tags) && slices.Equal(old.Keywords, item.Keywords) && old.Enabled == item.Enabled {
			result = publicLibraryItem(old)
			return nil
		}
		if exists && (input.BaseRevision == "" || input.BaseRevision != old.UpdatedAt) || !exists && input.BaseRevision != "" {
			return platformStoryError("DOCUMENT_CONFLICT", "Library item changed since it was read")
		}
		mutation := booklore.ItemInput{
			ID: item.ID, Enabled: &item.Enabled, Type: item.Type, Name: item.Name,
			Tags: item.Tags, BriefDescription: item.BriefDescription, Keywords: item.Keywords,
			Content: item.Content, BaseRevision: input.BaseRevision,
		}
		var saved booklore.Item
		var saveErr error
		if exists {
			data, err := json.MarshalIndent(old, "", "  ")
			if err != nil {
				return err
			}
			backup := filepath.Join(operation.Layout().StoreRoot, "backups", "extension-library", revisionfile.Revision(data)[7:]+".json")
			if _, err := revisionfile.ReplaceIfRevision(operation.Context(), backup, revisionfile.MissingRevision, data, revisionfile.Options{FileMode: 0o600, DirectoryMode: 0o700}); err != nil && !errors.Is(err, revisionfile.ErrRevisionConflict) {
				return err
			}
			mutation.Importance, mutation.LoadMode = old.Importance, old.LoadMode
			saved, saveErr = store.Update(item.ID, mutation)
		} else {
			mutation.Provenance = &booklore.Provenance{Kind: "extension", SourceName: input.SourceName, SourceRecordID: input.SourceID, SourceHash: input.SourceHash}
			saved, saveErr = store.Create(mutation)
		}
		if errors.Is(saveErr, booklore.ErrRevisionConflict) {
			return platformStoryError("DOCUMENT_CONFLICT", "Library item changed during save")
		}
		if saveErr != nil {
			return saveErr
		}
		result = publicLibraryItem(saved)
		return nil
	})
	return result, err
}

func (host Resources) ReadAsset(ctx context.Context, projectID, name string) ([]byte, error) {
	if !strings.HasPrefix(name, "assets/") || portablepath.Validate(name) != nil {
		return nil, fmt.Errorf("asset path must be a portable path inside assets/")
	}
	return host.ReadProjectAsset(ctx, projectID, name)
}

func (host Resources) ReadProjectAsset(ctx context.Context, projectID, path string) ([]byte, error) {
	operation, err := host.host.AcquireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	if err := operation.Context().Err(); err != nil {
		return nil, err
	}
	return platform.ReadRasterAsset(operation.Layout().ContentRoot, path)
}

func (host Resources) ImageModels(ctx context.Context, projectID string) ([]platform.ImageModel, error) {
	operation, err := host.host.AcquireProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	defer operation.Release()
	layout := operation.Layout()
	cfg, err := appsettings.RefreshProject(host.host.ImageConfigSnapshot(), layout.ContentRoot, layout.StoreRoot)
	if err != nil {
		return nil, err
	}
	ids := []string{config.DefaultImageAPIProfileID}
	for _, profile := range cfg.ImageAPIProfiles {
		if profile.ID != "" && profile.ID != config.DefaultImageAPIProfileID {
			ids = append(ids, profile.ID)
		}
	}
	models := []platform.ImageModel{}
	for _, id := range ids {
		profile, err := config.ResolveImageAPIProfile(&cfg, id)
		if err != nil {
			continue
		}
		name := profile.Name
		if name == "" {
			name = profile.Model
		}
		models = append(models, platform.ImageModel{ID: profile.ProfileID, Name: name, ImageInput: profile.Protocol != config.ImageProtocolComfyUI})
	}
	return models, operation.Context().Err()
}

func (host Resources) GenerateImage(ctx context.Context, projectID, profileID string, request platform.ImageRequest) (platform.ImageBytes, error) {
	operation, err := host.host.AcquireProject(ctx, projectID)
	if err != nil {
		return platform.ImageBytes{}, err
	}
	defer operation.Release()
	layout := operation.Layout()
	cfg, err := appsettings.RefreshProject(host.host.ImageConfigSnapshot(), layout.ContentRoot, layout.StoreRoot)
	if err != nil {
		return platform.ImageBytes{}, fmt.Errorf("resolve extension image Project settings: %w", err)
	}
	cfg.ProjectID = projectID
	result, err := imagegen.NewService().Generate(operation.Context(), &cfg, imagegen.GenerateRequest{
		Images: request.Inputs, Mask: request.InputMask, Selection: request.Selection,
		ProfileID: profileID, Prompt: request.Prompt, N: 1, Size: request.Size,
		AspectRatio: request.AspectRatio, Resolution: request.Resolution,
		Quality: request.Quality, OutputFormat: request.OutputFormat,
	})
	if errors.Is(err, imagegen.ErrUnsupportedImageInput) {
		return platform.ImageBytes{}, platformStoryError("UNSUPPORTED", "Selected image model does not support these image inputs")
	}
	if err != nil {
		return platform.ImageBytes{}, err
	}
	if err := operation.Context().Err(); err != nil {
		return platform.ImageBytes{}, err
	}
	if len(result.Images) == 0 {
		return platform.ImageBytes{}, fmt.Errorf("image provider returned no images")
	}
	return platform.ImageBytes{Data: result.Images[0].Data, RevisedPrompt: result.Images[0].RevisedPrompt}, nil
}

func (host Resources) withProjectFiles(ctx context.Context, projectID string, fn func(context.Context, *projectfiles.Service) error) error {
	operation, err := host.host.AcquireProject(ctx, projectID)
	if err != nil {
		return err
	}
	defer operation.Release()
	files, ok := host.host.(projectFilesHost)
	if !ok {
		return fmt.Errorf("Project file service is unavailable")
	}
	return fn(operation.Context(), files.ProjectFiles())
}

func (host Resources) ReadProjectContent(ctx context.Context, projectID, path string) (platform.FileSnapshot, error) {
	var snap platform.FileSnapshot
	err := host.withProjectFiles(ctx, projectID, func(opCtx context.Context, svc *projectfiles.Service) error {
		doc, err := svc.ReadFile(opCtx, projectID, path)
		if err != nil {
			return err
		}
		if !doc.Editable || doc.Size > platform.MaxDefinitionBytes/2 {
			return fmt.Errorf("Project content must be bounded text")
		}
		snap = platform.FileSnapshot{Content: doc.Content, Revision: doc.Revision}
		return nil
	})
	return snap, err
}

func (host Resources) SaveProjectContent(ctx context.Context, projectID string, input platform.ContentDocument) (string, error) {
	var rev string
	err := host.withProjectFiles(ctx, projectID, func(opCtx context.Context, svc *projectfiles.Service) error {
		base := "missing"
		if input.ExpectedRevision != nil {
			base = *input.ExpectedRevision
		}
		saved, err := svc.SaveFile(opCtx, projectID, projectfiles.SaveRequest{Path: input.Path, Content: input.Content, BaseRevision: base})
		rev = saved.Revision
		return err
	})
	return rev, err
}

func (host Resources) CreateProjectAsset(ctx context.Context, projectID, path string, data []byte) error {
	return host.withProjectFiles(ctx, projectID, func(opCtx context.Context, svc *projectfiles.Service) error {
		_, err := svc.CreateAsset(opCtx, projectID, path, data)
		return err
	})
}
