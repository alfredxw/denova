package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestBookChaptersHTTPWorkflow(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, "0")
	projectID := application.ProjectID()
	if err := application.BookService().Create("chapters/ch00001-第1章-启程.md", "file", "# 第1章 启程\n\n甲。\n"); err != nil {
		t.Fatal(err)
	}
	if err := application.BookService().Create("chapters/ch00002-第2章-相遇.md", "file", "# 第2章 相遇\n\n乙。\n"); err != nil {
		t.Fatal(err)
	}

	insertURL := "/api/projects/" + projectID + "/book/chapters/insert"
	insertRes := performJSONRequest(t, server, http.MethodPost, insertURL, map[string]any{
		"kind":        "chapter",
		"title":       "过渡",
		"anchor_path": "chapters/ch00002-第2章-相遇.md",
		"position":    "before",
	})
	if insertRes.Code != http.StatusOK {
		t.Fatalf("insert status=%d body=%s", insertRes.Code, insertRes.Body.String())
	}
	var inserted struct {
		ProjectID   string `json:"project_id"`
		CreatedPath string `json:"created_path"`
		Renames     []struct {
			From           string `json:"from"`
			To             string `json:"to"`
			HeadingUpdated bool   `json:"heading_updated"`
		} `json:"renames"`
		BackupID string `json:"backup_id"`
	}
	if err := json.Unmarshal(insertRes.Body.Bytes(), &inserted); err != nil {
		t.Fatal(err)
	}
	if inserted.ProjectID != projectID || inserted.CreatedPath != "chapters/ch00002-第2章-过渡.md" || len(inserted.Renames) != 1 || !inserted.Renames[0].HeadingUpdated || inserted.BackupID == "" {
		t.Fatalf("unexpected insert payload: %+v", inserted)
	}

	// Empty title rejected with 400.
	badInsert := performJSONRequest(t, server, http.MethodPost, insertURL, map[string]any{
		"kind":     "chapter",
		"title":    "   ",
		"position": "append",
	})
	if badInsert.Code != http.StatusBadRequest {
		t.Fatalf("empty title status=%d body=%s", badInsert.Code, badInsert.Body.String())
	}

	// Delete without renumbering creates a gap.
	deleteURL := "/api/projects/" + projectID + "/book/chapters/delete"
	delRes := performJSONRequest(t, server, http.MethodPost, deleteURL, map[string]any{
		"path":     "chapters/ch00002-第2章-过渡.md",
		"renumber": false,
	})
	if delRes.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", delRes.Code, delRes.Body.String())
	}

	// PUT renumber without revision returns 409 conflict.
	renumberURL := "/api/projects/" + projectID + "/book/chapters/renumber"
	missingRev := performJSONRequest(t, server, http.MethodPut, renumberURL, map[string]any{
		"mode": "auto",
	})
	if missingRev.Code != http.StatusConflict {
		t.Fatalf("missing revision status=%d body=%s", missingRev.Code, missingRev.Body.String())
	}

	// Preview then apply renumber succeeds.
	previewRes := performJSONRequest(t, server, http.MethodPost, renumberURL+"/preview", map[string]any{
		"mode": "auto",
	})
	if previewRes.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", previewRes.Code, previewRes.Body.String())
	}
	var preview struct {
		Revision string `json:"revision"`
		Mode     string `json:"mode"`
		Renames  []struct {
			From string `json:"from"`
			To   string `json:"to"`
		} `json:"renames"`
	}
	if err := json.Unmarshal(previewRes.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.Revision == "" || len(preview.Renames) != 1 || preview.Renames[0].To != "chapters/ch00002-第2章-相遇.md" {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	applyRes := performJSONRequest(t, server, http.MethodPut, renumberURL, map[string]any{
		"mode":     preview.Mode,
		"revision": preview.Revision,
	})
	if applyRes.Code != http.StatusOK {
		t.Fatalf("apply status=%d body=%s", applyRes.Code, applyRes.Body.String())
	}
}
