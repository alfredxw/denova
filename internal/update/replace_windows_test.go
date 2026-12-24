package update

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestUpdateManifestWaitsForTransientWindowsReader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	must(t, writeJSONFile(path, "old", 0o600))
	reader, err := os.Open(path)
	must(t, err)
	defer reader.Close()
	result := make(chan error, 1)
	go func() {
		defer func() {
			if v := recover(); v != nil {
				result <- fmt.Errorf("manifest write panicked: %v", v)
			}
		}()
		result <- writeJSONFile(path, "new", 0o600)
	}()
	time.Sleep(75 * time.Millisecond)
	must(t, reader.Close())
	must(t, <-result)
	var got string
	if err := readJSONFile(path, &got); err != nil || got != "new" {
		t.Fatalf("manifest=%q err=%v", got, err)
	}
}

func TestUpdateManifestPreservesOriginalOnPersistentWindowsLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	must(t, writeJSONFile(path, "old", 0o600))
	reader, err := os.Open(path)
	must(t, err)
	defer reader.Close()
	if writeJSONFile(path, "new", 0o600) == nil {
		t.Fatal("persistent lock was ignored")
	}
	var got string
	if err := readJSONFile(path, &got); err != nil || got != "old" {
		t.Fatalf("original was damaged: %q %v", got, err)
	}
}
