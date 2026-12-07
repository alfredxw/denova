package workspacefs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestVisibleRelPathAllowsDotfilesAndRejectsReservedPaths(t *testing.T) {
	root := t.TempDir()
	nestedState := filepath.Join(root, "custom-state")
	svc, err := ForWorkspaceAt(root, nestedState)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ForgetWorkspace(root) })

	for _, allowed := range []string{".gitignore", ".github/workflows/ci.yml", ".env.example", ".agents/rules.md", "chapters/ch01.md"} {
		got, err := svc.VisibleRelPath(allowed)
		if err != nil || got != allowed {
			t.Fatalf("VisibleRelPath(%q) = (%q, %v), want (%q, nil)", allowed, got, err, allowed)
		}
	}
	for _, blocked := range []string{
		"", ".", "..", "../outside.md", "a/../outside.md",
		".git", ".git/config", ".denova", ".denova/config.toml",
		".nova", ".nova/lore/items.json", "custom-state", "custom-state/reviews/comments.json",
	} {
		if got, err := svc.VisibleRelPath(blocked); err == nil {
			t.Fatalf("VisibleRelPath(%q) = %q, want error", blocked, got)
		}
	}
}

func TestSaveFileAndApplyEditsEnforceDotfilesOptimisticLockAndDiagnostics(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc, err := ForWorkspaceAt(root, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ForgetWorkspace(root) })

	saved, err := svc.SaveFile(ctx, ".github/workflows/ci.yml", "name: CI\non: push\n", "missing")
	if err != nil || !saved.Changed || saved.Revision == "" {
		t.Fatalf("SaveFile dotfile = %#v err=%v", saved, err)
	}
	noop, err := svc.SaveFile(ctx, ".github/workflows/ci.yml", "name: CI\non: push\n", saved.Revision)
	if err != nil || noop.Changed {
		t.Fatalf("SaveFile no-op = %#v err=%v", noop, err)
	}
	if _, err := svc.SaveFile(ctx, ".github/workflows/ci.yml", "stale", "sha256:stale"); err == nil {
		t.Fatal("expected revision_conflict")
	} else {
		var fsErr *Error
		if !errors.As(err, &fsErr) || fsErr.Code != ErrorCodeRevisionConflict {
			t.Fatalf("unexpected error = %v", err)
		}
	}

	res, err := svc.ApplyEdits(ctx, ApplyEditsRequest{
		Path:         ".github/workflows/ci.yml",
		BaseRevision: saved.Revision,
		Edits:        []TextEdit{{ID: "e1", OldString: "on: push", NewString: "on: [push, pull_request]"}},
	})
	if err != nil || len(res.Edits) != 1 || res.Edits[0].Replacements != 1 {
		t.Fatalf("ApplyEdits = %#v err=%v", res, err)
	}
	content, rev, err := svc.ReadFile(".github/workflows/ci.yml")
	if err != nil || rev != res.Revision || content != "name: CI\non: [push, pull_request]\n" {
		t.Fatalf("ReadFile = (%q, %q, %v)", content, rev, err)
	}

	if _, err := svc.DeleteFile(ctx, DeleteFileRequest{Path: ".github/workflows/ci.yml", BaseRevision: rev}); err != nil {
		t.Fatalf("DeleteFile = %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".github", "workflows", "ci.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted file still exists: %v", err)
	}
}

func TestWithReadLockAllowsConcurrentReadersAndBlocksWriter(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	svc, err := ForWorkspaceAt(root, filepath.Join(t.TempDir(), "store"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ForgetWorkspace(root) })

	bothInside := make(chan struct{})
	releaseReaders := make(chan struct{})
	var active atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = svc.WithReadLock(ctx, func() error {
				if active.Add(1) == 2 {
					close(bothInside)
				}
				<-releaseReaders
				active.Add(-1)
				return nil
			})
		}()
	}
	select {
	case <-bothInside:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("concurrent readers did not enter WithReadLock simultaneously")
	}

	writerEntered := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = svc.WithWriteLock(ctx, func() error {
			close(writerEntered)
			return nil
		})
	}()
	select {
	case <-writerEntered:
		t.Fatal("writer entered while read locks were held")
	case <-time.After(25 * time.Millisecond):
	}
	close(releaseReaders)
	wg.Wait()
	select {
	case <-writerEntered:
	default:
		t.Fatal("writer never ran after read locks released")
	}
}
