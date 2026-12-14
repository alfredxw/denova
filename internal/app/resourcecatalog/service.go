// Package resourcecatalog manages reusable creator resources stored in the
// Denova data directory, independent of active workspace navigation.
package resourcecatalog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	novaskills "denova/internal/agents/skills"
	imagepreset "denova/internal/image/preset"
	"denova/internal/interactive"
	"denova/internal/interactive/teller"
	"denova/internal/style"
)

var ErrDataDirRequired = errors.New("resource catalog data directory is required")

type SkillTarget struct{ projectID string }

func GlobalSkills() SkillTarget { return SkillTarget{} }
func ProjectSkills(projectID string) SkillTarget {
	return SkillTarget{projectID: strings.TrimSpace(projectID)}
}
func (t SkillTarget) ProjectID() string { return t.projectID }

type SkillDirectorySource interface {
	SkillDirectories(SkillTarget) ([]novaskills.Directory, error)
}

type SkillPreferenceChange struct {
	Scope         novaskills.Scope `json:"scope"`
	Name          string           `json:"name"`
	Enabled       *bool            `json:"enabled,omitempty"`
	SharedEnabled *bool            `json:"shared_enabled,omitempty"`
}

type Service struct {
	initErr         error
	tellers         *teller.Library
	planning        *interactive.GamePlanningTemplateLibrary
	eventPackages   *interactive.EventPackageLibrary
	ruleSystems     *interactive.RuleSystemLibrary
	actorStates     *interactive.ActorStateLibrary
	imagePresets    *imagepreset.Library
	styleReferences *style.Library
	skillSource     SkillDirectorySource
}

func NewService(dataDir string, skillSource SkillDirectorySource) *Service {
	if dataDir = strings.TrimSpace(dataDir); dataDir == "" {
		return &Service{initErr: ErrDataDirRequired, skillSource: skillSource}
	}
	return &Service{
		tellers:         teller.NewLibrary(dataDir),
		planning:        interactive.NewGamePlanningTemplateLibrary(dataDir),
		eventPackages:   interactive.NewEventPackageLibrary(dataDir),
		ruleSystems:     interactive.NewRuleSystemLibrary(dataDir),
		actorStates:     interactive.NewActorStateLibrary(dataDir),
		imagePresets:    imagepreset.NewLibrary(dataDir),
		styleReferences: style.NewLibrary(dataDir),
		skillSource:     skillSource,
	}
}

func (s *Service) ready() error {
	if s == nil {
		return ErrDataDirRequired
	}
	return s.initErr
}

func catalogCall[T any](s *Service, fn func() (T, error)) (T, error) {
	if err := s.ready(); err != nil {
		var zero T
		return zero, err
	}
	return fn()
}

func catalogDo(s *Service, fn func() error) error {
	if err := s.ready(); err != nil {
		return err
	}
	return fn()
}

func (s *Service) GamePlanningTemplates() ([]interactive.GamePlanningTemplate, error) {
	return catalogCall(s, s.planning.List)
}
func (s *Service) GamePlanningTemplate(id string) (interactive.GamePlanningTemplate, error) {
	return catalogCall(s, func() (interactive.GamePlanningTemplate, error) { return s.planning.Get(id) })
}
func (s *Service) CreateGamePlanningTemplate(item interactive.GamePlanningTemplate) (interactive.GamePlanningTemplate, error) {
	return catalogCall(s, func() (interactive.GamePlanningTemplate, error) { return s.planning.Create(item) })
}
func (s *Service) UpdateGamePlanningTemplate(id string, item interactive.GamePlanningTemplate, baseRevision string) (interactive.GamePlanningTemplate, error) {
	return catalogCall(s, func() (interactive.GamePlanningTemplate, error) { return s.planning.Update(id, item, baseRevision) })
}
func (s *Service) DeleteGamePlanningTemplate(id string) error {
	return catalogDo(s, func() error { return s.planning.Delete(id) })
}

func (s *Service) EventPackages() ([]interactive.EventPackageModule, error) {
	return catalogCall(s, s.eventPackages.List)
}
func (s *Service) EventPackage(id string) (interactive.EventPackageModule, error) {
	return catalogCall(s, func() (interactive.EventPackageModule, error) { return s.eventPackages.Get(id) })
}
func (s *Service) CreateEventPackage(item interactive.EventPackageModule) (interactive.EventPackageModule, error) {
	return catalogCall(s, func() (interactive.EventPackageModule, error) { return s.eventPackages.Create(item) })
}
func (s *Service) UpdateEventPackage(id string, item interactive.EventPackageModule, baseRevision string) (interactive.EventPackageModule, error) {
	return catalogCall(s, func() (interactive.EventPackageModule, error) { return s.eventPackages.Update(id, item, baseRevision) })
}
func (s *Service) DeleteEventPackage(id string) error {
	return catalogDo(s, func() error { return s.eventPackages.Delete(id) })
}

