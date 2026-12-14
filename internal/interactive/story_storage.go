package interactive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"denova/internal/agents/toolartifact"
	"denova/internal/localfs"
)

const (
	storyIndexSchemaVersion    = 1
	storyToolArtifactNamespace = "game"
)

func (s *Store) storyDir() string  { return filepath.Join(s.root, "interactive", "story") }
func (s *Store) indexPath() string { return filepath.Join(s.storyDir(), "index.json") }
func (s *Store) storyPath(id string) string {
	return filepath.Join(s.storyDir(), "story-"+id+".jsonl")
}
func (s *Store) actorStateSchemaPath(id string) string {
	return filepath.Join(s.root, "interactive", "story-schema", "story-"+id+"-actor-state.json")
}
func (s *Store) usageDir() string { return filepath.Join(s.root, "interactive", "usage") }
func (s *Store) usagePath(id string) string {
	return filepath.Join(s.usageDir(), "usage-"+id+".jsonl")
}

func (s *Store) acquireStoryMutationLeaseLocked(storyID string) (func(), error) {
	storyID = strings.TrimSpace(storyID)
	if storyID == "" {
		return nil, fmt.Errorf("story id is required for mutation lease")
	}
	if s.heldStoryLeases != nil && s.heldStoryLeases[storyID] > 0 {
		s.heldStoryLeases[storyID]++
		return func() { s.heldStoryLeases[storyID]-- }, nil
	}
	release, err := localfs.AcquireLease(context.Background(), s.storyPath(storyID)+".mutation.lock")
	if err != nil {
		return nil, fmt.Errorf("acquire story mutation lease: %w", err)
	}
	if s.heldStoryLeases == nil {
		s.heldStoryLeases = map[string]int{}
	}
	s.heldStoryLeases[storyID] = 1
	return func() {
		delete(s.heldStoryLeases, storyID)
		if err := release(); err != nil {
			slog.ErrorContext(context.Background(), fmt.Sprintf("[interactive-story] release mutation lease failed story_id=%s error=%v", storyID, err))
		}
	}, nil
}

func (s *Store) acquireStoryReadLeaseLocked(storyID string) (func(), error) {
	if s.heldStoryLeases != nil && s.heldStoryLeases[strings.TrimSpace(storyID)] > 0 {
		return func() {}, nil
	}
	return s.acquireStoryMutationLeaseLocked(storyID)
}

func NewStoryToolArtifactStore(workspaceRoot, storyID, branchID string) (*toolartifact.Store, error) {
	scope, err := toolartifact.NewWorkspaceScope(storyToolArtifactNamespace,
		toolartifact.WorkspaceScopeOwner{Kind: "story", ID: storyID},
		toolartifact.WorkspaceScopeOwner{Kind: "branch", ID: branchID},
	)
	if err != nil {
		return nil, err
	}
	return toolartifact.NewWorkspaceScopeStore(workspaceRoot, scope)
}

func (s *Store) removeStoryToolArtifacts(storyID string) error {
	scope, err := toolartifact.NewWorkspaceScope(storyToolArtifactNamespace, toolartifact.WorkspaceScopeOwner{Kind: "story", ID: storyID})
	if err != nil {
		return err
	}
	return toolartifact.RemoveWorkspaceScope(s.root, scope)
}

func (s *Store) removeBranchToolArtifacts(storyID, branchID string) error {
	scope, err := toolartifact.NewWorkspaceScope(storyToolArtifactNamespace,
		toolartifact.WorkspaceScopeOwner{Kind: "story", ID: storyID},
		toolartifact.WorkspaceScopeOwner{Kind: "branch", ID: branchID},
	)
	if err != nil {
		return err
	}
	return toolartifact.RemoveWorkspaceScope(s.root, scope)
}

