package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alfredxw/denova/agent/internal/testkit"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func TestMain(m *testing.M) {
	if os.Getenv("DENOVA_TEST_RIPGREP_HELPER") == "1" {
		if slices.Contains(os.Args[1:], "--no-config") {
			fmt.Fprint(os.Stdout, os.Getenv("DENOVA_TEST_RIPGREP_OUTPUT"))
			os.Exit(0)
		}
		fmt.Fprintln(os.Stderr, "missing --no-config")
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func mustOpenWorkspace(t *testing.T, root string) *LocalWorkspace {
	t.Helper()
	return testkit.Must(OpenWorkspace(root))(t)
}

func mustWriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	testkit.MustOK(t, os.MkdirAll(filepath.Dir(full), 0o755))
	testkit.MustOK(t, os.WriteFile(full, []byte(content), 0o644))
}

func TestReadToolAndWorkspace(t *testing.T) {
	if got := lineNumbers("  first\n\tsecond\n", 9); got != "9\t  first\n10\t\tsecond\n" {
		t.Fatalf("lineNumbers=%q", got)
	}

	t.Run("routes_text_directory_missing_external_and_long_lines", func(t *testing.T) {
		root, outside := t.TempDir(), t.TempDir()
		mustWriteFile(t, root, "chapters/one.md", "first\nsecond\nthird\n")
		mustWriteFile(t, root, "chapters/.hidden", "secret")
		mustWriteFile(t, root, "chapters/nested/two.md", "two")
		mustWriteFile(t, root, "long.txt", strings.Repeat("x", defaultResultBytes+1))
		_ = os.WriteFile(filepath.Join(root, "binary.txt"), []byte{0xff, 0xfe}, 0o644)
		mustWriteFile(t, outside, "escape.txt", "external through symlink\n")
		sibling := filepath.Join(filepath.Dir(root), "external.txt")
		_ = os.WriteFile(sibling, []byte("external through parent\n"), 0o644)
		if runtime.GOOS != "windows" {
			_ = os.Symlink(outside, filepath.Join(root, "outside"))
		}
		ws := mustOpenWorkspace(t, root)
		fa, _ := LocalFileAdapter(ws)
		da, _ := DirectoryAdapter(ws)
		def, err := Read([]ReadAdapter{fa, da})
		if err != nil || def.Descriptor.ResultRecoveryKind != agentschema.ToolResultRecoveryRead {
			t.Fatalf("read def=%#v err=%v", def.Descriptor, err)
		}
		info, _ := def.Tool.Info(t.Context())
		params, _ := info.ToJSONSchema()
		if info.Name != "read" || len(params.AnyOf) != 0 || params.Properties.Len() != 6 {
			t.Fatalf("read schema=%#v", info)
		}
		if r, err := def.Tool.Run(t.Context(), `{"path":"chapters/one.md","offset":2,"limit":1}`); err != nil || !strings.Contains(r.ModelContent, `"kind":"local_text"`) || !strings.Contains(r.ModelContent, "2\tsecond") || strings.Contains(r.ModelContent, "first") {
			t.Fatalf("file read=%q err=%v", r.ModelContent, err)
		}
		if r, err := def.Tool.Run(t.Context(), `{"path":"chapters","depth":2,"limit":10}`); err != nil || !strings.Contains(r.ModelContent, `"kind":"directory"`) || !strings.Contains(r.ModelContent, "chapters/nested/two.md") || strings.Contains(r.ModelContent, ".hidden") {
			t.Fatalf("dir read=%q err=%v", r.ModelContent, err)
		}
		for _, okArgs := range []string{`{"path":"chapters","offset":1}`, `{"path":"chapters/one.md","depth":2}`, `{"path":"chapters/one.md","mystery":true}`} {
			if _, err := def.Tool.Run(t.Context(), okArgs); err != nil {
				t.Fatalf("args=%s err=%v", okArgs, err)
			}
		}
		if _, err := def.Tool.Run(t.Context(), `{"path":"https://example.com"}`); err == nil || !strings.Contains(err.Error(), "web_fetch") {
			t.Fatalf("HTTP read err=%v", err)
		}
		if _, err := def.Tool.Run(t.Context(), `{"path":"binary.txt"}`); err == nil {
			t.Fatal("binary read succeeded")
		}
		// Missing file returns successful observation with diagnostic.
		_, wantMissing := ws.resolveReadPath("missing.md", false)
		miss, err := def.Tool.Run(t.Context(), `{"path":"missing.md"}`)
		var env readEnvelope
		if err != nil || miss.Status != agentschema.ToolResultSuccess || json.Unmarshal(miss.Details, &env) != nil || env.Status != "not_found" || env.Source.Kind != "unresolved" || !strings.Contains(miss.ModelContent, wantMissing.Error()) {
			t.Fatalf("missing=%#v env=%#v err=%v", miss, env, err)
		}
		// Parent & symlink external reads + long line byte_offset continuation.
		pr, err := def.Tool.Run(t.Context(), `{"path":"../external.txt"}`)
		if err != nil || !strings.Contains(pr.ModelContent, "external through parent") {
			t.Fatalf("parent read=%#v err=%v", pr, err)
		}
		first, err := def.Tool.Run(t.Context(), `{"path":"long.txt"}`)
		if err != nil || json.Unmarshal(first.Details, &env) != nil || env.Limits.NextOffset != 1 || env.Limits.NextByteOffset <= 0 || !env.Limits.Truncated {
			t.Fatalf("long first=%#v err=%v", env, err)
		}
		next, err := def.Tool.Run(t.Context(), fmt.Sprintf(`{"path":"long.txt","offset":1,"byte_offset":%d}`, env.Limits.NextByteOffset))
		var nextEnv readEnvelope
		if err != nil || json.Unmarshal(next.Details, &nextEnv) != nil || nextEnv.Limits.ByteOffset != env.Limits.NextByteOffset {
			t.Fatalf("long next=%#v err=%v", nextEnv, err)
		}
		if runtime.GOOS != "windows" {
			if sr, err := def.Tool.Run(t.Context(), `{"path":"outside/escape.txt"}`); err != nil || !strings.Contains(sr.ModelContent, "external through symlink") {
				t.Fatalf("symlink read=%#v err=%v", sr, err)
			}
		}
	})

	t.Run("adapter_schema_merging_conflicts_not_found_and_projection_budget", func(t *testing.T) {
		type plainIn struct{ Path string `json:"path"` }
		type cursorIn struct {
			Path   string `json:"path"`
			Cursor string `json:"cursor" jsonschema:"minLength=1"`
		}
		type conflictIn struct {
			Path  string `json:"path"`
			Limit string `json:"limit,omitempty"`
		}
		type limitIn struct {
			Path  string `json:"path"`
			Limit int    `json:"limit,omitempty" jsonschema:"minimum=1"`
		}
		calls := 0
		plain, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.read.plain", Version: 1}, "plain",
			func(_ context.Context, p string) (bool, error) { return strings.HasPrefix(p, "plain://"), nil },
			func(_ context.Context, in plainIn) (ReadResult, error) { calls++; return ReadResult{Path: in.Path, Content: "plain"}, nil })
		cur, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.read.cursor", Version: 1}, "cursor",
			func(_ context.Context, p string) (bool, error) { return strings.HasPrefix(p, "cursor://"), nil },
			func(_ context.Context, in cursorIn) (ReadResult, error) { calls++; return ReadResult{Path: in.Path, Content: in.Cursor}, nil })
		d1, _ := Read([]ReadAdapter{plain, cur})
		d2, _ := Read([]ReadAdapter{cur, plain})
		i1, _ := d1.Tool.Info(t.Context())
		i2, _ := d2.Tool.Info(t.Context())
		s1, _ := i1.ToJSONSchema()
		b1, _ := json.Marshal(i1)
		b2, _ := json.Marshal(i2)
		if len(s1.Required) != 1 || s1.Required[0] != "path" || string(b1) != string(b2) {
			t.Fatalf("schema order/required mismatch: req=%v", s1.Required)
		}
		_ = testkit.Must(d1.Tool.Run(t.Context(), `{"path":"plain://item"}`))(t)
		if _, err := d1.Tool.Run(t.Context(), `{"path":"cursor://item"}`); err == nil || calls != 1 {
			t.Fatalf("missing adapter field accepted: calls=%d err=%v", calls, err)
		}
		if _, err := d1.Tool.Run(t.Context(), `{"path":"cursor://item","cursor":"next"}`); err != nil || calls != 2 {
			t.Fatalf("valid cursor read failed: calls=%d err=%v", calls, err)
		}
		// Ambiguity, conflicting shared parameters, not_found vs permission error.
		a1, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.a1", Version: 1}, "a1", func(context.Context, string) (bool, error) { return true, nil }, func(context.Context, limitIn) (ReadResult, error) { return ReadResult{}, nil })
		a2, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.a2", Version: 1}, "a2", func(context.Context, string) (bool, error) { return true, nil }, func(context.Context, limitIn) (ReadResult, error) { return ReadResult{}, nil })
		amb, _ := Read([]ReadAdapter{a1, a2})
		if _, err := amb.Tool.Run(t.Context(), `{"path":"x"}`); err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("ambiguous err=%v", err)
		}
		conf, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.c", Version: 1}, "c", func(context.Context, string) (bool, error) { return false, nil }, func(context.Context, conflictIn) (ReadResult, error) { return ReadResult{}, nil })
		if _, err := Read([]ReadAdapter{a1, conf}); err == nil || !strings.Contains(err.Error(), "conflicting contracts") {
			t.Fatalf("conflict err=%v", err)
		}
		permErr := errors.New("permission denied")
		missA, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.m", Version: 1}, "m", func(context.Context, string) (bool, error) { return false, os.ErrNotExist }, func(context.Context, plainIn) (ReadResult, error) { return ReadResult{}, nil })
		brkA, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.b", Version: 1}, "b", func(context.Context, string) (bool, error) { return false, permErr }, func(context.Context, plainIn) (ReadResult, error) { return ReadResult{}, nil })
		mb, _ := Read([]ReadAdapter{missA, brkA})
		if _, err := mb.Tool.Run(t.Context(), `{"path":"ref://blocked"}`); !errors.Is(err, permErr) {
			t.Fatalf("missing masked failure: %v", err)
		}
		// Budgeted projection advances only visible lines + workspace policy continuation.
		proj, err := projectReadResult(ReadResult{
			Path: "chapter.md", Kind: "local_text", Offset: 10, Limit: 3,
			Content: strings.Repeat("a", 180) + "\n" + strings.Repeat("b", 180) + "\n" + strings.Repeat("c", 180) + "\n",
		}, 512)
		parts := strings.Split(strings.TrimSuffix(proj.ModelContent, "\n"), "\n")
		var env readEnvelope
		if err != nil || len(proj.ModelContent) > 512 || json.Unmarshal([]byte(parts[0]), &env) != nil || env.Limits.Returned != len(parts)-1 || env.Limits.NextOffset != 10+env.Limits.Returned || !env.Limits.Truncated {
			t.Fatalf("projected=%q env=%#v err=%v", proj.ModelContent, env, err)
		}
	})

	t.Run("workspace_canonicalization_identity_change_and_scan_budget", func(t *testing.T) {
		container := t.TempDir()
		root := filepath.Join(container, "workspace")
		_ = os.Mkdir(root, 0o755)
		ws := mustOpenWorkspace(t, filepath.Join(root, "."))
		canon, _ := filepath.EvalSymlinks(root)
		if ws.Root() != filepath.Clean(canon) {
			t.Fatalf("root=%q want=%q", ws.Root(), canon)
		}
		if _, err := OpenWorkspace(filepath.Join(container, "missing")); err == nil {
			t.Fatal("accepted missing root")
		}
		f := filepath.Join(container, "f.txt")
		_ = os.WriteFile(f, []byte("x"), 0o644)
		if _, err := OpenWorkspace(f); err == nil {
			t.Fatal("accepted file root")
		}
		_ = os.Rename(root, filepath.Join(container, "moved"))
		_ = os.Mkdir(root, 0o755)
		if opened, err := ws.openRoot(); err == nil || !strings.Contains(err.Error(), "identity changed") {
			if opened != nil {
				opened.Close()
			}
			t.Fatalf("replaced root accepted: %v", err)
		}
		scanRoot := t.TempDir()
		mustWriteFile(t, scanRoot, "one.txt", "one")
		r, _ := os.OpenRoot(scanRoot)
		defer r.Close()
		if _, err := readFilesystemDirectory(t.Context(), r, ".", &filesystemScanBudget{entries: maxFilesystemScanEntries}); err == nil {
			t.Fatal("exceeded scan budget accepted")
		}
	})
}

