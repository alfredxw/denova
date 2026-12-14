package project

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestResolveMalformedExternalProjectForArchiveDoesNotOpenWorkspace(t *testing.T) {
	denovaDir := t.TempDir()
	const projectID = "project-broken-path"
	registry := NewRegistry(denovaDir)
	if err := registry.saveLocked(registryData{
		Version: registryVersion,
		Projects: []Record{{
			ID:           projectID,
			Type:         TypeBook,
			Name:         "Book",
			StoreDirName: "Book",
			Location: ProjectLocation{
				Kind: LocationExternal,
				Path: `D:\mnt\d\Code\denova\D:\mnt\d\Code\denova\.denova\projects\Book`,
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	record, layout, err := registry.Resolve(projectID, false)
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != StatusMissing {
		t.Fatalf("malformed external Project status = %s, want %s", record.Status, StatusMissing)
	}
	if _, err := os.Stat(layout.StoreRoot); !os.IsNotExist(err) {
		t.Fatalf("malformed external Project opened store state: %v", err)
	}
	archived, err := registry.Archive(projectID)
	if err != nil {
		t.Fatal(err)
	}
	if archived.Status != StatusArchived {
		t.Fatalf("malformed external Project archive status = %s", archived.Status)
	}
}

func TestEnsureStoreRejectsUnsupportedIntermediateReceipt(t *testing.T) {
	denovaDir := t.TempDir()
	workspace := t.TempDir()
	registry := NewRegistry(denovaDir)
	record, err := registry.Add(workspace, TypeBook, "Book")
	if err != nil {
		t.Fatal(err)
	}
	layout, err := registry.Layout(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(layout.StoreRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(layout.StoreRoot, "migration.json"), []byte("{\"version\":1}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.EnsureStore(record); err == nil || !strings.Contains(err.Error(), "does not match supported version") {
		t.Fatalf("unsupported receipt error = %v", err)
	}
}

func TestEnsureStoreIsIdempotentForConcurrentProjectResolution(t *testing.T) {
	denovaDir := t.TempDir()
	workspace := t.TempDir()
	registry := NewRegistry(denovaDir)
	record, err := registry.Add(workspace, TypeBook, "Book")
	if err != nil {
		t.Fatal(err)
	}

	const callers = 16
	start := make(chan struct{})
	errorsByCaller := make([]error, callers)
	var waitGroup sync.WaitGroup
	waitGroup.Add(callers)
	for index := range callers {
		go func() {
			defer waitGroup.Done()
			<-start
			_, errorsByCaller[index] = registry.EnsureStore(record)
		}()
	}
	close(start)
	waitGroup.Wait()
	for index, callErr := range errorsByCaller {
		if callErr != nil {
			t.Fatalf("concurrent Store creation %d failed: %v", index, callErr)
		}
	}
	layout, err := registry.Layout(record)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(layout.StoreRoot, "migration.json")); err != nil {
		t.Fatalf("migration receipt missing: %v", err)
	}
}
