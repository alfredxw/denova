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

type ManuscriptItemKind string

const (
	ManuscriptItemChapter ManuscriptItemKind = "chapter"
	ManuscriptItemSection ManuscriptItemKind = "section"
)

func (k ManuscriptItemKind) Valid() bool { return k == ManuscriptItemChapter || k == ManuscriptItemSection }

type InsertPosition string

const (
	InsertBefore InsertPosition = "before"
	InsertAfter  InsertPosition = "after"
	InsertAppend InsertPosition = "append"
)

func (p InsertPosition) Valid() bool { return p == InsertBefore || p == InsertAfter || p == InsertAppend }

type ChapterNumberingMode string

const (
	NumberingModeAuto       ChapterNumberingMode = "auto"
	NumberingModeContinuous ChapterNumberingMode = "continuous"
	NumberingModePerVolume  ChapterNumberingMode = "per_volume"
)

func (m ChapterNumberingMode) Valid() bool {
	return m == "" || m == NumberingModeAuto || m == NumberingModeContinuous || m == NumberingModePerVolume
}

type ManuscriptInsertOptions struct {
	Kind                  ManuscriptItemKind
	Title                 string
	ParentPath            string
	AnchorPath            string
	Position              InsertPosition
	ChapterFilenameFormat string
	Labels                OrdinalLabels
}

type ManuscriptMutationResult struct {
	CreatedPath string                 `json:"created_path,omitempty"`
	DeletedPath string                 `json:"deleted_path,omitempty"`
	Renames     []ManuscriptPathRename `json:"renames"`
	BackupID    string                 `json:"backup_id,omitempty"`
}

type ManuscriptRenumberPreview struct {
	Structure ChapterStructure       `json:"structure"`
	Mode      ChapterNumberingMode   `json:"mode"`
	Revision  string                 `json:"revision"`
	Renames   []ManuscriptPathRename `json:"renames"`
	plan      manuscriptMutationPlan
}

type dirRenameOp struct {
	parentOldRel, oldName, newName string
	depth                          int
}

type headingUpdateOp struct{ finalRelPath, updated string }

type manuscriptMutationPlan struct {
	createdRel, deletedRel string
	createdIsDir           bool
	dirOps                 []dirRenameOp
	headingUpdates         []headingUpdateOp
	renames                []ManuscriptPathRename
	nodesBefore            []ManuscriptNode
}

func (p manuscriptMutationPlan) NeedsBackup() bool {
	return p.deletedRel != "" || len(p.renames) > 0 || len(p.headingUpdates) > 0
}
func (p manuscriptMutationPlan) NodesBefore() []ManuscriptNode      { return p.nodesBefore }
func (p ManuscriptRenumberPreview) NodesBefore() []ManuscriptNode   { return p.plan.nodesBefore }
func (s *Service) ApplyRenumber(p ManuscriptRenumberPreview) (ManuscriptMutationResult, error) {
	return s.ApplyManuscriptPlan(p.plan)
}

func (s *Service) InsertManuscriptItem(opts ManuscriptInsertOptions) (ManuscriptMutationResult, error) {
	plan, err := s.PlanInsertManuscriptItem(opts)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	return s.ApplyManuscriptPlan(plan)
}

func (s *Service) DeleteManuscriptItem(relPath string, renumber bool) (ManuscriptMutationResult, error) {
	plan, err := s.PlanDeleteManuscriptItem(relPath, renumber)
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	return s.ApplyManuscriptPlan(plan)
}

