package book

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"denova/internal/portablepath"
)

// ManuscriptItemKind selects the manuscript level targeted by an insert operation.
type ManuscriptItemKind string

const (
	ManuscriptItemChapter ManuscriptItemKind = "chapter"
	ManuscriptItemSection ManuscriptItemKind = "section"
)

func (kind ManuscriptItemKind) Valid() bool {
	return kind == ManuscriptItemChapter || kind == ManuscriptItemSection
}

// InsertPosition locates a newly inserted chapter or section relative to an anchor
// or at the end of a parent container.
type InsertPosition string

const (
	InsertBefore InsertPosition = "before"
	InsertAfter  InsertPosition = "after"
	InsertAppend InsertPosition = "append"
)

func (pos InsertPosition) Valid() bool {
	return pos == InsertBefore || pos == InsertAfter || pos == InsertAppend
}

// ChapterNumberingMode controls whether chapter visible ordinals run continuously
// across volumes or restart at 1 inside each volume.
type ChapterNumberingMode string

const (
	NumberingModeAuto       ChapterNumberingMode = "auto"
	NumberingModeContinuous ChapterNumberingMode = "continuous"
	NumberingModePerVolume  ChapterNumberingMode = "per_volume"
)

func (mode ChapterNumberingMode) Valid() bool {
	return mode == "" || mode == NumberingModeAuto || mode == NumberingModeContinuous || mode == NumberingModePerVolume
}

// ManuscriptInsertOptions configures one chapter or section insertion.
type ManuscriptInsertOptions struct {
	Kind                  ManuscriptItemKind
	Title                 string
	ParentPath            string
	AnchorPath            string
	Position              InsertPosition
	ChapterFilenameFormat string
	Labels                OrdinalLabels
}

// ManuscriptMutationResult reports the exact created, deleted, and renamed paths
// produced by an insert, delete, or renumber operation.
type ManuscriptMutationResult struct {
	CreatedPath string                 `json:"created_path,omitempty"`
	DeletedPath string                 `json:"deleted_path,omitempty"`
	Renames     []ManuscriptPathRename `json:"renames"`
	BackupID    string                 `json:"backup_id,omitempty"`
}

// ManuscriptRenumberPreview describes the exact renames that ApplyRenumber will execute.
type ManuscriptRenumberPreview struct {
	Structure ChapterStructure       `json:"structure"`
	Mode      ChapterNumberingMode   `json:"mode"`
	Revision  string                 `json:"revision"`
	Renames   []ManuscriptPathRename `json:"renames"`
	plan      manuscriptMutationPlan
}

type dirRenameOp struct {
	parentOldRel string
	oldName      string
	newName      string
	depth        int
}

type headingUpdateOp struct {
	finalRelPath string
	updated      string
}

type manuscriptMutationPlan struct {
	createdRel     string
	createdIsDir   bool
	deletedRel     string
	dirOps         []dirRenameOp
	headingUpdates []headingUpdateOp
	renames        []ManuscriptPathRename
	nodesBefore    []ManuscriptNode
}