type recordingMutationAdapter struct {
	write WriteRequest
	edit  EditRequest
}

func (*recordingMutationAdapter) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.recording-mutation", Version: 1}
}
func (a *recordingMutationAdapter) Write(_ context.Context, r WriteRequest) (agentschema.ToolResult, error) {
	a.write = r
	return agentschema.TextToolResult(`{"schema":"mutation.test"}`), nil
}
func (a *recordingMutationAdapter) Edit(_ context.Context, r EditRequest) (agentschema.ToolResult, error) {
	a.edit = r
	return agentschema.TextToolResult(`{"schema":"mutation.test"}`), nil
}

type recordingSearcher struct {
	glob GlobRequest
	grep GrepRequest
}

func (*recordingSearcher) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.recording-searcher", Version: 1}
}
func (s *recordingSearcher) Glob(_ context.Context, r GlobRequest) (SearchResult, error) {
	s.glob = r
	return SearchResult{Entries: []string{"chapter.md"}}, nil
}
func (s *recordingSearcher) Grep(_ context.Context, r GrepRequest) (SearchResult, error) {
	s.grep = r
	return SearchResult{Entries: []string{"chapter.md:1:dragon"}}, nil
}

type fakeCommandRunner struct{ result CommandResult }

func (fakeCommandRunner) Identity() agentschema.CapabilityIdentity {
	return agentschema.CapabilityIdentity{Kind: "test.fake-command-runner", Version: 1}
}
func (r fakeCommandRunner) Run(context.Context, CommandRequest, func(string)) (CommandResult, error) {
	return r.result, nil
}

