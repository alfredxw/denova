package skills

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRemoteArchiveRejectsInvalidAndOversizedSources(t *testing.T) {
	ctx := context.Background()
	for _, rawURL := range []string{"", "http://example.com/skills.zip"} {
		if _, err := DownloadRemoteArchive(ctx, rawURL); err == nil {
			t.Fatalf("DownloadRemoteArchive(%q) expected error", rawURL)
		}
	}

	serverURL, restoreHTTPClient := useSkillInstallHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.FormatInt(MaxInstallArchiveBytes+1, 10))
		w.WriteHeader(http.StatusOK)
	})
	defer restoreHTTPClient()
	_, err := DownloadRemoteArchive(ctx, serverURL+"/big.zip")
	if err == nil || !strings.Contains(err.Error(), "32MB") {
		t.Fatalf("oversized remote archive error = %v, want size limit", err)
	}
}

func TestRemoteArchiveRejectsNonZipResponseWithActionableError(t *testing.T) {
	ctx := context.Background()
	serverURL, restoreHTTPClient := useSkillInstallHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>not a zip</html>"))
	})
	defer restoreHTTPClient()
	_, err := DownloadRemoteArchive(ctx, serverURL+"/tree/main/skills")
	if err == nil {
		t.Fatalf("DownloadRemoteArchive() expected non-zip error")
	}
	for _, want := range []string{"not a ZIP archive", "owner/repo", ".zip"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want to contain %q", err.Error(), want)
		}
	}
}

func TestPreviewDirectoryDiscoversRootFlatAndCatalogSkills(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeSkillFile(t, root, "skills/flat", "flat", "flat desc")
	writeSkillFile(t, root, "skills/category/nested", "nested", "nested desc")
	writeSkillFile(t, root, ".agents/skills/agent-skill", "agent-skill", "agent desc")
	writeSkillFile(t, root, ".", "root-skill", "root desc")

	preview, err := PreviewDirectory(ctx, nil, "", root)
	if err != nil {
		t.Fatalf("PreviewDirectory() error = %v", err)
	}
	got := candidateNames(preview.Candidates)
	for _, name := range []string{"root-skill", "flat", "nested", "agent-skill"} {
		if !got[name] {
			t.Fatalf("candidate %q missing from %#v", name, preview.Candidates)
		}
	}
}

func TestPreviewDirectoryMarksDuplicateAndInvalidCandidates(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeSkillFile(t, root, "skills/a", "same", "a desc")
	writeSkillFile(t, root, "skills/b", "same", "b desc")
	invalidDir := filepath.Join(root, "skills", "bad")
	if err := os.MkdirAll(invalidDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(invalidDir, SkillFileName), []byte("---\nname: bad\n---\nmissing description\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	preview, err := PreviewDirectory(ctx, nil, "", root)
	if err != nil {
		t.Fatalf("PreviewDirectory() error = %v", err)
	}
	var duplicateConflicts int
	var invalidFound bool
	for _, candidate := range preview.Candidates {
		if candidate.Name == "same" && candidate.Conflict {
			duplicateConflicts++
		}
		if candidate.SourcePath == "skills/bad" && candidate.InvalidReason != "" {
			invalidFound = true
		}
	}
	if duplicateConflicts != 2 {
		t.Fatalf("duplicate conflicts = %d, want 2; candidates=%#v", duplicateConflicts, preview.Candidates)
	}
	if !invalidFound {
		t.Fatalf("invalid candidate not reported: %#v", preview.Candidates)
	}
}

func makeSkillZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func candidateNames(candidates []InstallCandidate) map[string]bool {
	out := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.Name != "" {
			out[candidate.Name] = true
		}
	}
	return out
}

func useSkillInstallHTTPServer(t *testing.T, handler http.HandlerFunc) (string, func()) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	previous := skillInstallHTTPClient
	skillInstallHTTPClient = server.Client()
	return server.URL, func() {
		skillInstallHTTPClient = previous
		server.Close()
	}
}