func (s *Store) readIndexLocked() (Index, error) {
	data, err := os.ReadFile(s.indexPath())
	if os.IsNotExist(err) {
		return Index{Version: storyIndexSchemaVersion, Stories: []StorySummary{}}, nil
	}
	if err != nil {
		return Index{}, err
	}
	var index Index
	if err := json.Unmarshal(data, &index); err != nil {
		return Index{}, fmt.Errorf("parse interactive story index: %w", err)
	}
	if index.Version > storyIndexSchemaVersion {
		return Index{}, fmt.Errorf("unsupported interactive story index version: %d", index.Version)
	}
	if index.Version < storyIndexSchemaVersion {
		prev := index.Version
		stories := make([]StorySummary, 0, len(index.Stories))
		for _, indexed := range index.Stories {
			h, err := s.refreshStoryJournalLocked(indexed.ID, true)
			if err != nil {
				return Index{}, fmt.Errorf("rebuild story index failed story_id=%s: %w", indexed.ID, err)
			}
			stories = append(stories, storySummaryFromProjection(h.projection))
		}
		index.Version, index.Stories = storyIndexSchemaVersion, stories
		if err := s.writeIndexLocked(index); err != nil {
			return Index{}, err
		}
		slog.InfoContext(context.Background(), fmt.Sprintf("[interactive-story] migrated story index schema from=%d to=%d stories=%d", prev, storyIndexSchemaVersion, len(stories)))
		return index, nil
	}
	if index.Stories == nil {
		index.Stories = []StorySummary{}
	}
	for i := range index.Stories {
		index.Stories[i] = normalizeStorySummary(index.Stories[i])
	}
	return index, nil
}

func (s *Store) writeIndexLocked(index Index) error {
	index.Version = storyIndexSchemaVersion
	if index.Stories == nil {
		index.Stories = []StorySummary{}
	}
	if s.writeIndex != nil {
		return s.writeIndex(index)
	}
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicBytes(s.indexPath(), append(data, '\n'), 0o644)
}

func (s *Store) publishStorySummaryLocked(storyID string) (StorySummary, error) {
	handle, err := s.refreshStoryJournalLocked(storyID, true)
	if err != nil {
		return StorySummary{}, err
	}
	summary := storySummaryFromProjection(handle.projection)
	index, err := s.readIndexLocked()
	if err != nil {
		return StorySummary{}, err
	}
	updated := false
	for i := range index.Stories {
		if index.Stories[i].ID == storyID {
			index.Stories[i], updated = summary, true
			break
		}
	}
	if !updated {
		index.Stories = append(index.Stories, summary)
		if strings.TrimSpace(index.CurrentStoryID) == "" && !summary.Preview {
			index.CurrentStoryID = storyID
		}
	}
	if err := s.writeIndexLocked(index); err != nil {
		return StorySummary{}, err
	}
	return summary, nil
}

func (s *Store) syncStorySummaryLocked(storyID string) error {
	_, err := s.publishStorySummaryLocked(storyID)
	return err
}

func storySummaryFromProjection(p *storyJournalProjection) StorySummary {
	if p == nil {
		return StorySummary{}
	}
	turnCount := 0
	if b := p.Branches[p.Meta.CurrentBranch]; b != nil {
		turnCount = max(0, b.Depth)
	}
	m := p.Meta
	return normalizeStorySummary(StorySummary{
		Preview: m.Preview, ID: m.StoryID, Title: m.Title, TitleSource: m.TitleSource, Origin: m.Origin, Protagonist: m.Protagonist,
		StoryTellerID: m.StoryTellerID, PlanningTemplateID: normalizedGamePlanningTemplateID(m.PlanningTemplateID),
		ModuleRefs: cloneStoryDirectorModuleRefs(m.ModuleRefs), NarrativeStyleOverrides: cloneNarrativeStyleOverrides(m.NarrativeStyleOverrides),
		PlanningMode: m.PlanningMode, ReplyTargetChars: m.ReplyTargetChars, ChoiceCount: m.ChoiceCount,
		SpeechSettings: m.SpeechSettings, PresentationSettings: NormalizeStoryPresentationSettings(m.PresentationSettings),
		Opening: m.Opening, ImageSettings: m.ImageSettings, CheckSettings: m.CheckSettings,
		StateSchemaPolicy: cloneStoryStateSchemaPolicy(m.StateSchemaPolicy),
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt, Branches: len(m.Branches), Events: p.EventCount, TurnCount: turnCount,
	})
}