func (s *Service) RuleSystems() ([]interactive.RuleSystemModule, error) {
	return catalogCall(s, s.ruleSystems.List)
}
func (s *Service) RuleSystem(id string) (interactive.RuleSystemModule, error) {
	return catalogCall(s, func() (interactive.RuleSystemModule, error) { return s.ruleSystems.Get(id) })
}
func (s *Service) CreateRuleSystem(item interactive.RuleSystemModule) (interactive.RuleSystemModule, error) {
	return catalogCall(s, func() (interactive.RuleSystemModule, error) { return s.ruleSystems.Create(item) })
}
func (s *Service) UpdateRuleSystem(id string, item interactive.RuleSystemModule, baseRevision string) (interactive.RuleSystemModule, error) {
	return catalogCall(s, func() (interactive.RuleSystemModule, error) { return s.ruleSystems.Update(id, item, baseRevision) })
}
func (s *Service) DeleteRuleSystem(id string) error {
	return catalogDo(s, func() error { return s.ruleSystems.Delete(id) })
}

func (s *Service) ActorStates() ([]interactive.ActorStateModule, error) {
	return catalogCall(s, s.actorStates.List)
}
func (s *Service) ActorState(id string) (interactive.ActorStateModule, error) {
	return catalogCall(s, func() (interactive.ActorStateModule, error) { return s.actorStates.Get(id) })
}
func (s *Service) CreateActorState(item interactive.ActorStateModule) (interactive.ActorStateModule, error) {
	return catalogCall(s, func() (interactive.ActorStateModule, error) { return s.actorStates.Create(item) })
}
func (s *Service) UpdateActorState(id string, item interactive.ActorStateModule, baseRevision string) (interactive.ActorStateModule, error) {
	return catalogCall(s, func() (interactive.ActorStateModule, error) { return s.actorStates.Update(id, item, baseRevision) })
}
func (s *Service) DeleteActorState(id string) error {
	return catalogDo(s, func() error { return s.actorStates.Delete(id) })
}

func (s *Service) ImagePresets() ([]imagepreset.Preset, error) {
	return catalogCall(s, s.imagePresets.List)
}
func (s *Service) ImagePreset(id string) (imagepreset.Preset, error) {
	return catalogCall(s, func() (imagepreset.Preset, error) { return s.imagePresets.Get(id) })
}
func (s *Service) CreateImagePreset(preset imagepreset.Preset) (imagepreset.Preset, error) {
	return catalogCall(s, func() (imagepreset.Preset, error) { return s.imagePresets.Create(preset) })
}
func (s *Service) UpdateImagePreset(id string, preset imagepreset.Preset, baseRevision string) (imagepreset.Preset, error) {
	return catalogCall(s, func() (imagepreset.Preset, error) { return s.imagePresets.Update(id, preset, baseRevision) })
}
func (s *Service) DeleteImagePreset(id string) error {
	return catalogDo(s, func() error { return s.imagePresets.Delete(id) })
}

func (s *Service) Tellers() ([]teller.Definition, error) { return catalogCall(s, s.tellers.List) }
func (s *Service) Teller(id string) (teller.Definition, error) {
	return catalogCall(s, func() (teller.Definition, error) { return s.tellers.Get(id) })
}
func (s *Service) CreateTeller(def teller.Definition) (teller.Definition, error) {
	return catalogCall(s, func() (teller.Definition, error) { return s.tellers.Create(def) })
}
func (s *Service) UpdateTeller(id string, def teller.Definition, baseRevision string) (teller.Definition, error) {
	return catalogCall(s, func() (teller.Definition, error) { return s.tellers.Update(id, def, baseRevision) })
}
func (s *Service) DeleteTeller(id string) error {
	return catalogDo(s, func() error { return s.tellers.Delete(id) })
}

func (s *Service) StyleReferences() ([]style.Reference, error) {
	return catalogCall(s, s.styleReferences.List)
}
func (s *Service) SaveStyleReference(req style.WriteRequest) (style.Reference, error) {
	return catalogCall(s, func() (style.Reference, error) { return s.styleReferences.Write(req) })
}
func (s *Service) StyleReferenceFile(path string) (style.FileDocument, error) {
	return catalogCall(s, func() (style.FileDocument, error) { return s.styleReferences.Read(path) })
}
func (s *Service) UpdateStyleReferenceFile(req style.UpdateRequest) (style.FileDocument, error) {
	return catalogCall(s, func() (style.FileDocument, error) { return s.styleReferences.Update(req) })
}
func (s *Service) DeleteStyleReference(path string) error {
	return catalogDo(s, func() error { return s.styleReferences.Delete(path) })
}