func TestWriteEditGlobGrepAndFactoryIdentities(t *testing.T) {
	t.Run("write_and_edit_contracts", func(t *testing.T) {
		ad := &recordingMutationAdapter{}
		w, _ := Write(ad)
		e, _ := Edit(ad)
		if _, err := w.Tool.Run(t.Context(), `{"path":"ideas.md","content":"new"}`); err != nil || ad.write.Path != "ideas.md" || ad.write.Content != "new" {
			t.Fatalf("write=%#v err=%v", ad.write, err)
		}
		if _, err := e.Tool.Run(t.Context(), `{"path":"ideas.md","edits":[{"old_string":"old","new_string":"new","replace_all":true},{"old_string":"ending","new_string":"finale"}]}`); err != nil || len(ad.edit.Edits) != 2 || ad.edit.Operation != EditOperationReplace || !ad.edit.Edits[0].ReplaceAll {
			t.Fatalf("edit=%#v err=%v", ad.edit, err)
		}
		if _, err := e.Tool.Run(t.Context(), `{"path":"ideas.md","operation":"delete","edits":[{"old_string":"old","new_string":"new"}]}`); err != nil || ad.edit.Operation != EditOperationDelete || len(ad.edit.Edits) != 0 || ad.edit.IgnoredEditCount != 1 {
			t.Fatalf("delete=%#v err=%v", ad.edit, err)
		}
		for _, bad := range []string{`{"path":"ideas.md"}`, `{"path":"ideas.md","edits":[]}`, `{"path":"ideas.md","operation":"replace"}`, `{"path":"ideas.md","operation":"remove"}`} {
			if _, err := e.Tool.Run(t.Context(), bad); err == nil {
				t.Fatalf("edit accepted invalid %s", bad)
			}
		}
	})

	t.Run("glob_and_grep_local_workspace_and_cursor_projection", func(t *testing.T) {
		if _, err := exec.LookPath("rg"); err != nil {
			t.Skip("ripgrep unavailable")
		}
		root, ext := t.TempDir(), t.TempDir()
		ext, _ = filepath.EvalSymlinks(ext)
		mustWriteFile(t, root, "chapters/one.md", "opening\n-dragon wakes\n")
		mustWriteFile(t, root, "chapters/two.md", "second dragon\n")
		mustWriteFile(t, root, "chapters/ignored.md", "ignored dragon\n")
		mustWriteFile(t, root, ".hidden.md", "hidden dragon\n")
		mustWriteFile(t, root, ".gitignore", "chapters/ignored.md\n")
		mustWriteFile(t, ext, "references/style.md", "external dragon style\n")
		ws := testkit.Must(OpenWorkspaceWithOptions(WorkspaceOptions{Root: root, Limits: WorkspaceLimits{DefaultDirectoryItems: 1}}))(t)
		m, err := ws.Glob(t.Context(), GlobRequest{Paths: []string{"**/*.md"}, Hidden: true, Gitignore: true, Limit: 20})
		if err != nil || slices.Contains(m.Entries, "chapters/ignored.md") || !slices.Contains(m.Entries, ".hidden.md") || !slices.Contains(m.Entries, "chapters/one.md") {
			t.Fatalf("glob=%#v err=%v", m, err)
		}
		if ign, err := ws.Glob(t.Context(), GlobRequest{Paths: []string{"**/*.md"}, Hidden: true, Gitignore: false, Limit: 20}); err != nil || !slices.Contains(ign.Entries, "chapters/ignored.md") {
			t.Fatalf("no-gitignore glob=%#v err=%v", ign, err)
		}
		p1, err := ws.Glob(t.Context(), GlobRequest{Paths: []string{"**/*.md"}, Hidden: true, Gitignore: true, Limit: 1})
		p2, err2 := ws.Glob(t.Context(), GlobRequest{Paths: []string{"**/*.md"}, Hidden: true, Gitignore: true, Limit: 1, Cursor: p1.NextCursor})
		if err != nil || err2 != nil || !p1.Truncated || p1.NextCursor == "" || len(p2.Entries) != 1 || p2.Entries[0] == p1.Entries[0] {
			t.Fatalf("glob paging p1=%#v p2=%#v err=%v/%v", p1, p2, err, err2)
		}
		wantExt := filepath.ToSlash(filepath.Join(ext, "references", "style.md"))
		if em, err := ws.Glob(t.Context(), GlobRequest{Paths: []string{filepath.ToSlash(filepath.Join(ext, "**", "*.md"))}, Hidden: true, Gitignore: true, Limit: 20}); err != nil || !slices.Contains(em.Entries, wantExt) {
			t.Fatalf("ext glob=%#v err=%v", em, err)
		}
		req := GrepRequest{Pattern: "dragon", Context: 1, Gitignore: true}
		g1, err := ws.Grep(t.Context(), req)
		if err != nil || len(g1.Entries) != 1 || !g1.Truncated || !strings.Contains(g1.Entries[0], "opening") {
			t.Fatalf("grep p1=%#v err=%v", g1, err)
		}
		reqNext := req
		reqNext.Cursor = g1.NextCursor
		if g2, err := ws.Grep(t.Context(), reqNext); err != nil || len(g2.Entries) != 1 || g2.Entries[0] == g1.Entries[0] {
			t.Fatalf("grep p2=%#v err=%v", g2, err)
		}
		if _, err := ws.Grep(t.Context(), GrepRequest{Pattern: "different", Gitignore: true, Cursor: g1.NextCursor}); err == nil || !strings.Contains(err.Error(), "does not belong") {
			t.Fatalf("mismatched cursor err=%v", err)
		}
		unpaged := mustOpenWorkspace(t, root)
		if files, err := unpaged.Grep(t.Context(), GrepRequest{Pattern: "dragon", OutputMode: "files_with_matches", Gitignore: true}); err != nil || strings.Join(files.Entries, ",") != "chapters/one.md,chapters/two.md" {
			t.Fatalf("files=%#v err=%v", files, err)
		}
		if cnt, err := unpaged.Grep(t.Context(), GrepRequest{Pattern: "dragon", OutputMode: "count", Gitignore: true}); err != nil || strings.Join(cnt.Entries, ",") != "chapters/one.md:1,chapters/two.md:1" {
			t.Fatalf("counts=%#v err=%v", cnt, err)
		}
		if ld, err := unpaged.Grep(t.Context(), GrepRequest{Pattern: "-dragon", Paths: []string{"chapters"}, Gitignore: true}); err != nil || len(ld.Entries) != 1 {
			t.Fatalf("leading dash=%#v err=%v", ld, err)
		}
		if hid, err := unpaged.Grep(t.Context(), GrepRequest{Pattern: "hidden dragon", Hidden: true, Gitignore: true}); err != nil || len(hid.Entries) != 1 {
			t.Fatalf("hidden=%#v err=%v", hid, err)
		}
		// Configured ripgrep executable + search projection cursor rewrite + strict schemas.
		t.Setenv("DENOVA_TEST_RIPGREP_HELPER", "1")
		t.Setenv("DENOVA_TEST_RIPGREP_OUTPUT", "chapters/one.md\n")
		customWS, _ := OpenWorkspaceWithOptions(WorkspaceOptions{Root: t.TempDir(), RipgrepExecutable: os.Args[0]})
		if gm, err := customWS.Grep(t.Context(), GrepRequest{Pattern: "dragon", Gitignore: true}); err != nil || strings.Join(gm.Entries, "\n") != "chapters/one.md" {
			t.Fatalf("custom rg=%#v err=%v", gm, err)
		}
		entries := []string{strings.Repeat("a", 220), strings.Repeat("b", 220), strings.Repeat("c", 220), strings.Repeat("d", 220), strings.Repeat("e", 220)}
		greq := normalizeGrepRequest(GrepRequest{Pattern: "dragon", Gitignore: true})
		proj, err := searchToolResult("grep", SearchResult{Entries: entries}, 900, func(n int) (string, error) {
			return encodeGrepCursor(grepCursorState{Offset: 7 + n, Prefix: advanceGrepPrefix("prev", entries[:n])}, greq)
		})
		parts := strings.Split(proj.ModelContent, "\n")
		var senv searchEnvelope
		if err != nil || len(proj.ModelContent) > 900 || json.Unmarshal([]byte(parts[0]), &senv) != nil || !senv.Limits.Truncated {
			t.Fatalf("search proj=%q err=%v", proj.ModelContent, err)
		}
		if st, err := decodeGrepCursor(senv.Limits.NextCursor, greq); err != nil || st.Offset != 7+len(parts)-1 {
			t.Fatalf("rewritten cursor=%#v err=%v", st, err)
		}
		srch := &recordingSearcher{}
		gl, _ := Glob(srch)
		gr, _ := Grep(srch)
		if _, err := gl.Tool.Run(t.Context(), `{"pattern":"legacy"}`); err == nil {
			t.Fatal("glob accepted legacy pattern")
		}
		if _, err := gr.Tool.Run(t.Context(), `{"command":"rg legacy"}`); err == nil {
			t.Fatal("grep accepted legacy command")
		}
	})

	t.Run("plan_filesystem_read_strict_json_and_missing_paths", func(t *testing.T) {
		parent, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		project, outside := filepath.Join(parent, "project"), filepath.Join(parent, "outside")
		mustWriteFile(t, project, "in.md", "ok\n")
		mustWriteFile(t, outside, "secret.md", "secret\n")
		extFile := filepath.ToSlash(filepath.Join(outside, "secret.md"))
		extMissing := filepath.ToSlash(filepath.Join(outside, "does-not-exist.md"))

		if plan, handled, err := PlanFilesystemRead(project, "read", `{"path":"in.md","offset":1,"limit":5}`); !handled || err != nil || len(plan.External) != 0 {
			t.Fatalf("valid project read = %+v handled=%v err=%v", plan, handled, err)
		}
		if plan, handled, err := PlanFilesystemRead(project, "read", `{"path":"missing.md"}`); !handled || err != nil || len(plan.External) != 0 {
			t.Fatalf("missing project read = %+v handled=%v err=%v", plan, handled, err)
		}
		if plan, handled, err := PlanFilesystemRead(project, "read", `{"path":"skill://demo/SKILL.md"}`); handled || err != nil || len(plan.External) != 0 {
			t.Fatalf("resource URI read = %+v handled=%v err=%v", plan, handled, err)
		}
		if plan, handled, err := PlanFilesystemRead(project, "read", fmt.Sprintf(`{"path":%q}`, extMissing)); !handled || err != nil || len(plan.External) != 1 || plan.External[0].Path != extMissing {
			t.Fatalf("missing external read = %+v handled=%v err=%v", plan, handled, err)
		}
		if plan, handled, err := PlanFilesystemRead(project, "grep", fmt.Sprintf(`{"pattern":"x","path":%q}`, extMissing)); !handled || err != nil || len(plan.External) != 1 || plan.External[0].Path != extMissing {
			t.Fatalf("missing external grep = %+v handled=%v err=%v", plan, handled, err)
		}
		if plan, handled, err := PlanFilesystemRead(project, "grep", `{"pattern":"x","path":"missing-dir"}`); !handled || err != nil || len(plan.External) != 0 {
			t.Fatalf("missing project grep = %+v handled=%v err=%v", plan, handled, err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Symlink(outside, filepath.Join(project, "escape")); err != nil {
				t.Fatal(err)
			}
			if plan, handled, err := PlanFilesystemRead(project, "read", `{"path":"escape/does-not-exist.md"}`); !handled || err != nil || len(plan.External) != 1 || plan.External[0].Path != extMissing {
				t.Fatalf("symlink escaped missing read = %+v handled=%v err=%v", plan, handled, err)
			}
		}
		for _, tc := range []struct {
			tool, raw string
		}{
			{"read", fmt.Sprintf(`{"path":%q,"Path":"."}`, extFile)},
			{"read", fmt.Sprintf(`{"path":%q,"path":"."}`, extFile)},
			{"read", fmt.Sprintf(`{"path":%q,}`, extFile)},
			{"read", `{"path":123}`},
			{"read", `{}`},
			{"read", `{"path":"in.md"} {"path":"."}`},
			{"glob", fmt.Sprintf(`{"paths":[%q],"Paths":["."]}`, extFile)},
			{"grep", fmt.Sprintf(`{"pattern":"x","path":%q,"Path":"."}`, extFile)},
			{"grep", fmt.Sprintf(`{"pattern":"x","paths":[%q],"Paths":["."]}`, extFile)},
		} {
			if _, handled, err := PlanFilesystemRead(project, tc.tool, tc.raw); !handled || err == nil {
				t.Fatalf("PlanFilesystemRead(%s, %s) must fail closed, got handled=%v err=%v", tc.tool, tc.raw, handled, err)
			}
		}
	})

	t.Run("factories_reject_zero_identity", func(t *testing.T) {
		validRead, _ := NewReadAdapter(agentschema.CapabilityIdentity{Kind: "test.p", Version: 1}, "p", func(context.Context, string) (bool, error) { return true, nil }, func(context.Context, struct{ Path string `json:"path"` }) (ReadResult, error) { return ReadResult{}, nil })
		for _, tc := range []struct {
			name string
			err  error
		}{
			{"read", func() error { _, err := Read([]ReadAdapter{zeroReadAdapter{validRead}}); return err }()},
			{"glob", func() error { _, err := Glob(zeroSearcher{&recordingSearcher{}}); return err }()},
			{"grep", func() error { _, err := Grep(zeroSearcher{&recordingSearcher{}}); return err }()},
			{"write", func() error { _, err := Write(zeroMutation{&recordingMutationAdapter{}}); return err }()},
			{"edit", func() error { _, err := Edit(zeroMutation{&recordingMutationAdapter{}}); return err }()},
			{"bash", func() error { _, err := Bash(zeroRunner{}); return err }()},
			{"todo", func() error { _, err := Todo(zeroTodoStore{}).PrepareTools(t.Context(), agenttool.ToolRequest{}); return err }()},
		} {
			if tc.err == nil {
				t.Fatalf("%s accepted zero identity", tc.name)
			}
		}
	})
}

type zeroReadAdapter struct{ ReadAdapter }
func (zeroReadAdapter) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{} }
type zeroSearcher struct{ *recordingSearcher }
func (zeroSearcher) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{} }
type zeroMutation struct{ *recordingMutationAdapter }
func (zeroMutation) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{} }
type zeroRunner struct{ fakeCommandRunner }
func (zeroRunner) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{} }
type zeroTodoStore struct{ TodoStore }
func (zeroTodoStore) Identity() agentschema.CapabilityIdentity { return agentschema.CapabilityIdentity{} }

