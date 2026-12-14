package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os/user"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/app"

	"denova/config"
	"denova/internal/agentprofiles"
	"denova/internal/app/resourceexchange"
	"denova/internal/buildinfo"
	"denova/internal/platform"
	"denova/internal/workspace/filewatch"
)

func newLocaleCtx(locale string) *app.RequestContext {
	c := app.NewContext(0)
	if locale != "" {
		c.Request.Header.Set("X-Denova-Locale", locale)
	}
	return c
}

func decodeCtxJSON[T any](t *testing.T, c *app.RequestContext) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(c.Response.Body(), &out); err != nil {
		t.Fatalf("unmarshal response %q: %v", c.Response.Body(), err)
	}
	return out
}

func TestLocalizedErrorKeysAndHelpers(t *testing.T) {
	for _, tc := range []struct {
		key, detail string
		status      int
		want        map[string]string
		prefix      bool
	}{
		{"api.interactive.storyStructureBusy", "", 409, map[string]string{
			"zh-CN": "故事正在生成，请在本轮结束后再修改主角或状态结构",
			"en-US": "The story is generating. Change the protagonist or state structure after this turn finishes.",
		}, false},
		{"api.characterCard.invalidOverrideChoices", "invalid character", 400, map[string]string{
			"zh-CN": "同名条目覆盖选择格式无效", "en-US": "Invalid same-name entry override choices",
		}, true},
		{"api.characterCard.reviewExpired", "", 400, map[string]string{
			"zh-CN": "覆盖审阅已失效", "en-US": "The override review is no longer valid",
		}, true},
	} {
		for locale, want := range tc.want {
			c := newLocaleCtx(locale)
			if tc.detail != "" {
				writeErrorKey(c, tc.status, tc.key, "detail", tc.detail)
			} else {
				writeErrorKey(c, tc.status, tc.key)
			}
			body := decodeCtxJSON[agentRuntimeErrorResponse](t, c)
			if c.Response.StatusCode() != tc.status || (!tc.prefix && body.Error != want) || (tc.prefix && !strings.HasPrefix(body.Error, want)) {
				t.Fatalf("%s/%s: status=%d error=%q want=%q", tc.key, locale, c.Response.StatusCode(), body.Error, want)
			}
		}
	}

	for _, tc := range []struct {
		author, want string
		current      *user.User
	}{
		{"  Pen Name  ", "Pen Name", &user.User{Name: "Creator"}},
		{"", "Creator Name", &user.User{Name: "  Creator Name  ", Username: "creator"}},
		{"", "creator", &user.User{Username: "  creator  "}},
		{"", "User", nil},
	} {
		if got := resolveBookAuthor(tc.author, tc.current); got != tc.want {
			t.Fatalf("resolveBookAuthor(%q) = %q, want %q", tc.author, got, tc.want)
		}
	}

	var out bytes.Buffer
	if err := writeProjectFileEvent(&out, filewatch.Event{
		ProjectID: "project-demo", Workspace: "/books/demo", Source: "watcher",
		Changes: []filewatch.Change{{Path: "chapters/ch01.md", Type: filewatch.ChangeUpdated}}, Paths: []string{"chapters/ch01.md"},
	}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "event: workspace-change\ndata: {") || !strings.HasSuffix(got, "\n\n") ||
		!strings.Contains(got, `"project_id":"project-demo"`) || !strings.Contains(got, `"workspace":"/books/demo"`) || !strings.Contains(got, `"type":"updated"`) {
		t.Fatalf("unexpected SSE event: %q", got)
	}
}

func TestWebSearchSettingsAndExchangeErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search" || r.URL.Query().Get("q") != "draft query" {
			t.Errorf("unexpected search: %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"results":[{"title":"Draft result","url":"https://example.com/source","content":"Excerpt"}]}`)
	}))
	defer srv.Close()
	for locale, phrase := range map[string]string{"en-US": "Enter the selected", "zh-CN": "请填写所选"} {
		c := newLocaleCtx(locale)
		body, _ := json.Marshal(map[string]any{"query": "draft query", "settings": map[string]any{"searxng_base_url": srv.URL}})
		c.Request.SetBody(body)
		(&Handlers{}).HandleWebSearchTest(context.Background(), c)
		if c.Response.StatusCode() != 200 || !strings.Contains(string(c.Response.Body()), `"provider":"searxng"`) || !strings.Contains(string(c.Response.Body()), "Draft result") {
			t.Fatalf("preview failed: %s", c.Response.Body())
		}
		c.Request.SetBodyString(`{"query":"draft query","settings":{"search_provider":"deepseek","search_fallback":"builtin"}}`)
		(&Handlers{}).HandleWebSearchTest(context.Background(), c)
		if c.Response.StatusCode() != 400 || !strings.Contains(string(c.Response.Body()), "settings.webAccess.error.configuration") || !strings.Contains(string(c.Response.Body()), phrase) {
			t.Fatalf("unexpected failure for %s: %d %s", locale, c.Response.StatusCode(), c.Response.Body())
		}
	}

	files := []agentprofiles.FileResult{{Path: "agents/main/game.toml", Status: "failed", Code: "invalid_profile"}, {Path: "agents/main/writing.toml", Status: "saved"}}
	for locale, phrase := range map[string]string{"zh-CN": "以下配置文件保存失败", "en-US": "These settings files could not be saved"} {
		c := newLocaleCtx(locale)
		if !writeSettingsMutationError(c, errors.Join(&agentprofiles.MutationError{Files: files}, config.ErrInvalidAgentProfile, errors.New("private storage failure"))) {
			t.Fatal("mutation error not handled")
		}
		resp := decodeCtxJSON[struct {
			Error   string `json:"error"`
			Code    string `json:"code"`
			Details struct {
				Files []agentprofiles.FileResult `json:"files"`
			} `json:"details"`
		}](t, c)
		if c.Response.StatusCode() != 400 || resp.Code != "settings_file_save_failed" || !reflect.DeepEqual(resp.Details.Files, files) ||
			!strings.Contains(resp.Error, phrase) || !strings.Contains(resp.Error, files[0].Path) || strings.Contains(resp.Error, "private storage") || strings.Contains(resp.Error, "{paths}") {
			t.Fatalf("unexpected mutation error: %d %+v", c.Response.StatusCode(), resp)
		}
	}

	for _, tt := range []struct {
		err    error
		status int
		code   string
		detail string
	}{
		{&platform.Error{Code: "INVALID_ARGUMENT", MessageKey: "platform.errors.INVALID_ARGUMENT", Diagnostic: "minHostVersion must be a semantic version: version string empty"}, 400, "market.errors.operationFailed", "minHostVersion"},
		{&platform.Error{Code: "GITHUB_UNAVAILABLE", Diagnostic: "GitHub download failed: context deadline exceeded"}, 502, "market.errors.downloadFailed", "context deadline exceeded"},
		{&platform.Error{Code: "GITHUB_RATE_LIMIT", Diagnostic: "GitHub request limit was reached", RetryAt: "2030-01-01T00:00:00Z"}, 429, "market.errors.githubRateLimitedUntil", "request limit"},
		{&platform.Error{Code: "GITHUB_FORBIDDEN", Diagnostic: "GitHub denied access with HTTP 403"}, 502, "market.errors.githubDenied", "HTTP 403"},
		{fmt.Errorf("resource fixture: %w", resourceexchange.ErrLocalModified), 409, "market.errors.localModified", "fixture"},
		{fmt.Errorf("download https://author:password@example.com/archive.zip?token=secret failed at /Users/example/private.json"), 400, "market.errors.operationFailed", "archive.zip"},
	} {
		c := newLocaleCtx("zh-CN")
		exchangeError(context.Background(), c, tt.err)
		body := decodeCtxJSON[agentRuntimeErrorResponse](t, c)
		detail, _ := body.Details["detail"].(string)
		if c.Response.StatusCode() != tt.status || body.Code != tt.code || !strings.Contains(detail, tt.detail) {
			t.Fatalf("status=%d body=%+v", c.Response.StatusCode(), body)
		}
		for _, secret := range []string{"password", "secret", "/Users/example"} {
			if strings.Contains(detail, secret) {
				t.Fatalf("diagnostics expose %q: %s", secret, detail)
			}
		}
	}
}

type unavailableUpdateTransport struct{}

func (unavailableUpdateTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("private upstream diagnostics")
}

