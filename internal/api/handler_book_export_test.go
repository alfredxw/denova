package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestBookExportHTTPScopedAndProjectRoutes(t *testing.T) {
	application := newTestApplication(t)
	server := NewServer(application, "0")
	projectID := application.ProjectID()
	workspace := application.Workspace()

	if _, err := application.BookAssets().UpdateInfo(workspace, "星河边境", "Denova", ""); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"chapters/v00001-第一卷-风起/ch00001-第一章-开局.md":               "# 第一章 开局\n\n卷一甲。",
		"chapters/v00001-第一卷-风起/ch00002-第二章-追光.md":               "# 第二章 追光\n\n卷一乙。",
		"chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md":               "# 第三章 破晓\n\n卷一丙。",
		"chapters/v00002-第二卷-云涌/g01-上篇/ch00001-第一章-远行.md":        "# 第一章 远行\n\n上篇甲。",
		"chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00001-第一节-清晨.md": "# 第一节 清晨\n\n清晨正文。",
		"chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00002-第二节-夜色.md": "# 第二节 夜色\n\n夜色正文。",
		"chapters/v00003-第三卷-空卷/ch00001-第一章-空章.md":               "",
	}
	for rel, content := range files {
		if err := application.BookService().Create(rel, "file", content); err != nil {
			t.Fatal(err)
		}
	}

	// Full book export via /api/books/export preserves filename and includes all non-empty leaves.
	fullQuery := url.Values{"path": {workspace}, "format": {"txt"}}
	fullRes := performJSONRequest(t, server, http.MethodGet, "/api/books/export?"+fullQuery.Encode(), nil)
	if fullRes.Code != http.StatusOK {
		t.Fatalf("full export status=%d body=%s", fullRes.Code, fullRes.Body.String())
	}
	fullDisposition := fullRes.Header().Get("Content-Disposition")
	if !strings.Contains(fullDisposition, `filename="book.txt"`) || !strings.Contains(fullDisposition, "filename*=UTF-8''"+url.PathEscape("星河边境.txt")) {
		t.Fatalf("unexpected full Content-Disposition: %q", fullDisposition)
	}
	for _, want := range []string{"卷一甲。", "卷一丙。", "上篇甲。", "清晨正文。", "夜色正文。"} {
		if !strings.Contains(fullRes.Body.String(), want) {
			t.Fatalf("full export missing %q", want)
		}
	}

	// Single intermediate group via project-scoped endpoint.
	groupQuery := url.Values{"format": {"txt"}, "target": {"chapters/v00002-第二卷-云涌/g01-上篇"}}
	groupRes := performJSONRequest(t, server, http.MethodGet, "/api/projects/"+projectID+"/book/export?"+groupQuery.Encode(), nil)
	if groupRes.Code != http.StatusOK {
		t.Fatalf("group export status=%d body=%s", groupRes.Code, groupRes.Body.String())
	}
	groupDisposition := groupRes.Header().Get("Content-Disposition")
	if !strings.Contains(groupDisposition, "filename*=UTF-8''"+url.PathEscape("星河边境-g01 上篇.txt")) {
		t.Fatalf("unexpected group Content-Disposition: %q", groupDisposition)
	}
	if !strings.Contains(groupRes.Body.String(), "上篇甲。") || strings.Contains(groupRes.Body.String(), "清晨正文。") {
		t.Fatalf("unexpected group body:\n%s", groupRes.Body.String())
	}

	// Chapter directory in 3-level branch exports both child sections.
	chapterDirQuery := url.Values{"format": {"txt"}, "target": {"chapters/v00002-第二卷-云涌/ch00002-第二章-启航"}}
	chapterDirRes := performJSONRequest(t, server, http.MethodGet, "/api/projects/"+projectID+"/book/export?"+chapterDirQuery.Encode(), nil)
	if chapterDirRes.Code != http.StatusOK {
		t.Fatalf("chapter dir export status=%d body=%s", chapterDirRes.Code, chapterDirRes.Body.String())
	}
	if !strings.Contains(chapterDirRes.Body.String(), "清晨正文。") || !strings.Contains(chapterDirRes.Body.String(), "夜色正文。") || strings.Contains(chapterDirRes.Body.String(), "上篇甲。") {
		t.Fatalf("unexpected chapter dir body:\n%s", chapterDirRes.Body.String())
	}

	// Single section leaf export.
	sectionQuery := url.Values{"format": {"txt"}, "target": {"chapters/v00002-第二卷-云涌/ch00002-第二章-启航/s00002-第二节-夜色.md"}}
	sectionRes := performJSONRequest(t, server, http.MethodGet, "/api/projects/"+projectID+"/book/export?"+sectionQuery.Encode(), nil)
	if sectionRes.Code != http.StatusOK {
		t.Fatalf("section export status=%d body=%s", sectionRes.Code, sectionRes.Body.String())
	}
	if !strings.Contains(sectionRes.Body.String(), "夜色正文。") || strings.Contains(sectionRes.Body.String(), "清晨正文。") {
		t.Fatalf("unexpected section body:\n%s", sectionRes.Body.String())
	}

	// Chapter range within volume via /api/books/export.
	rangeQuery := url.Values{
		"path":   {workspace},
		"format": {"txt"},
		"from":   {"chapters/v00001-第一卷-风起/ch00002-第二章-追光.md"},
		"to":     {"chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md"},
	}
	rangeRes := performJSONRequest(t, server, http.MethodGet, "/api/books/export?"+rangeQuery.Encode(), nil)
	if rangeRes.Code != http.StatusOK {
		t.Fatalf("range export status=%d body=%s", rangeRes.Code, rangeRes.Body.String())
	}
	rangeDisposition := rangeRes.Header().Get("Content-Disposition")
	if !strings.Contains(rangeDisposition, `filename="book.txt"`) || !strings.Contains(rangeDisposition, "filename*=UTF-8''"+url.PathEscape("星河边境-第二章 追光-第三章 破晓.txt")) {
		t.Fatalf("unexpected range Content-Disposition: %q", rangeDisposition)
	}
	rangeBody := rangeRes.Body.String()
	if strings.Contains(rangeBody, "卷一甲。") || !strings.Contains(rangeBody, "卷一乙。") || !strings.Contains(rangeBody, "卷一丙。") || strings.Contains(rangeBody, "上篇甲。") {
		t.Fatalf("unexpected range body:\n%s", rangeBody)
	}

	// Error status mapping: invalid scope -> 400, missing scope -> 404, empty scope -> 400.
	invalidQuery := url.Values{
		"format": {"txt"},
		"from":   {"chapters/v00001-第一卷-风起/ch00003-第三章-破晓.md"},
		"to":     {"chapters/v00001-第一卷-风起/ch00001-第一章-开局.md"},
	}
	invalidRes := performJSONRequest(t, server, http.MethodGet, "/api/projects/"+projectID+"/book/export?"+invalidQuery.Encode(), nil)
	if invalidRes.Code != http.StatusBadRequest {
		t.Fatalf("invalid range status=%d body=%s", invalidRes.Code, invalidRes.Body.String())
	}

	missingQuery := url.Values{"format": {"txt"}, "target": {"chapters/v99999-missing"}}
	missingRes := performJSONRequest(t, server, http.MethodGet, "/api/projects/"+projectID+"/book/export?"+missingQuery.Encode(), nil)
	if missingRes.Code != http.StatusNotFound {
		t.Fatalf("missing target status=%d body=%s", missingRes.Code, missingRes.Body.String())
	}

	emptyQuery := url.Values{"format": {"txt"}, "target": {"chapters/v00003-第三卷-空卷"}}
	emptyRes := performJSONRequest(t, server, http.MethodGet, "/api/projects/"+projectID+"/book/export?"+emptyQuery.Encode(), nil)
	if emptyRes.Code != http.StatusBadRequest {
		t.Fatalf("empty scope status=%d body=%s", emptyRes.Code, emptyRes.Body.String())
	}
}