type testArtifactStore struct {
	mode    string
	content strings.Builder
	purpose agentschema.ToolArtifactPurpose
}

func (s *testArtifactStore) BeginToolArtifact(_ context.Context, req agenttool.ToolArtifactRequest) (agenttool.ToolArtifactWriter, error) {
	if s.mode == "begin" {
		return nil, errors.New("credential=must-not-leak")
	}
	s.content.Reset()
	s.purpose = req.Purpose
	return &testArtifactWriter{store: s}, nil
}

type testArtifactWriter struct{ store *testArtifactStore }

func (w *testArtifactWriter) Write(p []byte) (int, error) {
	if w.store.mode == "write" {
		return 0, errors.New("credential=must-not-leak")
	}
	return w.store.content.Write(p)
}
func (w *testArtifactWriter) Commit() (agentschema.ToolArtifactRef, error) {
	if w.store.mode == "commit" {
		return agentschema.ToolArtifactRef{}, errors.New("credential=must-not-leak")
	}
	return agentschema.ToolArtifactRef{
		ID: "mem", Purpose: w.store.purpose, ReadablePath: ".denova/artifacts/test/memory.log",
		ContentType: "text/plain; charset=utf-8", EstimatedBytes: int64(w.store.content.Len()),
		EstimatedTokens: (w.store.content.Len() + 3) / 4, Complete: true, SHA256: strings.Repeat("0", 64),
	}, nil
}
func (w *testArtifactWriter) Abort() error { return nil }