func TestUpdateHandlersUseRequestLocale(t *testing.T) {
	prevVer, prevRT := buildinfo.Version, http.DefaultTransport
	buildinfo.Version, http.DefaultTransport = "0.4.5", unavailableUpdateTransport{}
	t.Cleanup(func() { buildinfo.Version, http.DefaultTransport = prevVer, prevRT })
	h := New(nil)
	for _, tc := range []struct{ locale, missing, invalid, check, install string }{
		{"en-US", "Select a GitHub Release archive.",
			"The package is invalid or incomplete. Upload an unmodified Denova stable release archive without extracting or renaming it.",
			"Could not check for updates. Try again later; see server logs for details.",
			"Could not install the update. Retry or download the archive from GitHub Releases; see server logs for details."},
		{"zh-CN", "请选择 GitHub Release 安装包。",
			"安装包无效或不完整。请上传未经解压、重命名的 Denova 正式发布压缩包。",
			"检查更新失败，请稍后重试。详细原因请查看服务端日志。",
			"安装更新失败，请重试或从 GitHub Releases 手动下载安装包。详细原因请查看服务端日志。"},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			c := newLocaleCtx(tc.locale)
			h.HandleUpdateUpload(context.Background(), c)
			if b := decodeCtxJSON[map[string]any](t, c); c.Response.StatusCode() != 400 || b["error"] != tc.missing {
				t.Fatalf("missing upload: %d %s", c.Response.StatusCode(), c.Response.Body())
			}
			var upload bytes.Buffer
			w := multipart.NewWriter(&upload)
			f, _ := w.CreateFormFile("file", "source.zip")
			_, _ = f.Write([]byte("invalid"))
			_ = w.Close()
			c.Request.Header.Set("Content-Type", w.FormDataContentType())
			c.Request.SetBody(upload.Bytes())
			c.Response.Reset()
			h.HandleUpdateUpload(context.Background(), c)
			if b := decodeCtxJSON[map[string]any](t, c); c.Response.StatusCode() != 400 || b["error"] != tc.invalid {
				t.Fatalf("invalid upload: %d %s", c.Response.StatusCode(), c.Response.Body())
			}
			c = newLocaleCtx(tc.locale)
			h.HandleUpdateCheck(context.Background(), c)
			if b := decodeCtxJSON[map[string]any](t, c); c.Response.StatusCode() != 502 || b["code"] != "api.update.checkFailed" || b["error"] != tc.check {
				t.Fatalf("check: %d %s", c.Response.StatusCode(), c.Response.Body())
			}
			c.Response.Reset()
			h.HandleUpdateInstall(context.Background(), c)
			if b := decodeCtxJSON[map[string]any](t, c); b["error"] != tc.install {
				t.Fatalf("install: %s", c.Response.Body())
			}
			task := h.app.StartInstallUpdateTask(tc.locale)
			select {
			case <-task.Done():
			case <-time.After(time.Second):
				t.Fatal("update task did not finish")
			}
			events, sub := task.Subscribe()
			defer task.Unsubscribe(sub)
			found := false
			for _, ev := range events {
				if ev.Event.Type == "error" {
					if data, ok := ev.Event.Data.(map[string]any); !ok || data["message"] != tc.install {
						t.Fatalf("stream error = %#v", ev)
					}
					found = true
				}
			}
			if !found {
				t.Fatal("update task did not emit an error")
			}
		})
	}
}

func TestCharacterCardOverrideReviewAndBinding(t *testing.T) {
	for _, tt := range []struct {
		raw     string
		want    []characterCardOverrideReview
		wantErr bool
	}{
		{"", nil, false},
		{"  ", nil, false},
		{`[{"name":"Hero","existing_id":"id-1","existing_version":"rev-1","choice":"override"},{"name":"Lily","existing_id":"id-2","existing_version":"rev-2","choice":"keep"}]`,
			[]characterCardOverrideReview{{"Hero", "id-1", "rev-1", "override"}, {"Lily", "id-2", "rev-2", "keep"}}, false},
		{`[{"choice":"override"}]`, nil, true},
		{`[{"name":"Hero","choice":"replace"}]`, nil, true},
		{`[{"name":"Hero","choice":"override"},{"name":"Hero","choice":"keep"}]`, nil, true},
		{`[{"name":"Hero",`, nil, true},
		{`{"Hero":"override"}`, nil, true},
	} {
		got, err := parseOverrideReview(tt.raw)
		if (err != nil) != tt.wantErr || (!tt.wantErr && !slices.Equal(got, tt.want)) {
			t.Fatalf("parseOverrideReview(%q) = %v, %v", tt.raw, got, err)
		}
	}

	held := resourceexchange.Plan{ImportDuplicates: []resourceexchange.ImportDuplicate{
		{Name: "Hero", ExistingID: "id-1", ExistingVersion: "rev-1", Suggested: "keep"},
		{Name: "Lily", ExistingID: "id-2", ExistingVersion: "rev-2", Suggested: "override"},
		{Name: "Alex", ExistingID: "id-3", ExistingVersion: "rev-3", Suggested: "override"},
	}}
	fields := characterCardImportFields{overrideReview: []characterCardOverrideReview{
		{"Hero", "id-1", "rev-1", "override"}, {"Lily", "id-2", "rev-2", "keep"},
	}}
	confirm, err := fields.confirmedReview(held)
	if err != nil || !slices.Equal(confirm.Duplicates, held.ImportDuplicates) || len(confirm.Choices) != 2 || confirm.Choices["Lily"] != "keep" || confirm.Choices["Hero"] != "override" {
		t.Fatalf("unexpected confirmation=%+v err=%v", confirm, err)
	}
	fields.overrideReview[0].ExistingVersion = "different-version"
	if _, err := fields.confirmedReview(held); !errors.Is(err, errCharacterCardReviewUnavailable) {
		t.Fatalf("changed review binding accepted: %v", err)
	}
	if empty, err := (characterCardImportFields{}).confirmedReview(resourceexchange.Plan{ImportDuplicates: held.ImportDuplicates[:1]}); err != nil || empty == nil || !slices.Equal(empty.Duplicates, held.ImportDuplicates[:1]) || len(empty.Choices) != 0 {
		t.Fatalf("empty review binding failed: %+v err=%v", empty, err)
	}
}