func (s *Service) PlanInsertManuscriptItem(opts ManuscriptInsertOptions) (manuscriptMutationPlan, error) {
	if !opts.Kind.Valid() || !opts.Position.Valid() {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	title := strings.TrimSpace(opts.Title)
	if title == "" {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptFormat
	}
	structure, nodes, err := s.loadManuscriptForPlanning()
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if opts.Kind == ManuscriptItemSection && structure != StructureSections {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	if strings.Contains(opts.AnchorPath, `\`) || strings.Contains(opts.ParentPath, `\`) {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}
	anchor, parent := cleanRelInput(opts.AnchorPath), cleanRelInput(opts.ParentPath)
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
		derived := filepath.ToSlash(filepath.Dir(filepath.FromSlash(anchor)))
		if parent != "" && parent != derived {
			return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
		}
		parent = derived
	}
	if !isValidManuscriptContainer(nodes, structure, opts.Kind, parent) {
		return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
	}

	plan := manuscriptMutationPlan{renames: []ManuscriptPathRename{}, nodesBefore: nodes}
	var entries []seqItem
	var spec seqPlanSpec
	if opts.Kind == ManuscriptItemSection {
		chapterNode, ok := findManuscriptNode(nodes, parent)
		if !ok || !chapterNode.Directory {
			return manuscriptMutationPlan{}, ErrInvalidManuscriptTarget
		}
		if entries, err = collectSectionSequence(chapterNode); err != nil {
			return manuscriptMutationPlan{}, err
		}
		spec = seqPlanSpec{hidden: "s", insert: &seqInsertSpec{
			parentRel: parent, groupKey: parent, depth: 3,
			format: DefaultSectionFilenameFormat, title: title, labelFn: opts.Labels.sectionLabel,
		}}
	} else {
		chapterFormat := firstNonEmptyText(opts.ChapterFilenameFormat, DefaultChapterFilenameFormat)
		var groups [][]seqItem
		if entries, groups, err = collectChapterSequence(nodes, structure); err != nil {
			return manuscriptMutationPlan{}, err
		}
		spec = seqPlanSpec{
			hidden: "ch", perGroup: structure != StructureChapters && detectPerVolumeRestart(groups),
			insert: &seqInsertSpec{
				parentRel: parent, groupKey: parent, depth: strings.Count(parent, "/") + 1,
				format: chapterFormat, title: title, isDir: structure == StructureSections, labelFn: opts.Labels.chapterLabel,
			},
		}
	}
	if spec.insert.idx, err = resolveInsertIndex(entries, parent, anchor, opts.Position); err != nil {
		return manuscriptMutationPlan{}, err
	}
	if err := s.planSequence(&plan, entries, spec); err != nil {
		return manuscriptMutationPlan{}, err
	}
	return plan, s.validatePlanCollisions(plan)
}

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
	structure, nodes, err := s.loadManuscriptForPlanning()
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	info, err := os.Lstat(absTarget)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return manuscriptMutationPlan{}, fmt.Errorf("%w: %s", ErrUnsupportedStructure, target)
	}
	if _, ok := findManuscriptNode(nodes, target); !ok {
		return manuscriptMutationPlan{}, os.ErrNotExist
	}
	plan := manuscriptMutationPlan{deletedRel: target, renames: []ManuscriptPathRename{}, nodesBefore: nodes}
	if !renumber {
		return plan, nil
	}
	remaining := pruneManuscriptNode(nodes, target)
	depth := strings.Count(target, "/")
	if structure == StructureSections && depth == 3 && !info.IsDir() {
		parentRel := filepath.ToSlash(filepath.Dir(filepath.FromSlash(target)))
		if parentNode, ok := findManuscriptNode(remaining, parentRel); ok {
			if err := s.planSectionsRenumber(&plan, parentNode, parentRel); err != nil {
				return manuscriptMutationPlan{}, err
			}
		}
		return plan, s.validatePlanCollisions(plan)
	}
	_, origGroups, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return manuscriptMutationPlan{}, err
	}
	includeVolumes := structure != StructureChapters && depth == 1 && info.IsDir()
	perVol := structure != StructureChapters && detectPerVolumeRestart(origGroups)
	if err := s.planTreeRenumber(&plan, remaining, structure, perVol, includeVolumes, false); err != nil {
		return manuscriptMutationPlan{}, err
	}
	return plan, s.validatePlanCollisions(plan)
}

func (s *Service) PreviewRenumber(mode ChapterNumberingMode) (ManuscriptRenumberPreview, error) {
	if !mode.Valid() {
		return ManuscriptRenumberPreview{}, ErrInvalidManuscriptTarget
	}
	structure, nodes, err := s.loadManuscriptForPlanning()
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	revision, _, err := s.hashManuscript(false)
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	_, groups, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	resolved := mode
	if structure == StructureChapters {
		resolved = NumberingModeContinuous
	} else if resolved == "" || resolved == NumberingModeAuto {
		resolved = NumberingModeContinuous
		if detectPerVolumeRestart(groups) {
			resolved = NumberingModePerVolume
		}
	}
	plan := manuscriptMutationPlan{renames: []ManuscriptPathRename{}, nodesBefore: nodes}
	if err := s.planTreeRenumber(&plan, nodes, structure, resolved == NumberingModePerVolume, structure != StructureChapters, structure == StructureSections); err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	if err := s.validatePlanCollisions(plan); err != nil {
		return ManuscriptRenumberPreview{}, err
	}
	return ManuscriptRenumberPreview{Structure: structure, Mode: resolved, Revision: revision, Renames: plan.renames, plan: plan}, nil
}

func (s *Service) loadManuscriptForPlanning() (ChapterStructure, []ManuscriptNode, error) {
	if err := s.ensureNoManuscriptSymlinks(); err != nil {
		return "", nil, err
	}
	structure, err := ReadChapterStructure(s.workspace)
	if err != nil {
		return "", nil, err
	}
	nodes, err := s.ManuscriptTree()
	return structure, nodes, err
}

func (s *Service) ApplyManuscriptPlan(plan manuscriptMutationPlan) (res ManuscriptMutationResult, err error) {
	var buf [8]byte
	if _, err = rand.Read(buf[:]); err != nil {
		return ManuscriptMutationResult{}, err
	}
	token := hex.EncodeToString(buf[:])
	type renameUndo struct{ from, to string }
	type contentUndo struct {
		path string
		data []byte
	}
	var undoRenames []renameUndo
	var undoContents []contentUndo
	var createdAbs, deletedTempAbs string
	oldStatus, err := s.readChapterStatusStore()
	if err != nil {
		return ManuscriptMutationResult{}, err
	}
	statusWritten := false

	defer func() {
		if err != nil {
			var rb []error
			if statusWritten {
				if e := s.writeChapterStatusStore(oldStatus); e != nil {
					rb = append(rb, e)
				}
			}
			for i := len(undoContents) - 1; i >= 0; i-- {
				if e := os.WriteFile(undoContents[i].path, undoContents[i].data, 0o644); e != nil {
					rb = append(rb, e)
				}
			}
			if createdAbs != "" {
				if e := os.RemoveAll(createdAbs); e != nil {
					rb = append(rb, e)
				}
			}
			for i := len(undoRenames) - 1; i >= 0; i-- {
				if e := os.Rename(undoRenames[i].from, undoRenames[i].to); e != nil {
					rb = append(rb, e)
				}
			}
			if len(rb) > 0 {
				err = errors.Join(append([]error{err}, rb...)...)
			}
		} else if deletedTempAbs != "" {
			_ = os.RemoveAll(deletedTempAbs)
		}
		s.InvalidateSummary(nil, true)
	}()

	if plan.deletedRel != "" {
		absDel := filepath.Join(s.workspace, filepath.FromSlash(plan.deletedRel))
		tempDel := filepath.Join(filepath.Dir(absDel), fmt.Sprintf(".denova-renumber-%s-del", token))
		if err = os.Rename(absDel, tempDel); err != nil {
			return ManuscriptMutationResult{}, err
		}
		deletedTempAbs = tempDel
		undoRenames = append(undoRenames, renameUndo{tempDel, absDel})
	}

	tempSeq := 0
	for _, batch := range groupDirRenameBatches(plan.dirOps) {
		parentAbs := filepath.Join(s.workspace, filepath.FromSlash(batch.parentOldRel))
		staged := make([]renameUndo, 0, len(batch.ops))
		for _, op := range batch.ops {
			tempSeq++
			oldAbs := filepath.Join(parentAbs, op.oldName)
			tempAbs := filepath.Join(parentAbs, fmt.Sprintf(".denova-renumber-%s-%d", token, tempSeq))
			if err = os.Rename(oldAbs, tempAbs); err != nil {
				return ManuscriptMutationResult{}, err
			}
			undoRenames = append(undoRenames, renameUndo{tempAbs, oldAbs})
			staged = append(staged, renameUndo{tempAbs, filepath.Join(parentAbs, op.newName)})
		}
		for _, item := range staged {
			if err = os.Rename(item.from, item.to); err != nil {
				return ManuscriptMutationResult{}, err
			}
			undoRenames = append(undoRenames, renameUndo{item.to, item.from})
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
		undoContents = append(undoContents, contentUndo{abs, original})
		if err = os.WriteFile(abs, []byte(update.updated), 0o644); err != nil {
			return ManuscriptMutationResult{}, err
		}
	}

	if nextChapters, changed := remapChapterStatuses(oldStatus.Chapters, plan.deletedRel, plan.renames); changed {
		if err = s.writeChapterStatusStore(chapterStatusStore{Version: 1, Chapters: nextChapters}); err != nil {
			return ManuscriptMutationResult{}, err
		}
		statusWritten = true
	}
	renames := plan.renames
	if renames == nil {
		renames = []ManuscriptPathRename{}
	}
	return ManuscriptMutationResult{CreatedPath: plan.createdRel, DeletedPath: plan.deletedRel, Renames: renames}, nil
}

type seqItem struct {
	oldPath, parentRel, oldName, groupKey string
	depth                                 int
	isDir, isNew                          bool
}

type seqInsertSpec struct {
	idx                                int
	parentRel, groupKey, format, title string
	depth                              int
	isDir                              bool
	labelFn                            func(int) string
}

type seqPlanSpec struct {
	hidden      string
	perGroup    bool
	isVolume    bool
	parentFinal map[string]string
	insert      *seqInsertSpec
}

// planSequence is the single unified sequence planner shared by chapter/section
// insert, delete-renumber, and full-tree renumber operations.
func (s *Service) planSequence(plan *manuscriptMutationPlan, existing []seqItem, spec seqPlanSpec) error {
	if spec.insert != nil {
		ins := spec.insert
		appendingAtTail := ins.idx == len(existing)
		if spec.perGroup && appendingAtTail {
			for i := ins.idx; i < len(existing); i++ {
				if existing[i].groupKey == ins.groupKey {
					appendingAtTail = false
					break
				}
			}
		}
		if appendingAtTail {
			return planTailAppend(plan, existing, spec.perGroup, *ins)
		}
	}
	if len(existing) == 0 && spec.insert == nil {
		return nil
	}

	items := existing
	var newIsSpecial, hasSiblingStyle bool
	var siblingStyle parsedVisibleOrdinal
	if spec.insert != nil {
		ins := spec.insert
		newIsSpecial = isSpecialUnnumberedTitle(ins.title)
		siblingStyle, hasSiblingStyle = findSiblingOrdinalStyle(existing, ins.idx, ins.groupKey)
		items = make([]seqItem, 0, len(existing)+1)
		items = append(items, existing[:ins.idx]...)
		items = append(items, seqItem{parentRel: ins.parentRel, groupKey: ins.groupKey, depth: ins.depth, isDir: ins.isDir, isNew: true})
		items = append(items, existing[ins.idx:]...)
	}

	maxHint := len(items)*2 + 10
	hasAnyVisibleGlobal, hasAnyVisibleByGroup := false, map[string]bool{}
	if spec.insert != nil {
		for _, item := range existing {
			if _, ok := extractItemVisibleOrdinal(item.oldName, item.isDir, maxHint); ok {
				hasAnyVisibleGlobal, hasAnyVisibleByGroup[item.groupKey] = true, true
			}
		}
	}

	type plannedEntry struct {
		item                                     seqItem
		sortOrder, visibleOrdinal, oldVisOrdinal int
		newName                                  string
		hasHiddenPrefix                          bool
	}
	planned := make([]plannedEntry, len(items))
	visibleCounter, globalNonSpecial := 0, 0
	groupVisible, groupNonSpecial := map[string]int{}, map[string]int{}

	for i, item := range items {
		sortOrder := i + 1
		if item.isNew {
			vis := 0
			if !newIsSpecial {
				switch {
				case spec.perGroup && hasAnyVisibleByGroup[item.groupKey]:
					groupVisible[item.groupKey]++
					vis = groupVisible[item.groupKey]
				case spec.perGroup:
					vis = groupNonSpecial[item.groupKey] + 1
					groupVisible[item.groupKey] = vis
				case hasAnyVisibleGlobal:
					visibleCounter++
					vis = visibleCounter
				default:
					vis = globalNonSpecial + 1
					visibleCounter = vis
				}
			}
			label := formatChapterLabelForNew(vis, siblingStyle, hasSiblingStyle, spec.insert.labelFn)
			newName, err := formatNewManuscriptEntryName(spec.insert.format, sortOrder, spec.insert.title, label, newIsSpecial, item.isDir)
			if err != nil {
				return err
			}
			_, _, _, _, hasHidden := splitHiddenPrefix(trimExt(newName, item.isDir))
			planned[i] = plannedEntry{item: item, sortOrder: sortOrder, visibleOrdinal: vis, newName: newName, hasHiddenPrefix: hasHidden}
			continue
		}

		var hasVis bool
		if spec.isVolume {
			_, hasVis = parseVolumeVisibleOrdinal(visibleNameBase(item.oldName))
		} else {
			_, hasVis = extractItemVisibleOrdinal(item.oldName, item.isDir, maxHint)
		}
		targetVis := 0
		if hasVis {
			if spec.perGroup {
				groupVisible[item.groupKey]++
				targetVis = groupVisible[item.groupKey]
			} else {
				visibleCounter++
				targetVis = visibleCounter
			}
		} else if !spec.isVolume && !isSpecialUnnumberedTitle(visibleNameBase(trimExt(item.oldName, item.isDir))) {
			globalNonSpecial++
			groupNonSpecial[item.groupKey]++
		}
		newName, oldVis, _ := rewriteEntryName(item.oldName, item.isDir, spec.hidden, sortOrder, targetVis, spec.isVolume, false, maxHint)
		_, _, _, _, hasHidden := splitHiddenPrefix(trimExt(newName, item.isDir))
		planned[i] = plannedEntry{item: item, sortOrder: sortOrder, visibleOrdinal: targetVis, oldVisOrdinal: oldVis, newName: newName, hasHiddenPrefix: hasHidden}
	}

	// Ensure adjacent siblings stay strictly ordered under CompareManuscriptPaths.
	for i := 1; i < len(planned); i++ {
		if planned[i-1].item.parentRel != planned[i].item.parentRel {
			continue
		}
		prevKey, currKey := chapterSortKeyForName(planned[i-1].newName), chapterSortKeyForName(planned[i].newName)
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
				planned[j].newName, _, _ = rewriteEntryName(planned[j].item.oldName, planned[j].item.isDir, spec.hidden, planned[j].sortOrder, planned[j].visibleOrdinal, spec.isVolume, true, maxHint)
				planned[j].hasHiddenPrefix = true
			}
		}
	}

	for _, e := range planned {
		if e.item.isNew {
			plan.createdRel, plan.createdIsDir = e.item.parentRel+"/"+e.newName, e.item.isDir
			continue
		}
		finalParent := firstNonEmptyText(spec.parentFinal[e.item.parentRel], e.item.parentRel)
		if err := s.appendItemRename(plan, e.item.parentRel, finalParent, e.item.oldName, e.newName, e.item.depth, e.item.isDir, e.oldVisOrdinal, e.visibleOrdinal); err != nil {
			return err
		}
	}
	return nil
}

func planTailAppend(plan *manuscriptMutationPlan, existing []seqItem, perGroup bool, ins seqInsertSpec) error {
	newIsSpecial := isSpecialUnnumberedTitle(ins.title)
	siblingStyle, hasSiblingStyle := findSiblingOrdinalStyle(existing, ins.idx, ins.groupKey)
	maxSort, maxVisible, hasAnyVisible, allPrecedingSpecial := 0, 0, false, true
	for _, item := range existing {
		maxSort = max(maxSort, chapterIndex(item.oldName))
		if perGroup && item.groupKey != ins.groupKey {
			continue
		}
		if vis, ok := extractItemVisibleOrdinal(item.oldName, item.isDir, len(existing)*2+10); ok {
			hasAnyVisible, allPrecedingSpecial, maxVisible = true, false, max(maxVisible, vis.value)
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
	siblingNames := map[string]bool{}
	for _, item := range existing {
		if item.parentRel == ins.parentRel {
			siblingNames[strings.ToLower(item.oldName)] = true
		}
	}
	attempted := map[string]bool{}
	for {
		label := formatChapterLabelForNew(visibleOrdinal, siblingStyle, hasSiblingStyle, ins.labelFn)
		newName, err := formatNewManuscriptEntryName(ins.format, sortOrder, ins.title, label, newIsSpecial, ins.isDir)
		if err != nil {
			return err
		}
		lower := strings.ToLower(newName)
		if !siblingNames[lower] {
			plan.createdRel, plan.createdIsDir = ins.parentRel+"/"+newName, ins.isDir
			return nil
		}
		if attempted[lower] {
			return fmt.Errorf("%w: format cannot allocate a unique path", ErrInvalidManuscriptFormat)
		}
		attempted[lower] = true
		sortOrder++
		visibleOrdinal++
	}
}

func (s *Service) planTreeRenumber(plan *manuscriptMutationPlan, nodes []ManuscriptNode, structure ChapterStructure, perVolume, includeVolumes, includeSections bool) error {
	parentFinal := map[string]string{"chapters": "chapters"}
	if includeVolumes {
		volEntries := make([]seqItem, 0, len(nodes))
		for _, node := range nodes {
			if node.Directory {
				volEntries = append(volEntries, seqItem{oldPath: node.Path, parentRel: "chapters", oldName: filepath.Base(node.Path), groupKey: "chapters", depth: 1, isDir: true})
			}
		}
		if err := s.planSequence(plan, volEntries, seqPlanSpec{hidden: "v", isVolume: true, parentFinal: parentFinal}); err != nil {
			return err
		}
		for _, r := range plan.renames {
			if r.Directory && strings.Count(r.From, "/") == 1 {
				parentFinal[r.From] = r.To
			}
		}
		for _, node := range nodes {
			if node.Directory && parentFinal[node.Path] == "" {
				parentFinal[node.Path] = node.Path
			}
		}
	}
	chapterEntries, _, err := collectChapterSequence(nodes, structure)
	if err != nil {
		return err
	}
	if err := s.planSequence(plan, chapterEntries, seqPlanSpec{hidden: "ch", perGroup: perVolume, parentFinal: parentFinal}); err != nil {
		return err
	}
	if includeSections {
		chapterFinal := map[string]string{}
		for _, r := range plan.renames {
			if r.Directory && strings.Count(r.From, "/") == 2 {
				chapterFinal[r.From] = r.To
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
				finalCh := firstNonEmptyText(chapterFinal[ch.Path], parentFinal[vol.Path]+"/"+filepath.Base(ch.Path))
				if err := s.planSectionsRenumber(plan, ch, finalCh); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Service) planSectionsRenumber(plan *manuscriptMutationPlan, chapterNode ManuscriptNode, finalChapterRel string) error {
	entries, err := collectSectionSequence(chapterNode)
	if err != nil {
		return err
	}
	return s.planSequence(plan, entries, seqPlanSpec{hidden: "s", parentFinal: map[string]string{chapterNode.Path: finalChapterRel}})
}

func collectSectionSequence(chapterNode ManuscriptNode) ([]seqItem, error) {
	entries := make([]seqItem, 0, len(chapterNode.Children))
	for _, child := range chapterNode.Children {
		if child.Directory {
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, child.Path)
		}
		entries = append(entries, seqItem{oldPath: child.Path, parentRel: chapterNode.Path, oldName: filepath.Base(child.Path), groupKey: chapterNode.Path, depth: 3})
	}
	return entries, nil
}

func (s *Service) appendItemRename(plan *manuscriptMutationPlan, oldParentRel, finalParentRel, oldName, newName string, depth int, isDir bool, oldVis, newVis int) error {
	oldRel, finalRel := oldParentRel+"/"+oldName, finalParentRel+"/"+newName
	nameChanged, headingUpdated := oldName != newName, false
	if !isDir && oldVis > 0 && newVis > 0 && oldVis != newVis {
		data, err := os.ReadFile(filepath.Join(s.workspace, filepath.FromSlash(oldRel)))
		if err != nil {
			return err
		}
		if updated, changed := rewriteLeadingChapterHeading(string(data), oldVis, newVis, chapterDisplayTitle(oldName)); changed {
			headingUpdated = true
			plan.headingUpdates = append(plan.headingUpdates, headingUpdateOp{finalRel, updated})
		}
	}
	if nameChanged {
		plan.dirOps = append(plan.dirOps, dirRenameOp{oldParentRel, oldName, newName, depth})
	}
	if nameChanged || headingUpdated {
		fromTitle, toTitle := chapterDisplayTitle(oldName), chapterDisplayTitle(newName)
		if isDir {
			fromTitle, toTitle = manuscriptDisplayTitle(oldName), manuscriptDisplayTitle(newName)
		}
		plan.renames = append(plan.renames, ManuscriptPathRename{
			From: oldRel, To: finalRel, FromTitle: fromTitle, ToTitle: toTitle, Directory: isDir, HeadingUpdated: headingUpdated,
		})
	}
	return nil
}

func collectChapterSequence(nodes []ManuscriptNode, structure ChapterStructure) ([]seqItem, [][]seqItem, error) {
	entries, groups := []seqItem{}, [][]seqItem{}
	if structure == StructureChapters {
		group := make([]seqItem, 0, len(nodes))
		for _, node := range nodes {
			if node.Directory {
				return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, node.Path)
			}
			item := seqItem{oldPath: node.Path, parentRel: "chapters", oldName: filepath.Base(node.Path), groupKey: "chapters", depth: 1}
			entries, group = append(entries, item), append(group, item)
		}
		if len(group) > 0 {
			groups = append(groups, group)
		}
		return entries, groups, nil
	}
	for _, node := range nodes {
		if !node.Directory {
			entries = append(entries, seqItem{oldPath: node.Path, parentRel: "chapters", oldName: filepath.Base(node.Path), groupKey: "chapters", depth: 1})
			continue
		}
		group := make([]seqItem, 0, len(node.Children))
		for _, child := range node.Children {
			if structure == StructureVolumes && child.Directory {
				return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, child.Path)
			}
			if structure == StructureSections && child.Directory {
				for _, gc := range child.Children {
					if gc.Directory {
						return nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedStructure, gc.Path)
					}
				}
			}
			item := seqItem{oldPath: child.Path, parentRel: node.Path, oldName: filepath.Base(child.Path), groupKey: node.Path, depth: 2, isDir: child.Directory}
			entries, group = append(entries, item), append(group, item)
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
	_, hiddenOrder, _, visible, hasHidden := splitHiddenPrefix(trimExt(name, isDir))
	return parseChapterVisibleOrdinal(visible, hasHidden, hiddenOrder, maxNumericHint)
}

func findSiblingOrdinalStyle(existing []seqItem, insertIdx int, groupKey string) (parsedVisibleOrdinal, bool) {
	maxHint := len(existing)*2 + 10
	for _, sameGroup := range []bool{true, false} {
		for delta := 0; delta < len(existing); delta++ {
			for _, candidate := range []int{insertIdx + delta, insertIdx - 1 - delta} {
				if candidate < 0 || candidate >= len(existing) || (sameGroup && existing[candidate].groupKey != groupKey) {
					continue
				}
				if parsed, ok := extractItemVisibleOrdinal(existing[candidate].oldName, existing[candidate].isDir, maxHint); ok &&
					(parsed.kind == visibleOrdinalChinese || parsed.kind == visibleOrdinalEnglish) {
					return parsed, true
				}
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
		last := -1
		for i, item := range entries {
			if item.parentRel == parent {
				last = i
			}
		}
		if last >= 0 {
			return last + 1, nil
		}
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
	out := make([]ManuscriptNode, 0, len(nodes))
	for _, node := range nodes {
		if node.Path == target {
			continue
		}
		if len(node.Children) > 0 {
			node.Children = pruneManuscriptNode(node.Children, target)
		}
		out = append(out, node)
	}
	return out
}

func (s *Service) validatePlanCollisions(plan manuscriptMutationPlan) error {
	if plan.createdRel != "" {
		if err := portablepath.Validate(plan.createdRel); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidManuscriptFormat, err)
		}
	}
	for _, r := range plan.renames {
		if err := portablepath.Validate(r.To); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidManuscriptFormat, err)
		}
	}
	affectedParents, renameByParent := map[string]struct{}{}, map[string]map[string]string{}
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
		entries, err := os.ReadDir(filepath.Join(s.workspace, filepath.FromSlash(parentRel)))
		if errors.Is(err, os.ErrNotExist) && parentRel == "chapters" {
			continue
		}
		if err != nil {
			return err
		}
		seen, renames := map[string]string{}, renameByParent[parentRel]
		for _, entry := range entries {
			name := entry.Name()
			if plan.deletedRel == parentRel+"/"+name {
				continue
			}
			if next, ok := renames[name]; ok {
				name = next
			}
			if prev, clash := seen[strings.ToLower(name)]; clash {
				return fmt.Errorf("%w: %s conflicts with %s in %s", os.ErrExist, name, prev, parentRel)
			}
			seen[strings.ToLower(name)] = name
		}
		if plan.createdRel != "" && filepath.ToSlash(filepath.Dir(filepath.FromSlash(plan.createdRel))) == parentRel {
			name := filepath.Base(plan.createdRel)
			if prev, clash := seen[strings.ToLower(name)]; clash {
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

func (s *Service) hashManuscript(strict bool) (string, chapterStatusStore, error) {
	status, err := s.readChapterStatusStore()
	if err != nil {
		return "", chapterStatusStore{}, err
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
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s", ErrUnsupportedStructure, rel)
		}
		if entry.IsDir() {
			if strict && (strings.Count(rel, "/") > 2 || (strings.HasPrefix(entry.Name(), ".") && rel != "chapters")) {
				return fmt.Errorf("%w: %s", ErrUnsupportedStructure, rel)
			}
			return nil
		}
		if strict {
			allowed := entry.Type().IsRegular() && (rel == structureFile || entry.Name() == ".keep" || (!strings.HasPrefix(entry.Name(), ".") && isChapterTextFile(entry.Name())))
			if !allowed {
				return fmt.Errorf("%w: %s", ErrUnsupportedStructure, rel)
			}
		} else if rel != structureFile && !isChapterTextFile(entry.Name()) {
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
		return "", chapterStatusStore{}, err
	}
	return hex.EncodeToString(hash.Sum(nil)), status, nil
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
		b := byParent[op.parentOldRel]
		if b == nil {
			b = &dirRenameBatch{depth: op.depth, parentOldRel: op.parentOldRel}
			byParent[op.parentOldRel] = b
		}
		b.ops = append(b.ops, op)
	}
	batches := make([]dirRenameBatch, 0, len(byParent))
	for _, b := range byParent {
		batches = append(batches, *b)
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
	next, changed := make(map[string]bool, len(current)), false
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