// PlanInsertManuscriptItem validates and builds a complete insert + renumber plan
// without touching disk. Callers can inspect plan.Renames to decide whether to
// save a rollback backup before calling ApplyManuscriptPlan.
func (s *Service) PlanInsertManuscriptItem(opts ManuscriptInsertOptions) (manuscriptMutationPlan, error) {
	if !opts.Kind.Valid() || !opts.Position.Valid() {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptFormat
	}
	structure, err := ReadChapterStructure(s.workspace)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if opts.Kind == ManuscriptItemSection && structure != StructureSections {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	if err := s.ensureNoManuscriptSymlinks(); err != nil {
		return manuscriptMutationPlan{}, err
	}
	nodes, err := s.ManuscriptTree()
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if strings.Contains(opts.AnchorPath, `\`) || strings.Contains(opts.ParentPath, `\`) {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	anchor := cleanRelInput(opts.AnchorPath)
	parent := cleanRelInput(opts.ParentPath)
	if opts.Position == InsertAppend {
		if anchor != "" {
			return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
		}
		if parent == "" {
			parent = "chapters"
		}
	} else {
		if anchor == "" {
			return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
		}
		derivedParent := filepath.ToSlash(filepath.Dir(filepath.FromSlash(anchor)))
		if parent != "" && parent != derivedParent {
			return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
		}
		parent = derivedParent
	}
	if !isValidManuscriptContainer(nodes, structure, opts.Kind, parent) {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}

	chapterFormat := strings.TrimSpace(opts.ChapterFilenameFormat)
	if chapterFormat == "" {
		chapterFormat = DefaultChapterFilenameFormat
	}

	plan := manuscriptMutationPlan{
		renames:     []ManuscriptPathRename{},
		nodesBefore: nodes,
	}

	if opts.Kind == ManuscriptItemSection {
		chapterNode, ok := findManuscriptNode(nodes, parent)
		if !ok || !chapterNode.Directory {
			return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
		}
		entries := make([]seqItem, 0, len(chapterNode.Children)+1)
		for _, child := range chapterNode.Children {
			if child.Directory {
				return manuscriptMutationPlan{}, fmt.Errorf("%w: %s", ErrUnsupportedStructure, child.Path)
			}
			entries = append(entries, seqItem{
				oldPath:   child.Path,
				parentRel: parent,
				oldName:   filepath.Base(child.Path),
				groupKey:  parent,
				depth:     3,
			})
		}
		insertIdx, err := resolveInsertIndex(entries, parent, anchor, opts.Position)
		if err != nil {
			return manuscriptMutationPlan{}, err
		}
		if err := s.planSequenceInsert(&plan, entries, insertIdx, seqInsertSpec{
			parentRel: parent,
			groupKey:  parent,
			depth:     3,
			hidden:    "s",
			format:    DefaultSectionFilenameFormat,
			title:     title,
			isDir:     false,
			perGroup:  false,
			labelFn:   opts.Labels.sectionLabel,
		}); err != nil {
			return manuscriptMutationPlan{}, err
		}
		return plan, s.validatePlanCollisions(plan)
	}

	// Inserting a chapter (file in chapters/volumes, directory in sections).
	chapterIsDir := structure == StructureSections
	entries, groups, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	insertIdx, err := resolveInsertIndex(entries, parent, anchor, opts.Position)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	perVolume := structure != StructureChapters && detectPerVolumeRestart(groups)
	if err := s.planSequenceInsert(&plan, entries, insertIdx, seqInsertSpec{
		parentRel: parent,
		groupKey:  parent,
		depth:     strings.Count(parent, "/") + 1,
		hidden:    "ch",
		format:    chapterFormat,
		title:     title,
		isDir:     chapterIsDir,
		perGroup:  perVolume,
		labelFn:   opts.Labels.chapterLabel,
	}); err != nil {
		return manuscriptMutationPlan{}, err
	}
	return plan, s.validatePlanCollisions(plan)
}

// PlanDeleteManuscriptItem validates deletion of a chapter, section, or volume
// under chapters/ and optionally plans sequential renumbering for remaining items.
func (s *Service) PlanDeleteManuscriptItem(relPath string, renumber bool) (manuscriptMutationPlan, error) {
	if strings.Contains(relPath, `\`) {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	target := cleanRelInput(relPath)
	if target == "" || target == "chapters" || !strings.HasPrefix(target, "chapters/") {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	absTarget, err := SafePath(s.workspace, target)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if err := s.ensureNoManuscriptSymlinks(); err != nil {
		return manuscriptMutationPlan{}, err
	}
	info, err := os.Lstat(absTarget)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return manuscriptMutationPlan{}, fmt.Errorf("%w: %s", ErrUnsupportedStructure, target)
	}
	structure, err := ReadChapterStructure(s.workspace)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	nodes, err := s.ManuscriptTree()
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if _, ok := findManuscriptNode(nodes, target); !ok {
		return manuscriptMutationPlan{}, os.ErrNotExist
	}
	plan := manuscriptMutationPlan{
		deletedRel:  target,
		renames:     []ManuscriptPathRename{},
		nodesBefore: nodes,
	}
	if !renumber {
		return plan, nil
	}

	remaining := pruneManuscriptNode(nodes, target)
	depth := strings.Count(target, "/")

	switch {
	case structure == StructureSections && depth == 3 && !info.IsDir():
		parentRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(target)))
		if parentNode, ok := findManuscriptNode(remaining, parentRel); ok {
			if err := s.planSectionsRenumber(&plan, parentNode, parentRel); err != nil {
				return manuscriptMutationPlan{}, err
			}
		}
	case structure != StructureChapters && depth == 1 && info.IsDir():
		// Deleting a volume renumbers remaining volumes and chapters (respecting
		// per-volume chapter numbering detected from the pre-delete tree).
		_, origGroups, err := collectChapterSequence(nodes, structure)
		if err != nil {
			return manuscriptMutationPlan{}, err
		}
		perVolume := detectPerVolumeRestart(origGroups)
		if err := s.planVolumesAndChaptersRenumber(&plan, remaining, structure, perVolume, false); err != nil {
			return manuscriptMutationPlan{}, err
		}
	default:
		_, origGroups, err := collectChapterSequence(nodes, structure)
		if err != nil {
			return manuscriptMutationPlan{}, err
		}
		perVolume := structure != StructureChapters && detectPerVolumeRestart(origGroups)
		if err := s.planChaptersOnlyRenumber(&plan, remaining, structure, perVolume); err != nil {
			return manuscriptMutationPlan{}, err
		}
	}
	return plan, s.validatePlanCollisions(plan)
}

// PreviewRenumber inspects chapters/ and computes an exact revision-guarded
// renumbering plan across volumes, chapters, and sections.
func (s *Service) PreviewRenumber(mode ChapterNumberingMode) (ManuscriptRenumberPreview, error) {
	if !mode.Valid() {
		return ManuscriptRenumberPreview{}, ErrInvalidManuscriptTarget
	}
	if err := s.ensureNoManuscriptSymlinks(); err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	structure, err := ReadChapterStructure(s.workspace)
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	nodes, err := s.ManuscriptTree()
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	revision, err := s.manuscriptRevision()
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	_, groups, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	resolvedMode := mode
	if structure == StructureChapters {
		resolvedMode = NumberingModeContinuous
	} else if resolvedMode == "" || resolvedMode == NumberingModeAuto {
		if detectPerVolumeRestart(groups) {
			resolvedMode = NumberingModePerVolume
		} else {
			resolvedMode = NumberingModeContinuous
		}
	}

	plan := manuscriptMutationPlan{
		renames:     []ManuscriptPathRename{},
		nodesBefore: nodes,
	}
	if structure == StructureChapters {
		if err := s.planChaptersOnlyRenumber(&plan, nodes, structure, false); err != nil {
			return ManuscriptRenumberPreview{}, err
		}
	} else {
		if err := s.planVolumesAndChaptersRenumber(&plan, nodes, structure, resolvedMode == NumberingModePerVolume, structure == StructureSections); err != nil {
			return ManuscriptRenumberPreview{}, err
		}
	}
	if err := s.validatePlanCollisions(plan); err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	return ManuscriptRenumberPreview{
		Structure: structure,
		Mode:      resolvedMode,
		Revision:  revision,
		Renames:   plan.renames,
		plan:      plan,
	}, nil
}

// NeedsBackup reports whether executing the plan removes or renames existing items.
func (plan manuscriptMutationPlan) NeedsBackup() bool {
	return plan.deletedRel != "" || len(plan.renames) > 0 || len(plan.headingUpdates) > 0
}

// NodesBefore returns the manuscript tree captured when the plan was built so
// callers can preserve empty directories prior to a version backup.
func (plan manuscriptMutationPlan) NodesBefore() []ManuscriptNode {
	return plan.nodesBefore
}

// NodesBefore returns the manuscript tree captured when the preview was built.
func (preview ManuscriptRenumberPreview) NodesBefore() []ManuscriptNode {
	return preview.plan.nodesBefore
}

// ApplyRenumber executes a validated renumbering preview atomically.
func (s *Service) ApplyRenumber(preview ManuscriptRenumberPreview) (ManuscriptMutationResult, error) {
	return s.ApplyManuscriptPlan(preview.plan)
}

// InsertManuscriptItem plans and immediately executes a chapter or section insert.
func (s *Service) InsertManuscriptItem(opts ManuscriptInsertOptions) (ManuscriptMutationResult, error) {
	plan, err := s.PlanInsertManuscriptItem(opts)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	return s.ApplyManuscriptPlan(plan)
}

// DeleteManuscriptItem plans and immediately executes a chapter, section, or volume deletion.
func (s *Service) DeleteManuscriptItem(relPath string, renumber bool) (ManuscriptMutationResult, error) {
	plan, err := s.PlanDeleteManuscriptItem(relPath, renumber)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	return s.ApplyManuscriptPlan(plan)
}

// ApplyManuscriptPlan applies deletes, two-phase bottom-up renames, creation,
// leading heading rewrites, and chapter confirmation remapping with rollback on
// any error. The caller must hold the workspace exclusive mutation lease.
func (s *Service) ApplyManuscriptPlan(plan manuscriptMutationPlan) (res ManuscriptMutationResult, err error) {
	token, err := randomHexToken(8)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	type renameUndo struct{ from, to string }
	type contentUndo struct {
		path string
		data []byte
	}
	var undoRenames []renameUndo
	var undoContents []contentUndo
	var createdAbs string
	var deletedTempAbs string

	oldStatus, err := s.readChapterStatusStore()
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	statusWritten := false

	defer func() {
		if err != nil {
			var rollbackErrs []error
			if statusWritten {
				if statusErr := s.writeChapterStatusStore(oldStatus); statusErr != nil {
					rollbackErrs = append(rollbackErrs, statusErr)
				}
			}
			for i := len(undoContents) - 1; i >= 0; i-- {
				if writeErr := os.WriteFile(undoContents[i].path, undoContents[i].data, 0o644); writeErr != nil {
					rollbackErrs = append(rollbackErrs, writeErr)
				}
			}
			if createdAbs != "" {
				if removeErr := os.RemoveAll(createdAbs); removeErr != nil {
					rollbackErrs = append(rollbackErrs, removeErr)
				}
			}
			for i := len(undoRenames) - 1; i >= 0; i-- {
				if renameErr := os.Rename(undoRenames[i].from, undoRenames[i].to); renameErr != nil {
					rollbackErrs = append(rollbackErrs, renameErr)
				}
			}
			if len(rollbackErrs) > 0 {
				err = errors.Join(append([]error{err}, rollbackErrs...)...)
			}
		} else if deletedTempAbs != "" {
			_ = os.RemoveAll(deletedTempAbs)
		}
		s.InvalidateSummary(nil, true)
	}()

	// Stage deletion in-place as a hidden sibling so rollback can move it back intact.
	if plan.deletedRel != "" {
		absDel := filepath.Join(s.workspace, filepath.FromSlash(plan.deletedRel))
		tempDel := filepath.Join(filepath.Dir(absDel), fmt.Sprintf(".denova-renumber-%s-del", token))
		if err = os.Rename(absDel, tempDel); err != nil {
			return ManuscriptMutationResult{}, err
		}
		deletedTempAbs = tempDel
		undoRenames = append(undoRenames, renameUndo{from: tempDel, to: absDel})
	}

	// Execute renames deepest-first, two-phase within each parent directory.
	batches := groupDirRenameBatches(plan.dirOps)
	tempSeq := 0
	for _, batch := range batches {
		parentAbs := filepath.Join(s.workspace, filepath.FromSlash(batch.parentOldRel))
		staged := make([]struct {
			tempAbs string
			newAbs  string
		}, 0, len(batch.ops))
		for _, op := range batch.ops {
			tempSeq++
			oldAbs := filepath.Join(parentAbs, op.oldName)
			tempAbs := filepath.Join(parentAbs, fmt.Sprintf(".denova-renumber-%s-%d", token, tempSeq))
			if err = os.Rename(oldAbs, tempAbs); err != nil {
				return ManuscriptMutationResult{}, err
			}
			undoRenames = append(undoRenames, renameUndo{from: tempAbs, to: oldAbs})
			staged = append(staged, struct {
				tempAbs string
				newAbs  string
			}{tempAbs: tempAbs, newAbs: filepath.Join(parentAbs, op.newName)})
		}
		for _, item := range staged {
			if err = os.Rename(item.tempAbs, item.newAbs); err != nil {
				return ManuscriptMutationResult{}, err
			}
			undoRenames = append(undoRenames, renameUndo{from: item.newAbs, to: item.tempAbs})
		}
	}

	if plan.createdRel != "" {
		abs := filepath.Join(s.workspace, filepath.FromSlash(plan.createdRel))
		if err = os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return ManuscriptMutationResult{}, err
		}
		if plan.createdIsDir {
			if err = os.Mkdir(abs, 0o755); err != nil {
				return ManuscriptMutationResult{}, err
			}
			createdAbs = abs
			if err = os.WriteFile(filepath.Join(abs, ".keep"), nil, 0o644); err != nil {
				return ManuscriptMutationResult{}, err
			}
		} else {
			file, openErr := os.OpenFile(abs, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if openErr != nil {
				err = openErr
				return ManuscriptMutationResult{}, err
			}
			createdAbs = abs
			if err = file.Close(); err != nil {
				return ManuscriptMutationResult{}, err
			}
		}
	}

	for _, update := range plan.headingUpdates {
		abs := filepath.Join(s.workspace, filepath.FromSlash(update.finalRelPath))
		original, readErr := os.ReadFile(abs)
		if readErr != nil {
			err = readErr
			return ManuscriptMutationResult{}, err
		}
		undoContents = append(undoContents, contentUndo{path: abs, data: original})
		if err = os.WriteFile(abs, []byte(update.updated), 0o644); err != nil {
			return ManuscriptMutationResult{}, err
		}
	}

	nextChapters, statusChanged := remapChapterStatuses(oldStatus.Chapters, plan.deletedRel, plan.renames)
	if statusChanged {
		if err = s.writeChapterStatusStore(chapterStatusStore{Version: 1, Chapters: nextChapters}); err != nil {
			return ManuscriptMutationResult{}, err
		}
		statusWritten = true
	}

	renames := plan.renames
	if renames == nil {
		renames = []ManuscriptPathRename{}
	}
	return ManuscriptMutationResult{
		CreatedPath: plan.createdRel,
		DeletedPath: plan.deletedRel,
		Renames:     renames,
	}, nil
}

type seqItem struct {
	oldPath   string
	parentRel string
	oldName   string
	groupKey  string
	depth     int
	isDir     bool
	isNew     bool
}

type seqInsertSpec struct {
	parentRel string
	groupKey  string
	depth     int
	hidden    string
	format    string
	title     string
	isDir     bool
	perGroup  bool
	labelFn   func(int) string
}

func (s *Service) planSequenceInsert(plan *manuscriptMutationPlan, existing []seqItem, insertIdx int, spec seqInsertSpec) error {
	// Appending after the very last entry never renames earlier entries, keeping
	// intentional gaps intact and avoiding unnecessary churn.
	appendingAtTail := insertIdx == len(existing)
	if spec.perGroup {
		hasFollowingInGroup := false
		for i := insertIdx; i < len(existing); i++ {
			if existing[i].groupKey == spec.groupKey {
				hasFollowingInGroup = true
				break
			}
		}
		appendingAtTail = !hasFollowingInGroup && insertIdx == len(existing)
	}
	newIsSpecial := isSpecialUnnumberedTitle(spec.title)
	siblingStyle, hasSiblingStyle := findSiblingOrdinalStyle(existing, insertIdx, spec.groupKey)

	if appendingAtTail {
		maxSort := 0
		maxVisible := 0
		hasAnyVisible := false
		allPrecedingSpecial := true
		for _, item := range existing {
			if order := chapterIndex(item.oldName); order > maxSort {
				maxSort = order
			}
			if spec.perGroup && item.groupKey != spec.groupKey {
				continue
			}
			vis, ok := extractItemVisibleOrdinal(item.oldName, item.isDir, len(existing)*2+10)
			if ok {
				hasAnyVisible = true
				allPrecedingSpecial = false
				if vis.value > maxVisible {
					maxVisible = vis.value
				}
			} else if !isSpecialUnnumberedTitle(visibleNameBase(trimExt(item.oldName, item.isDir))) {
				allPrecedingSpecial = false
			}
		}
		sortOrder := maxSort + 1
		visibleOrdinal := sortOrder
		if hasAnyVisible {
			visibleOrdinal = maxVisible + 1
		} else if allPrecedingSpecial {
			visibleOrdinal = 1
		}
		label := formatChapterLabelForNew(visibleOrdinal, siblingStyle, hasSiblingStyle, spec.labelFn)
		newName, err := formatNewManuscriptEntryName(spec.format, sortOrder, spec.title, label, newIsSpecial, spec.isDir)
		if err != nil {
			return err
		}
		// Keep bumping sortOrder only if a custom format collides with an existing sibling.
		siblingNames := map[string]bool{}
		for _, item := range existing {
			if item.parentRel == spec.parentRel {
				siblingNames[strings.ToLower(item.oldName)] = true
			}
		}
		attempted := map[string]bool{}
		for siblingNames[strings.ToLower(newName)] {
			if attempted[strings.ToLower(newName)] {
				return fmt.Errorf("%w: format cannot allocate a unique path", ErrInvalidManuscriptFormat)
			}
			attempted[strings.ToLower(newName)] = true
			sortOrder++
			visibleOrdinal++
			label = formatChapterLabelForNew(visibleOrdinal, siblingStyle, hasSiblingStyle, spec.labelFn)
			newName, err = formatNewManuscriptEntryName(spec.format, sortOrder, spec.title, label, newIsSpecial, spec.isDir)
			if err != nil {
				return err
			}
		}
		plan.createdRel = spec.parentRel + "/" + newName
		plan.createdIsDir = spec.isDir
		return nil
	}

	combined := make([]seqItem, 0, len(existing)+1)
	combined = append(combined, existing[:insertIdx]...)
	combined = append(combined, seqItem{
		parentRel: spec.parentRel,
		groupKey:  spec.groupKey,
		depth:     spec.depth,
		isDir:     spec.isDir,
		isNew:     true,
	})
	combined = append(combined, existing[insertIdx:]...)

	maxHint := len(combined)*2 + 10
	hasAnyVisibleByGroup := map[string]bool{}
	hasAnyVisibleGlobal := false
	for _, item := range existing {
		if _, ok := extractItemVisibleOrdinal(item.oldName, item.isDir, maxHint); ok {
			hasAnyVisibleGlobal = true
			hasAnyVisibleByGroup[item.groupKey] = true
		}
	}

	type plannedEntry struct {
		item              seqItem
		sortOrder         int
		visibleOrdinal    int
		oldVisibleOrdinal int
		newName           string
		hasHiddenPrefix   bool
	}
	planned := make([]plannedEntry, len(combined))
	visibleCounter := 0
	groupVisibleCounter := map[string]int{}
	groupNonSpecialBefore := map[string]int{}
	globalNonSpecialBefore := 0

	for i, item := range combined {
		sortOrder := i + 1
		if item.isNew {
			vis := 0
			if !newIsSpecial {
				if spec.perGroup {
					if hasAnyVisibleByGroup[item.groupKey] {
						groupVisibleCounter[item.groupKey]++
						vis = groupVisibleCounter[item.groupKey]
					} else {
						vis = groupNonSpecialBefore[item.groupKey] + 1
						groupVisibleCounter[item.groupKey] = vis
					}
				} else {
					if hasAnyVisibleGlobal {
						visibleCounter++
						vis = visibleCounter
					} else {
						vis = globalNonSpecialBefore + 1
						visibleCounter = vis
					}
				}
			}
			label := formatChapterLabelForNew(vis, siblingStyle, hasSiblingStyle, spec.labelFn)
			newName, err := formatNewManuscriptEntryName(spec.format, sortOrder, spec.title, label, newIsSpecial, spec.isDir)
			if err != nil {
				return err
			}
			_, _, _, _, hasHidden := splitHiddenPrefix(trimExt(newName, spec.isDir))
			planned[i] = plannedEntry{item: item, sortOrder: sortOrder, visibleOrdinal: vis, newName: newName, hasHiddenPrefix: hasHidden}
			continue
		}

		_, hasVis := extractItemVisibleOrdinal(item.oldName, item.isDir, maxHint)
		targetVis := 0
		if hasVis {
			if spec.perGroup {
				groupVisibleCounter[item.groupKey]++
				targetVis = groupVisibleCounter[item.groupKey]
			} else {
				visibleCounter++
				targetVis = visibleCounter
			}
		} else if !isSpecialUnnumberedTitle(visibleNameBase(trimExt(item.oldName, item.isDir))) {
			globalNonSpecialBefore++
			groupNonSpecialBefore[item.groupKey]++
		}
		newName, oldVis, _ := rewriteEntryName(item.oldName, item.isDir, spec.hidden, sortOrder, targetVis, false, false, maxHint)
		_, _, _, _, hasHidden := splitHiddenPrefix(trimExt(newName, item.isDir))
		planned[i] = plannedEntry{
			item:              item,
			sortOrder:         sortOrder,
			visibleOrdinal:    targetVis,
			oldVisibleOrdinal: oldVis,
			newName:           newName,
			hasHiddenPrefix:   hasHidden,
		}
	}

	// Ensure adjacent siblings inside every parent directory remain strictly ordered
	// under CompareManuscriptPaths by adding canonical hidden prefixes only when needed.
	for i := range planned {
		if i == 0 || planned[i-1].item.parentRel != planned[i].item.parentRel {
			continue
		}
		prevKey := chapterSortKeyForName(planned[i-1].newName)
		currKey := chapterSortKeyForName(planned[i].newName)
		if !prevKey.ok || !currKey.ok || prevKey.order >= currKey.order || CompareManuscriptPaths(planned[i-1].newName, planned[i].newName) >= 0 {
			parent := planned[i].item.parentRel
			for j := range planned {
				if planned[j].item.parentRel != parent {
					continue
				}
				if planned[j].item.isNew {
					if !planned[j].hasHiddenPrefix {
						planned[j].newName = fmt.Sprintf("%s%05d-%s", spec.hidden, planned[j].sortOrder, planned[j].newName)
						planned[j].hasHiddenPrefix = true
					}
					continue
				}
				forced, _, _ := rewriteEntryName(planned[j].item.oldName, planned[j].item.isDir, spec.hidden, planned[j].sortOrder, planned[j].visibleOrdinal, false, true, maxHint)
				planned[j].newName = forced
				planned[j].hasHiddenPrefix = true
			}
		}
	}

	for _, entry := range planned {
		if entry.item.isNew {
			plan.createdRel = entry.item.parentRel + "/" + entry.newName
			plan.createdIsDir = entry.item.isDir
			continue
		}
		if err := s.appendItemRename(plan, entry.item.parentRel, entry.item.parentRel, entry.item.oldName, entry.newName, entry.item.depth, entry.item.isDir, entry.oldVisibleOrdinal, entry.visibleOrdinal); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) planChaptersOnlyRenumber(plan *manuscriptMutationPlan, nodes []ManuscriptNode, structure ChapterStructure, perVolume bool) error {
	entries, _, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return err
	}
	return s.planExistingSequenceRenumber(plan, entries, "ch", perVolume, false, nil)
}

func (s *Service) planSectionsRenumber(plan *manuscriptMutationPlan, chapterNode ManuscriptNode, finalChapterRel string) error {
	entries := make([]seqItem, 0, len(chapterNode.Children))
	for _, child := range chapterNode.Children {
		if child.Directory {
			return fmt.Errorf("%w: %s", ErrUnsupportedStructure, child.Path)
		}
		entries = append(entries, seqItem{
			oldPath:   child.Path,
			parentRel: chapterNode.Path,
			oldName:   filepath.Base(child.Path),
			groupKey:  chapterNode.Path,
			depth:     3,
		})
	}
	parentFinal := map[string]string{chapterNode.Path: finalChapterRel}
	return s.planExistingSequenceRenumber(plan, entries, "s", false, false, parentFinal)
}

func (s *Service) planVolumesAndChaptersRenumber(plan *manuscriptMutationPlan, nodes []ManuscriptNode, structure ChapterStructure, perVolume bool, includeSections bool) error {
	parentFinal := map[string]string{"chapters": "chapters"}
	volEntries := make([]seqItem, 0, len(nodes))
	for _, node := range nodes {
		if !node.Directory {
			continue
		}
		volEntries = append(volEntries, seqItem{
			oldPath:   node.Path,
			parentRel: "chapters",
			oldName:   filepath.Base(node.Path),
			groupKey:  "chapters",
			depth:     1,
			isDir:     true,
		})
	}
	if err := s.planExistingSequenceRenumber(plan, volEntries, "v", false, true, parentFinal); err != nil {
		return err
	}
	for _, rename := range plan.renames {
		if rename.Directory && strings.Count(rename.From, "/") == 1 {
			parentFinal[rename.From] = rename.To
		}
	}
	for _, node := range nodes {
		if node.Directory {
			if _, exists := parentFinal[node.Path]; !exists {
				parentFinal[node.Path] = node.Path
			}
		}
	}

	chapterEntries, _, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return err
	}
	if err := s.planExistingSequenceRenumber(plan, chapterEntries, "ch", perVolume, false, parentFinal); err != nil {
		return err
	}

	if includeSections {
		chapterFinal := map[string]string{}
		for _, rename := range plan.renames {
			if rename.Directory && strings.Count(rename.From, "/") == 2 {
				chapterFinal[rename.From] = rename.To
			}
		}
		for _, vol := range nodes {
			if !vol.Directory {
				continue
			}
			for _, ch := range vol.Children {
				if !ch.Directory {
					continue
				}
				finalCh := chapterFinal[ch.Path]
				if finalCh == "" {
					finalCh = parentFinal[vol.Path] + "/" + filepath.Base(ch.Path)
				}
				if err := s.planSectionsRenumber(plan, ch, finalCh); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) planExistingSequenceRenumber(
	plan *manuscriptMutationPlan,
	entries []seqItem,
	hiddenKind string,
	perGroup bool,
	isVolume bool,
	parentFinal map[string]string,
) error {
	if len(entries) == 0 {
		return nil
	}
	maxHint := len(entries)*2 + 10
	type planned struct {
		item              seqItem
		sortOrder         int
		visibleOrdinal    int
		oldVisibleOrdinal int
		newName           string
	}
	items := make([]planned, len(entries))
	visibleCounter := 0
	groupVisibleCounter := map[string]int{}
	for i, item := range entries {
		sortOrder := i + 1
		var hasVis bool
		if isVolume {
			_, hasVis = parseVolumeVisibleOrdinal(visibleNameBase(item.oldName))
		} else {
			_, hasVis = extractItemVisibleOrdinal(item.oldName, item.isDir, maxHint)
		}
		targetVis := 0
		if hasVis {
			if perGroup {
				groupVisibleCounter[item.groupKey]++
				targetVis = groupVisibleCounter[item.groupKey]
			} else {
				visibleCounter++
				targetVis = visibleCounter
			}
		}
		newName, oldVis, _ := rewriteEntryName(item.oldName, item.isDir, hiddenKind, sortOrder, targetVis, isVolume, false, maxHint)
		items[i] = planned{
			item:              item,
			sortOrder:         sortOrder,
			visibleOrdinal:    targetVis,
			oldVisibleOrdinal: oldVis,
			newName:           newName,
		}
	}

	for i := range items {
		if i == 0 || items[i-1].item.parentRel != items[i].item.parentRel {
			continue
		}
		prevKey := chapterSortKeyForName(items[i-1].newName)
		currKey := chapterSortKeyForName(items[i].newName)
		if !prevKey.ok || !currKey.ok || prevKey.order >= currKey.order || CompareManuscriptPaths(items[i-1].newName, items[i].newName) >= 0 {
			parent := items[i].item.parentRel
			for j := range items {
				if items[j].item.parentRel != parent {
					continue
				}
				forced, _, _ := rewriteEntryName(items[j].item.oldName, items[j].item.isDir, hiddenKind, items[j].sortOrder, items[j].visibleOrdinal, isVolume, true, maxHint)
				items[j].newName = forced
			}
		}
	}

	for _, entry := range items {
		finalParent := entry.item.parentRel
		if mapped, ok := parentFinal[entry.item.parentRel]; ok && mapped != "" {
			finalParent = mapped
		}
		if err := s.appendItemRename(plan, entry.item.parentRel, finalParent, entry.item.oldName, entry.newName, entry.item.depth, entry.item.isDir, entry.oldVisibleOrdinal, entry.visibleOrdinal); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) appendItemRename(
	plan *manuscriptMutationPlan,
	oldParentRel string,
	finalParentRel string,
	oldName string,
	newName string,
	depth int,
	isDir bool,
	oldVisibleOrdinal int,
	newVisibleOrdinal int,
) error {
	oldRel := oldParentRel + "/" + oldName
	finalRel := finalParentRel + "/" + newName
	nameChanged := oldName != newName
	headingUpdated := false
	if !isDir && oldVisibleOrdinal > 0 && newVisibleOrdinal > 0 && oldVisibleOrdinal != newVisibleOrdinal {
		data, err := os.ReadFile(filepath.Join(s.workspace, filepath.FromSlash(oldRel)))
		if err != nil {
			return err
		}
		updated, changed := rewriteLeadingChapterHeading(string(data), oldVisibleOrdinal, newVisibleOrdinal, chapterDisplayTitle(oldName))
		if changed {
			headingUpdated = true
			plan.headingUpdates = append(plan.headingUpdates, headingUpdateOp{
				finalRelPath: finalRel,
				updated:      updated,
			})
		}
	}
	if nameChanged {
		plan.dirOps = append(plan.dirOps, dirRenameOp{
			parentOldRel: oldParentRel,
			oldName:      oldName,
			newName:      newName,
			depth:        depth,
		})
	}
	if nameChanged || headingUpdated {
		fromTitle := chapterDisplayTitle(oldName)
		toTitle := chapterDisplayTitle(newName)
		if isDir {
			fromTitle = manuscriptDisplayTitle(oldName)
			toTitle = manuscriptDisplayTitle(newName)
		}
		plan.renames = append(plan.renames, ManuscriptPathRename{
			From:           oldRel,
			To:             finalRel,
			FromTitle:      fromTitle,
			ToTitle:        toTitle,
			Directory:      isDir,
			HeadingUpdated: headingUpdated,
		})
	}
	return nil
}

func collectChapterSequence(nodes []ManuscriptNode, structure ChapterStructure) ([]seqItem, [][]seqItem, error) {
	entries := make([]seqItem, 0)
	groups := make([][]seqItem, 0)
	if structure == StructureChapters {
		group := make([]seqItem, 0, len(nodes))
		for _, node := range nodes {
			if node.Directory {
				return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, node.Path)
			}
			item := seqItem{
				oldPath:   node.Path,
				parentRel: "chapters",
				oldName:   filepath.Base(node.Path),
				groupKey:  "chapters",
				depth:     1,
			}
			entries = append(entries, item)
			group = append(group, item)
		}
		if len(group) > 0 {
			groups = append(groups, group)
		}
		return entries, groups, nil
	}

	for _, node := range nodes {
		if !node.Directory {
			item := seqItem{
				oldPath:   node.Path,
				parentRel: "chapters",
				oldName:   filepath.Base(node.Path),
				groupKey:  "chapters",
				depth:     1,
			}
			entries = append(entries, item)
			continue
		}
		group := make([]seqItem, 0, len(node.Children))
		for _, child := range node.Children {
			if structure == StructureVolumes && child.Directory {
				return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, child.Path)
			}
			if structure == StructureSections && child.Directory {
				for _, grandchild := range child.Children {
					if grandchild.Directory {
						return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, grandchild.Path)
					}
				}
			}
			item := seqItem{
				oldPath:   child.Path,
				parentRel: node.Path,
				oldName:   filepath.Base(child.Path),
				groupKey:  node.Path,
				depth:     2,
				isDir:     child.Directory,
			}
			entries = append(entries, item)
			group = append(group, item)
		}
		groups = append(groups, group)
	}
	return entries, groups, nil
}

func detectPerVolumeRestart(groups [][]seqItem) bool {
	numberedGroups := 0
	for _, group := range groups {
		firstOrdinal := 0
		for _, item := range group {
			if parsed, ok := extractItemVisibleOrdinal(item.oldName, item.isDir, len(group)*2+10); ok {
				firstOrdinal = parsed.value
				break
			}
		}
		if firstOrdinal == 0 {
			continue
		}
		numberedGroups++
		if numberedGroups >= 2 && firstOrdinal != 1 {
			return false
		}
	}
	return numberedGroups >= 2
}

func extractItemVisibleOrdinal(name string, isDir bool, maxNumericHint int) (parsedVisibleOrdinal, bool) {
	base := trimExt(name, isDir)
	_, hiddenOrder, _, visible, hasHidden := splitHiddenPrefix(base)
	return parseChapterVisibleOrdinal(visible, hasHidden, hiddenOrder, maxNumericHint)
}

func findSiblingOrdinalStyle(existing []seqItem, insertIdx int, groupKey string) (parsedVisibleOrdinal, bool) {
	maxHint := len(existing)*2 + 10
	check := func(idx int) (parsedVisibleOrdinal, bool) {
		if idx < 0 || idx >= len(existing) {
			return parsedVisibleOrdinal{}, false
		}
		parsed, ok := extractItemVisibleOrdinal(existing[idx].oldName, existing[idx].isDir, maxHint)
		if !ok || (parsed.kind != visibleOrdinalChinese && parsed.kind != visibleOrdinalEnglish) {
			return parsedVisibleOrdinal{}, false
		}
		return parsed, true
	}
	// Prefer the nearest numbered sibling in the same container, then across the book.
	for delta := 0; delta < len(existing); delta++ {
		for _, candidate := range []int{insertIdx + delta, insertIdx - 1 - delta} {
			if candidate >= 0 && candidate < len(existing) && existing[candidate].groupKey == groupKey {
				if parsed, ok := check(candidate); ok {
					return parsed, true
				}
			}
		}
	}
	for delta := 0; delta < len(existing); delta++ {
		for _, candidate := range []int{insertIdx + delta, insertIdx - 1 - delta} {
			if parsed, ok := check(candidate); ok {
				return parsed, true
			}
		}
	}
	return parsedVisibleOrdinal{}, false
}

func formatChapterLabelForNew(order int, sample parsedVisibleOrdinal, hasSample bool, fallback func(int) string) string {
	if order <= 0 {
		return ""
	}
	if hasSample {
		if label, ok := sample.formatLabel(order); ok {
			return label
		}
	}
	return fallback(order)
}

func resolveInsertIndex(entries []seqItem, parent, anchor string, pos InsertPosition) (int, error) {
	if pos == InsertAppend {
		lastInParent := -1
		for i, item := range entries {
			if item.parentRel == parent {
				lastInParent = i
			}
		}
		if lastInParent >= 0 {
			return lastInParent + 1, nil
		}
		// Empty parent volume sits before any later volume in reading order.
		for i, item := range entries {
			if CompareManuscriptPaths(parent, item.parentRel) < 0 {
				return i, nil
			}
		}
		return len(entries), nil
	}
	for i, item := range entries {
		if item.oldPath == anchor {
			if pos == InsertBefore {
				return i, nil
			}
			return i + 1, nil
		}
	}
	return 0, os.ErrNotExist
}

func isValidManuscriptContainer(nodes []ManuscriptNode, structure ChapterStructure, kind ManuscriptItemKind, parent string) bool {
	if parent == "" {
		return false
	}
	if kind == ManuscriptItemSection {
		node, ok := findManuscriptNode(nodes, parent)
		return ok && node.Directory && strings.Count(parent, "/") == 2
	}
	if structure == StructureChapters {
		return parent == "chapters"
	}
	if parent == "chapters" {
		// Allow inserting beside legacy loose top-level files only when such files exist.
		for _, node := range nodes {
			if !node.Directory {
				return true
			}
		}
		return false
	}
	node, ok := findManuscriptNode(nodes, parent)
	return ok && node.Directory && strings.Count(parent, "/") == 1
}

func findManuscriptNode(nodes []ManuscriptNode, target string) (ManuscriptNode, bool) {
	for _, node := range nodes {
		if node.Path == target {
			return node, true
		}
		if found, ok := findManuscriptNode(node.Children, target); ok {
			return found, true
		}
	}
	return ManuscriptNode{}, false
}

func pruneManuscriptNode(nodes []ManuscriptNode, target string) []ManuscriptNode {
	result := make([]ManuscriptNode, 0, len(nodes))
	for _, node := range nodes {
		if node.Path == target {
			continue
		}
		if len(node.Children) > 0 {
			node.Children = pruneManuscriptNode(node.Children, target)
		}
		result = append(result, node)
	}
	return result
}

func (s *Service) validatePlanCollisions(plan manuscriptMutationPlan) error {
	if plan.createdRel != "" {
		if err := portablepath.Validate(plan.createdRel); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidManuscriptFormat, err)
		}
	}
	for _, rename := range plan.renames {
		if err := portablepath.Validate(rename.To); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidManuscriptFormat, err)
		}
	}

	affectedParents := map[string]struct{}{}
	renameByParent := map[string]map[string]string{}
	for _, op := range plan.dirOps {
		affectedParents[op.parentOldRel] = struct{}{}
		if renameByParent[op.parentOldRel] == nil {
			renameByParent[op.parentOldRel] = map[string]string{}
		}
		renameByParent[op.parentOldRel][op.oldName] = op.newName
	}
	if plan.createdRel != "" {
		affectedParents[filepath.ToSlash(filepath.Dir(filepath.FromSlash(plan.createdRel)))] = struct{}{}
	}
	for parentRel := range affectedParents {
		parentAbs := filepath.Join(s.workspace, filepath.FromSlash(parentRel))
		dirEntries, err := os.ReadDir(parentAbs)
		if errors.Is(err, os.ErrNotExist) && parentRel == "chapters" {
			continue
		}
		if err != nil {
			return err
		}
		seen := map[string]string{}
		renames := renameByParent[parentRel]
		for _, entry := range dirEntries {
			name := entry.Name()
			if plan.deletedRel == parentRel+"/"+name {
				continue
			}
			if next, ok := renames[name]; ok {
				name = next
			}
			folded := strings.ToLower(name)
			if prev, clash := seen[folded]; clash {
				return fmt.Errorf("%w: %s conflicts with %s in %s", os.ErrExist, name, prev, parentRel)
			}
			seen[folded] = name
		}
		if plan.createdRel != "" && filepath.ToSlash(filepath.Dir(filepath.FromSlash(plan.createdRel))) == parentRel {
			name := filepath.Base(plan.createdRel)
			folded := strings.ToLower(name)
			if prev, clash := seen[folded]; clash {
				return fmt.Errorf("%w: %s conflicts with %s in %s", os.ErrExist, name, prev, parentRel)
			}
		}
	}
	return nil
}

func (s *Service) ensureNoManuscriptSymlinks() error {
	root := filepath.Join(s.workspace, "chapters")
	info, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: chapters", ErrUnsupportedStructure)
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			rel, _ := filepath.Rel(s.workspace, path)
			return fmt.Errorf("%w: %s", ErrUnsupportedStructure, filepath.ToSlash(rel))
		}
		return nil
	})
}

func (s *Service) manuscriptRevision() (string, error) {
	status, err := s.readChapterStatusStore()
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	statusData, _ := json.Marshal(status)
	hash.Write(statusData)
	root := filepath.Join(s.workspace, "chapters")
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if errors.Is(walkErr, os.ErrNotExist) && path == root {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(s.workspace, path)
		rel = filepath.ToSlash(rel)
		fmt.Fprintf(hash, "%s\x00%t\x00", rel, entry.IsDir())
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrUnsupportedStructure, rel)
		}
		if rel != structureFile && !isChapterTextFile(entry.Name()) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%d\x00", len(data))
		hash.Write(data)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type dirRenameBatch struct {
	depth        int
	parentOldRel string
	ops          []dirRenameOp
}

func groupDirRenameBatches(ops []dirRenameOp) []dirRenameBatch {
	if len(ops) == 0 {
		return nil
	}
	byParent := map[string]*dirRenameBatch{}
	for _, op := range ops {
		batch, ok := byParent[op.parentOldRel]
		if !ok {
			batch = &dirRenameBatch{depth: op.depth, parentOldRel: op.parentOldRel}
			byParent[op.parentOldRel] = batch
		}
		batch.ops = append(batch.ops, op)
	}
	batches := make([]dirRenameBatch, 0, len(byParent))
	for _, batch := range byParent {
		batches = append(batches, *batch)
	}
	sort.Slice(batches, func(i, j int) bool {
		if batches[i].depth != batches[j].depth {
			return batches[i].depth > batches[j].depth
		}
		return batches[i].parentOldRel < batches[j].parentOldRel
	})
	return batches
}

func remapChapterStatuses(current map[string]bool, deletedRel string, renames []ManuscriptPathRename) (map[string]bool, bool) {
	if len(current) == 0 {
		return map[string]bool{}, false
	}
	next := make(map[string]bool, len(current))
	changed := false
	for path, confirmed := range current {
		if deletedRel != "" && (path == deletedRel || strings.HasPrefix(path, deletedRel+"/")) {
			changed = true
			continue
		}
		mapped := RemapManuscriptPath(path, renames)
		if mapped != path {
			changed = true
		}
		if confirmed {
			next[mapped] = true
		}
	}
	return next, changed
}

func cleanRelInput(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return strings.TrimSuffix(filepath.ToSlash(filepath.Clean(filepath.FromSlash(trimmed))), "/")
}

func trimExt(name string, isDir bool) string {
	if isDir {
		return name
	}
	return strings.TrimSuffix(name, filepath.Ext(name))
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