func (s *Service) skillDirectories(target SkillTarget) ([]novaskills.Directory, error) {
	if s == nil || s.skillSource == nil {
		return nil, fmt.Errorf("Skill directory source is not configured")
	}
	return s.skillSource.SkillDirectories(target)
}

func skillCall[T any](s *Service, target SkillTarget, fn func([]novaskills.Directory) (T, error)) (T, error) {
	dirs, err := s.skillDirectories(target)
	if err != nil {
		var zero T
		return zero, err
	}
	return fn(dirs)
}

func (s *Service) SkillSnapshot(ctx context.Context, target SkillTarget) (novaskills.Snapshot, error) {
	return skillCall(s, target, func(dirs []novaskills.Directory) (novaskills.Snapshot, error) {
		return novaskills.SnapshotFor(ctx, dirs)
	})
}
func (s *Service) SkillDocument(ctx context.Context, target SkillTarget, scope novaskills.Scope, name string) (novaskills.Document, error) {
	return skillCall(s, target, func(dirs []novaskills.Directory) (novaskills.Document, error) {
		return novaskills.ReadDocument(ctx, dirs, scope, name)
	})
}
func (s *Service) SkillFileDocument(ctx context.Context, target SkillTarget, scope novaskills.Scope, name, path string) (novaskills.FileDocument, error) {
	return skillCall(s, target, func(dirs []novaskills.Directory) (novaskills.FileDocument, error) {
		return novaskills.ReadSkillFile(ctx, dirs, scope, name, path)
	})
}
func (s *Service) CreateSkill(ctx context.Context, target SkillTarget, scope novaskills.Scope, name string, metadata novaskills.CreateMetadata) (novaskills.Document, error) {
	doc, err := skillCall(s, target, func(dirs []novaskills.Directory) (novaskills.Document, error) {
		return novaskills.CreateDocumentWithMetadata(ctx, dirs, scope, name, metadata)
	})
	if err == nil {
		slog.InfoContext(ctx, "[app/resourcecatalog] Skill created", "scope", scope, "name", name, "path", doc.Path)
	}
	return doc, err
}
func (s *Service) SaveSkillFile(ctx context.Context, target SkillTarget, scope novaskills.Scope, name, path, content, baseRevision string) (novaskills.FileDocument, error) {
	doc, err := skillCall(s, target, func(dirs []novaskills.Directory) (novaskills.FileDocument, error) {
		return novaskills.SaveSkillFileIfRevision(ctx, dirs, scope, name, path, content, baseRevision)
	})
	if err == nil {
		slog.InfoContext(ctx, "[app/resourcecatalog] Skill file saved", "scope", scope, "name", name, "file", path)
	}
	return doc, err
}
func (s *Service) SaveSkillAs(ctx context.Context, target SkillTarget, scope novaskills.Scope, name string, targetScope novaskills.Scope, targetName, content, baseRevision string) (novaskills.Document, error) {
	doc, err := skillCall(s, target, func(dirs []novaskills.Directory) (novaskills.Document, error) {
		return novaskills.SaveDocumentAsIfRevision(ctx, dirs, scope, name, targetScope, targetName, content, baseRevision)
	})
	if err == nil {
		slog.InfoContext(ctx, "[app/resourcecatalog] Skill saved as", "source_scope", scope, "source_name", name, "target_scope", targetScope, "target_name", targetName, "path", doc.Path)
	}
	return doc, err
}
func (s *Service) DeleteSkill(ctx context.Context, target SkillTarget, scope novaskills.Scope, name string) error {
	dirs, err := s.skillDirectories(target)
	if err != nil {
		return err
	}
	if err := novaskills.DeleteDocument(ctx, dirs, scope, name); err != nil {
		return err
	}
	slog.InfoContext(ctx, "[app/resourcecatalog] Skill deleted", "scope", scope, "name", name)
	return nil
}
func (s *Service) SetSkillPreference(ctx context.Context, target SkillTarget, change SkillPreferenceChange) (novaskills.Snapshot, error) {
	dirs, err := s.skillDirectories(target)
	if err != nil {
		return novaskills.Snapshot{}, err
	}
	if (change.SharedEnabled != nil) == (change.Enabled != nil) {
		return novaskills.Snapshot{}, fmt.Errorf("exactly one Skill preference is required")
	}
	if change.SharedEnabled != nil {
		err = novaskills.SetSharedEnabled(ctx, dirs, *change.SharedEnabled)
	} else {
		err = novaskills.SetLibraryEnabled(ctx, dirs, change.Scope, change.Name, *change.Enabled)
	}
	if err != nil {
		return novaskills.Snapshot{}, err
	}
	slog.InfoContext(ctx, "Skill library preference changed", "scope", change.Scope, "name", change.Name, "enabled", change.Enabled, "shared_enabled", change.SharedEnabled)
	return novaskills.SnapshotFor(ctx, dirs)
}