func (s *Store) readStoryJournalLocked(storyID string) (StoryMeta, []StoryEventRecord, error) {
	release, err := s.acquireStoryReadLeaseLocked(storyID)
	if err != nil {
		return StoryMeta{}, nil, err
	}
	defer release()
	return s.readStoryConversationJournalLocked(storyID, false)
}

func (s *Store) rememberStoryReplayStats(storyID string, stats StoryJournalReplayStats) {
	if s.lastStoryReplayByStory == nil {
		s.lastStoryReplayByStory = map[string]StoryJournalReplayStats{}
	}
	s.lastStoryReplayByStory[strings.TrimSpace(storyID)] = stats
}

func (s *Store) freezeLegacyActorStateSchemaFromStateLocked(storyID string, meta *StoryMeta, state map[string]any) error {
	if meta == nil || meta.ActorStateSchema != nil {
		return nil
	}
	if data, err := os.ReadFile(s.actorStateSchemaPath(storyID)); err == nil {
		var snap ActorStateSchemaSnapshot
		if err := json.Unmarshal(data, &snap); err != nil {
			return fmt.Errorf("parse legacy frozen state schema: %w", err)
		}
		before, _ := json.Marshal(snap)
		enrichLegacyActorStateSchema(&snap, state)
		meta.ActorStateSchema = normalizeActorStateSchemaSnapshot(&snap)
		if after, _ := json.Marshal(meta.ActorStateSchema); string(before) == string(after) {
			return nil
		}
		return s.writeActorStateSchemaSnapshot(storyID, meta.ActorStateSchema)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read legacy frozen state schema: %w", err)
	}
	if strings.TrimSpace(s.novaDir) == "" {
		return nil
	}
	director := s.storyDirectorForMeta(*meta)
	if err := validateActorStateSystem(director.ActorState); err != nil {
		return fmt.Errorf("legacy story state schema requires manual migration: %w", err)
	}
	backupDir := filepath.Join(s.novaDir, "backups", "state-system-v6", time.Now().UTC().Format("20060102T150405.000000000Z"))
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(s.storyPath(storyID))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(backupDir, filepath.Base(s.storyPath(storyID))), data, 0o644); err != nil {
		return err
	}
	meta.ActorStateSchema = FreezeActorStateSchemaWithRules(director.ActorState, director.TRPGSystem, true)
	enrichLegacyActorStateSchema(meta.ActorStateSchema, state)
	return s.writeActorStateSchemaSnapshot(storyID, meta.ActorStateSchema)
}

func (s *Store) writeActorStateSchemaSnapshot(storyID string, snapshot *ActorStateSchemaSnapshot) error {
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomicBytes(s.actorStateSchemaPath(storyID), append(data, '\n'), 0o644)
}

func writeJSONL(path string, lines []any) error {
	return writeAtomicFile(path, 0o644, func(f *os.File) error {
		enc := json.NewEncoder(f)
		enc.SetEscapeHTML(false)
		for _, line := range lines {
			if err := enc.Encode(line); err != nil {
				return err
			}
		}
		return nil
	})
}

func writeAtomicBytes(path string, data []byte, mode os.FileMode) error {
	return writeAtomicFile(path, mode, func(f *os.File) error { _, err := f.Write(data); return err })
}

func writeAtomicFile(path string, mode os.FileMode, writeFn func(*os.File) error) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := errors.Join(f.Chmod(mode), writeFn(f), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return localfs.SyncDirectory(dir)
}

func mapToStruct(raw map[string]any, out any) error {
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}
