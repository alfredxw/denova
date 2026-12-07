package versions

import (
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

func (s *Service) pruneTurnRefsLocked(repo *git.Repository, retention int) int {
	if retention <= 0 {
		return 0
	}
	refs, err := repo.References()
	if err != nil {
		return 0
	}
	type turnRef struct {
		name      plumbing.ReferenceName
		runID     string
		createdAt int64
	}
	var list []turnRef
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		name := string(ref.Name())
		if !strings.HasPrefix(name, turnRefPrefix) || ref.Type() != plumbing.HashReference {
			return nil
		}
		var ts int64
		if c, cErr := repo.CommitObject(ref.Hash()); cErr == nil {
			ts = c.Author.When.UnixNano()
		}
		list = append(list, turnRef{
			name:      ref.Name(),
			runID:     strings.TrimPrefix(name, turnRefPrefix),
			createdAt: ts,
		})
		return nil
	})
	refs.Close()
	if len(list) <= retention {
		return 0
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].createdAt == list[j].createdAt {
			return list[i].runID > list[j].runID
		}
		return list[i].createdAt > list[j].createdAt
	})
	pruned := 0
	dismissed := s.loadDismissedSet()
	dismissedDirty := false
	for _, item := range list[retention:] {
		if err := repo.Storer.RemoveReference(item.name); err == nil {
			pruned++
			if dismissed[item.runID] {
				delete(dismissed, item.runID)
				dismissedDirty = true
			}
		}
	}
	if dismissedDirty {
		_ = s.saveDismissedSet(dismissed)
	}
	return pruned
}

// enforceHistoryRetentionLocked trims expired non-manual commits beyond
// settings.Retention while preserving every manual commit and refs/denova/current.
func (s *Service) enforceHistoryRetentionLocked(repo *git.Repository, settings VersionAutoSettings) {
	retention := settings.Retention
	if retention <= 0 {
		return
	}
	headHash, err := versionHistoryHeadHash(repo)
	if err != nil {
		return
	}
	currentHash, _ := versionCurrentHeadHash(repo)

	var chain []*object.Commit
	curr, err := repo.CommitObject(headHash)
	if err != nil {
		return
	}
	autoCount := 0
	for curr != nil {
		chain = append(chain, curr)
		_, source, _, _ := parseVersionCommitMessage(curr.Message)
		if source != VersionSourceManual {
			autoCount++
		}
		if len(curr.ParentHashes) == 0 {
			break
		}
		next, pErr := repo.CommitObject(curr.ParentHashes[0])
		if pErr != nil {
			return
		}
		curr = next
	}
	if autoCount <= retention {
		return
	}

	// Keep newest `retention` non-manual commits, all manual commits, and currentHash.
	keep := make([]bool, len(chain))
	keptAuto := 0
	for i, commit := range chain {
		_, source, _, _ := parseVersionCommitMessage(commit.Message)
		if source == VersionSourceManual {
			keep[i] = true
			continue
		}
		if commit.Hash == currentHash {
			keep[i] = true
			keptAuto++
			continue
		}
		if keptAuto < retention {
			keep[i] = true
			keptAuto++
		}
	}

	// Rebuild from oldest kept commit to newest, reusing original hashes until a
	// dropped parent forces reparenting.
	var prevHash plumbing.Hash
	var hasPrev bool
	var newCurrentHash plumbing.Hash
	rebuilt := false
	for i := len(chain) - 1; i >= 0; i-- {
		if !keep[i] {
			rebuilt = true
			continue
		}
		commit := chain[i]
		var targetHash plumbing.Hash
		if !rebuilt {
			targetHash = commit.Hash
		} else {
			var parents []plumbing.Hash
			if hasPrev {
				parents = []plumbing.Hash{prevHash}
			}
			clone := &object.Commit{
				Author:       commit.Author,
				Committer:    commit.Committer,
				Message:      commit.Message,
				TreeHash:     commit.TreeHash,
				ParentHashes: parents,
			}
			encoded := repo.Storer.NewEncodedObject()
			if err := clone.Encode(encoded); err != nil {
				return
			}
			h, err := repo.Storer.SetEncodedObject(encoded)
			if err != nil {
				return
			}
			targetHash = h
		}
		if commit.Hash == currentHash {
			newCurrentHash = targetHash
		}
		prevHash = targetHash
		hasPrev = true
	}
	if !rebuilt || !hasPrev {
		return
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(versionHistoryReference, prevHash)); err != nil {
		return
	}
	if newCurrentHash != plumbing.ZeroHash {
		_ = repo.Storer.SetReference(plumbing.NewHashReference(versionCurrentReference, newCurrentHash))
	}
	if headRef, headErr := repo.Reference(plumbing.HEAD, false); headErr == nil && headRef.Type() == plumbing.SymbolicReference {
		_ = repo.Storer.SetReference(plumbing.NewHashReference(headRef.Target(), prevHash))
	}
	if removed := pruneUnreachableLooseObjects(repo, s.repository); removed > 0 {
		slog.Info("[versions] pruned expired snapshot objects", "repository", s.repository, "removed_objects", removed)
	}
}

func pruneUnreachableLooseObjects(repo *git.Repository, repositoryDir string) int {
	reachable := map[plumbing.Hash]bool{}
	var commitQueue []plumbing.Hash

	refs, err := repo.References()
	if err != nil {
		return 0
	}
	_ = refs.ForEach(func(ref *plumbing.Reference) error {
		if ref.Type() == plumbing.HashReference {
			h := ref.Hash()
			if !reachable[h] {
				commitQueue = append(commitQueue, h)
			}
		}
		return nil
	})
	refs.Close()

	var markTree func(hash plumbing.Hash)
	markTree = func(hash plumbing.Hash) {
		if reachable[hash] {
			return
		}
		reachable[hash] = true
		tree, tErr := repo.TreeObject(hash)
		if tErr != nil {
			return
		}
		for _, entry := range tree.Entries {
			if entry.Mode.IsFile() {
				reachable[entry.Hash] = true
			} else {
				markTree(entry.Hash)
			}
		}
	}

	for len(commitQueue) > 0 {
		h := commitQueue[0]
		commitQueue = commitQueue[1:]
		if reachable[h] {
			continue
		}
		reachable[h] = true
		commit, cErr := repo.CommitObject(h)
		if cErr != nil {
			continue
		}
		markTree(commit.TreeHash)
		for _, p := range commit.ParentHashes {
			if !reachable[p] {
				commitQueue = append(commitQueue, p)
			}
		}
	}

	objectsDir := filepath.Join(repositoryDir, "objects")
	fanouts, err := os.ReadDir(objectsDir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, fanout := range fanouts {
		name := fanout.Name()
		if !fanout.IsDir() || len(name) != 2 || name == "info" || name == "pack" {
			continue
		}
		subDir := filepath.Join(objectsDir, name)
		entries, rErr := os.ReadDir(subDir)
		if rErr != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() || len(entry.Name()) != 38 {
				continue
			}
			hexHash := name + entry.Name()
			if !plumbing.IsHash(hexHash) {
				continue
			}
			if !reachable[plumbing.NewHash(hexHash)] {
				if os.Remove(filepath.Join(subDir, entry.Name())) == nil {
					removed++
				}
			}
		}
	}
	return removed
}