func TestShellToolsAndLocalRunner(t *testing.T) {
	bashDef, _ := Bash(fakeCommandRunner{result: CommandResult{Shell: ShellBash, Engine: "bash"}})
	pwshDef, _ := Pwsh(fakeCommandRunner{result: CommandResult{Shell: ShellPwsh, Engine: "pwsh"}})
	if bashDef.Descriptor.MutationScope != agenttool.ToolMutationExternal || bashDef.Descriptor.Recovery != agenttool.ToolRecoveryNonIdempotent {
		t.Fatalf("shell desc=%#v", bashDef.Descriptor)
	}
	for _, tc := range []struct {
		def  agenttool.ToolDefinition
		name string
	}{{bashDef, "bash"}, {pwshDef, "pwsh"}} {
		info, _ := tc.def.Tool.Info(t.Context())
		s, _ := info.ToJSONSchema()
		if prop, ok := s.Properties.Get("description"); info.Name != tc.name || !ok || slices.Contains(s.Required, "description") || !strings.Contains(prop.Description, "user-facing description") {
			t.Fatalf("%s schema=%#v", tc.name, s)
		}
	}
	if _, args := shellCommand(ShellPwsh, "powershell.exe", "Get-ChildItem"); !slices.Contains(args, "-ExecutionPolicy") {
		t.Fatalf("pwsh fallback args=%v", args)
	}
	proj, err := commandToolResult(CommandResult{Status: ProcessStatusFailed, Shell: ShellBash, Engine: "bash", ExitCode: 7, Output: strings.Repeat("diagnostic", 200), Cwd: "."}, 512)
	first, _, _ := strings.Cut(proj.ModelContent, "\n")
	var penv processEnvelope
	if err != nil || len(proj.ModelContent) > 512 || json.Unmarshal([]byte(first), &penv) != nil || penv.ExitCode != 7 || !penv.OutputTruncated {
		t.Fatalf("process proj=%q env=%#v err=%v", proj.ModelContent, penv, err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("Bash assertions are Unix-specific")
	}
	root := t.TempDir()
	_ = os.Mkdir(filepath.Join(root, "sub"), 0o755)
	ws := mustOpenWorkspace(t, root)
	var guarded atomic.Int32
	runner := testkit.Must(NewLocalCommandRunner(CommandRunnerOptions{
		Workspace: ws, Shell: ShellBash,
		BaseEnvironment: []string{"PATH=" + os.Getenv("PATH"), "DENOVA_PROFILE_VALUE=from-login", "PWD=/stale"},
		Guard:           func(_ context.Context, fn func() error) error { guarded.Add(1); return fn() },
	}))(t)
	def, _ := Bash(runner)
	if r, err := def.Tool.Run(t.Context(), `{"command":"printf reusable"}`); err != nil || guarded.Load() != 1 || !strings.Contains(r.ModelContent, "reusable") || !strings.Contains(r.ModelContent, `"exit_code":0`) {
		t.Fatalf("bash ok=%#v guarded=%d err=%v", r, guarded.Load(), err)
	}
	if r, err := def.Tool.Run(t.Context(), `{"command":"printf diagnostic >&2; exit 7"}`); err != nil || !strings.Contains(r.ModelContent, `"exit_code":7`) || !strings.Contains(r.ModelContent, "diagnostic") {
		t.Fatalf("bash fail=%#v err=%v", r, err)
	}
	if r, err := runner.Run(t.Context(), CommandRequest{
		Command: `printf '%s|%s|%s:' "$DENOVA_PROFILE_VALUE" "$PWD" "$NOVA_V"; printf out; printf err >&2`,
		Cwd: "sub", Env: map[string]string{"DENOVA_PROFILE_VALUE": "override", "NOVA_V": "ok"},
	}, nil); err != nil || !strings.Contains(r.Output, "override|"+filepath.Join(ws.Root(), "sub")+"|ok:outerr") {
		t.Fatalf("env/cwd=%#v err=%v", r, err)
	}
	if r, err := runner.Run(t.Context(), CommandRequest{Command: `test -t 1 && printf pty-ok`, PTY: true}, nil); err != nil || !strings.Contains(r.Output, "pty-ok") {
		t.Fatalf("pty=%#v err=%v", r, err)
	}
	start := time.Now()
	if r, err := runner.Run(t.Context(), CommandRequest{Command: "sleep 5", TimeoutSeconds: 1}, nil); err != nil || r.Status != ProcessStatusTimedOut || time.Since(start) > 3*time.Second {
		t.Fatalf("timeout=%#v err=%v", r, err)
	}

	// Complete output artifact + safe failure handling.
	smallWS, _ := OpenWorkspaceWithOptions(WorkspaceOptions{Root: t.TempDir(), Limits: WorkspaceLimits{MaxResultBytes: 1024}})
	smallRun, _ := NewLocalCommandRunner(CommandRunnerOptions{Workspace: smallWS, Shell: ShellBash})
	store := &testArtifactStore{}
	cmd := `for ((i=0;i<200;i++)); do printf 'line-%03d-abcdefghijklmnopqrstuvwxyz\n' "$i"; done`
	r, err := smallRun.Run(agenttool.ContextWithToolArtifactStore(t.Context(), store), CommandRequest{Command: cmd}, nil)
	if err != nil || !r.OutputTruncated || r.Artifact == nil || !strings.Contains(store.content.String(), "line-199-abcdefghijklmnopqrstuvwxyz") {
		t.Fatalf("artifact run=%#v err=%v", r, err)
	}
	pr, err := commandToolResult(r, 1024)
	if err != nil || len(pr.ModelContent) > 1024 || len(pr.Artifacts) != 1 || strings.Contains(pr.ModelContent, r.Artifact.SHA256) {
		t.Fatalf("artifact proj=%#v err=%v", pr, err)
	}
	for _, tc := range []struct{ mode, want string }{
		{"write", agentschema.ToolArtifactFailureWrite},
		{"commit", agentschema.ToolArtifactFailureCommit},
	} {
		fr, err := smallRun.Run(agenttool.ContextWithToolArtifactStore(t.Context(), &testArtifactStore{mode: tc.mode}), CommandRequest{Command: cmd}, nil)
		fp, err2 := commandToolResult(fr, 1024)
		if err != nil || err2 != nil || fr.ArtifactError != tc.want || strings.Contains(string(fp.Details), "credential") || fp.Metadata.ArtifactPersistence == nil || fp.Metadata.ArtifactPersistence.FailureReason != tc.want {
			t.Fatalf("fail %s: fr=%#v fp=%#v err=%v/%v", tc.mode, fr, fp, err, err2)
		}
	}
	if _, err := smallRun.Run(agenttool.ContextWithToolArtifactStore(t.Context(), &testArtifactStore{mode: "begin"}), CommandRequest{Command: "printf hi"}, nil); err == nil || !strings.Contains(err.Error(), agentschema.ToolArtifactFailureBegin) || strings.Contains(err.Error(), "credential") {
		t.Fatalf("begin fail err=%v", err)
	}
}
