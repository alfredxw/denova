package attachment

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var tinyPNG = []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}

func dataURL(mediaType string, data []byte) string {
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func TestMaterializeImmutabilityScopeAndImagePreview(t *testing.T) {
	root := t.TempDir()
	files, err := Materialize(root, SessionScope("s1"), "c1", []Upload{
		{Name: "../notes.md", MediaType: "text/markdown", DataURL: dataURL("text/markdown", []byte("hello"))},
		{Name: "pixel.png", MediaType: "image/png", DataURL: dataURL("image/png", tinyPNG)},
	})
	if err != nil || len(files) != 2 || files[0].Name != "notes.md" || files[0].Size != 5 || files[1].MediaType != "image/png" {
		t.Fatalf("materialize=%#v err=%v", files, err)
	}
	wantSum := sha256.Sum256([]byte("hello"))
	if files[0].SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("digest=%q", files[0].SHA256)
	}
	for _, f := range files {
		if !strings.HasPrefix(f.Path, "attachments/v1/") || strings.Contains(f.Path, "\\") || filepath.IsAbs(f.Path) {
			t.Fatalf("non-portable path=%q", f.Path)
		}
		if info, err := os.Stat(f.RuntimePath); err != nil || info.Mode().Perm()&0o222 != 0 {
			t.Fatalf("copy writable or missing: err=%v perm=%o", err, info.Mode().Perm())
		}
	}

	// Image preview requires exact scope & rejects non-images and invalid IDs.
	img, err := ReadImage(root, SessionScope("s1"), files[1].ID)
	if err != nil || img.MediaType != "image/png" || !strings.EqualFold(img.SHA256, files[1].SHA256) || string(img.Data) != string(tinyPNG) {
		t.Fatalf("image=%#v err=%v", img, err)
	}
	if _, err := ReadImage(root, SessionScope("s2"), files[1].ID); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("cross-session=%v", err)
	}
	if _, err := ReadImage(root, StoryScope("s1"), files[1].ID); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("cross-kind=%v", err)
	}
	if _, err := ReadImage(root, SessionScope("s1"), files[0].ID); !errors.Is(err, ErrImagePreviewDisabled) {
		t.Fatalf("non-image=%v", err)
	}
	if _, err := ReadImage(root, SessionScope("s1"), "../pixel.png"); !errors.Is(err, ErrImageNotFound) {
		t.Fatalf("invalid id=%v", err)
	}

	// Retry rejects modified copy; RemoveScope cleans up.
	_ = os.Chmod(files[0].RuntimePath, 0o600)
	_ = os.WriteFile(files[0].RuntimePath, []byte("changed"), 0o600)
	if _, err := Materialize(root, SessionScope("s1"), "c1", []Upload{{Name: "notes.md", MediaType: "text/markdown", DataURL: dataURL("text/markdown", []byte("hello"))}}); err == nil || !strings.Contains(err.Error(), "immutable attachment copy differs") {
		t.Fatalf("retry=%v", err)
	}
	if err := RemoveScope(root, SessionScope("s1")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(files[0].RuntimePath); !os.IsNotExist(err) {
		t.Fatal("RemoveScope left copy behind")
	}

	// Invalid batch leaves no files; spoofed image MIME is detected from bytes.
	cleanRoot := t.TempDir()
	if _, err := Materialize(cleanRoot, StoryScope("st1"), "c1", []Upload{{Name: "ok.txt", DataURL: dataURL("text/plain", []byte("v"))}, {Name: "bad.txt", DataURL: "bad"}}); err == nil {
		t.Fatal("expected invalid batch error")
	}
	if entries, err := os.ReadDir(filepath.Join(cleanRoot, "attachments")); err == nil && len(entries) != 0 {
		t.Fatalf("invalid batch left files: %v", entries)
	}
	spoof, err := Materialize(t.TempDir(), SessionScope("s1"), "c1", []Upload{{Name: "fake.png", MediaType: "image/png", DataURL: dataURL("image/png", []byte("plain text"))}})
	if err != nil || spoof[0].MediaType != "text/plain; charset=utf-8" {
		t.Fatalf("spoof=%#v err=%v", spoof, err)
	}
}
