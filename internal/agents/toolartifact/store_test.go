package toolartifact

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agenttool "github.com/alfredxw/denova/agent/tool"
)

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func commitArtifact(t *testing.T, store *Store, req agenttool.ToolArtifactRequest, body string) agentschema.ToolArtifactRef {
	t.Helper()
	w, err := store.BeginToolArtifact(context.Background(), req)
	noErr(t, err)
	_, err = w.Write([]byte(body))
	noErr(t, err)
	ref, err := w.Commit()
	noErr(t, err)
	return ref
}

func assertContent(t *testing.T, path, want string) {
	t.Helper()
	if got, err := os.ReadFile(path); err != nil || string(got) != want {
		t.Fatalf("artifact %q content=%q err=%v", path, got, err)
	}
}

func TestStateStorePublishVerifyRelocateAndPurposes(t *testing.T) {
	parent := t.TempDir()
	oldRoot, newRoot := filepath.Join(parent, "old-root"), filepath.Join(parent, "new-root")
	noErr(t, os.MkdirAll(oldRoot, 0o700))
	store, err := NewStateStore(oldRoot, "story/../../sensitive-title")
	noErr(t, err)
	req := agenttool.ToolArtifactRequest{
		ToolName: "read", ToolCallID: "call/../../42", Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput,
		MIMEType: "text/plain; charset=utf-8", Extension: "log",
	}
	ref := commitArtifact(t, store, req, "complete game tool result")
	if filepath.IsAbs(ref.ReadablePath) || strings.Contains(ref.ReadablePath, "\\") ||
		strings.Contains(ref.ReadablePath, "sensitive-title") || strings.Contains(ref.ReadablePath, "../") ||
		!strings.HasPrefix(ref.ReadablePath, "artifacts/scope-") || !ref.Complete || ref.Purpose != req.Purpose {
		t.Fatalf("unsafe or incomplete artifact ref: %#v", ref)
	}
	noErr(t, store.VerifyToolArtifact(context.Background(), ref, req))
	forged := ref
	forged.ID = "forged"
	if store.VerifyToolArtifact(context.Background(), forged, req) == nil {
		t.Fatal("accepted forged artifact ID")
	}

	att := commitArtifact(t, store, agenttool.ToolArtifactRequest{ToolName: "render", ToolCallID: "same-call", MIMEType: "image/png", Extension: "png"}, "att")
	out := commitArtifact(t, store, agenttool.ToolArtifactRequest{ToolName: "render", ToolCallID: "same-call", Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput, MIMEType: "text/plain", Extension: "txt"}, "out")
	raw := commitArtifact(t, store, agenttool.ToolArtifactRequest{ToolName: "render", ToolCallID: "same-call", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, MIMEType: "text/plain", Extension: "txt"}, "raw")
	if att.Purpose != agentschema.ToolArtifactPurposeAttachment || att.ID == out.ID || out.ID == raw.ID || att.ID == raw.ID {
		t.Fatalf("artifact purpose separation failed: %#v %#v %#v", att, out, raw)
	}

	noErr(t, os.Rename(oldRoot, newRoot))
	reopened, err := NewStateStore(newRoot, "story/../../sensitive-title")
	noErr(t, err)
	noErr(t, reopened.VerifyToolArtifact(context.Background(), ref, req))
	resolved, err := reopened.ResolveToolArtifactPath(context.Background(), ref.ReadablePath)
	noErr(t, err)
	assertContent(t, resolved, "complete game tool result")

	if _, err := NewBoundedStore(t.TempDir(), filepath.Join(t.TempDir(), "artifacts")); err == nil {
		t.Fatal("bounded store accepted root outside boundary")
	}
}

func TestStateStoreConcurrentReplayAndPermissionRepair(t *testing.T) {
	store, err := NewStateStore(t.TempDir(), "story-session-1")
	noErr(t, err)
	const writers = 8
	refs, errs := make(chan agentschema.ToolArtifactRef, writers), make(chan error, writers)
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := store.BeginToolArtifact(context.Background(), agenttool.ToolArtifactRequest{
				ToolName: "read", ToolCallID: "same-call", Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput,
				MIMEType: "text/plain", Extension: "txt",
			})
			if err != nil {
				errs <- err
				return
			}
			if _, err := w.Write([]byte("same output")); err != nil {
				_ = w.Abort()
				errs <- err
				return
			}
			if ref, err := w.Commit(); err != nil {
				errs <- err
			} else {
				refs <- ref
			}
		}()
	}
	wg.Wait()
	close(refs)
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	var first agentschema.ToolArtifactRef
	count := 0
	for ref := range refs {
		if count == 0 {
			first = ref
		} else if ref.ID != first.ID || ref.ReadablePath != first.ReadablePath || ref.SHA256 != first.SHA256 {
			t.Fatalf("concurrent replay diverged: %#v vs %#v", first, ref)
		}
		count++
	}
	if count != writers {
		t.Fatalf("committed = %d, want %d", count, writers)
	}

	if runtime.GOOS == "windows" {
		return
	}
	assertPerm := func(p string, want os.FileMode) {
		t.Helper()
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Fatalf("perm(%q) = %#o (err=%v), want %#o", p, info.Mode().Perm(), err, want)
		}
	}
	stateRoot := t.TempDir()
	_ = os.Chmod(stateRoot, 0o755)
	pStore, err := NewStateStore(stateRoot, "legacy-permission-scope")
	noErr(t, err)
	artRoot := filepath.Join(pStore.boundaryRoot, filepath.FromSlash(pStore.artifactRoot))
	artParent := filepath.Dir(artRoot)
	noErr(t, os.MkdirAll(artRoot, 0o755))
	_ = os.Chmod(artParent, 0o755)
	_ = os.Chmod(artRoot, 0o755)

	req := agenttool.ToolArtifactRequest{ToolName: "read", ToolCallID: "legacy-call", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, MIMEType: "text/plain", Extension: "txt"}
	ref := commitArtifact(t, pStore, req, "legacy output")
	runtimePath, err := pStore.ResolveToolArtifactPath(context.Background(), ref.ReadablePath)
	noErr(t, err)
	assertPerm(artRoot, 0o700)
	assertPerm(stateRoot, 0o755)
	assertPerm(artParent, 0o755)
	assertPerm(runtimePath, 0o600)

	_ = os.Chmod(artRoot, 0o755)
	_ = os.Chmod(runtimePath, 0o644)
	if replayed := commitArtifact(t, pStore, req, "legacy output"); replayed.ID != ref.ID || replayed.ReadablePath != ref.ReadablePath {
		t.Fatalf("replayed changed identity: %#v vs %#v", ref, replayed)
	}
	assertPerm(artRoot, 0o700)
	assertPerm(runtimePath, 0o600)
	assertPerm(stateRoot, 0o755)
	assertPerm(artParent, 0o755)
}

func TestWorkspaceScopeOwnershipIsolationSymlinkAndValidation(t *testing.T) {
	ws := t.TempDir()
	mustScope := func(ns string, owners ...WorkspaceScopeOwner) WorkspaceScope {
		s, err := NewWorkspaceScope(ns, owners...)
		noErr(t, err)
		return s
	}
	writeScoped := func(s WorkspaceScope, callID, body string) string {
		st, err := NewWorkspaceScopeStore(ws, s)
		noErr(t, err)
		ref := commitArtifact(t, st, agenttool.ToolArtifactRequest{ToolName: "read", ToolCallID: callID, Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput, MIMEType: "text/plain", Extension: "txt"}, body)
		p, err := st.ResolveToolArtifactPath(context.Background(), ref.ReadablePath)
		noErr(t, err)
		return p
	}

	storyA := mustScope("game", WorkspaceScopeOwner{"story", "story/../../a"})
	branchA := mustScope("game", WorkspaceScopeOwner{"story", "story/../../a"}, WorkspaceScopeOwner{"branch", "main"})
	branchB := mustScope("game", WorkspaceScopeOwner{"story", "story/../../a"}, WorkspaceScopeOwner{"branch", "alternate"})
	other := mustScope("game", WorkspaceScopeOwner{"story", "story-b"}, WorkspaceScopeOwner{"branch", "main"})

	pA, pB, pOther := writeScoped(branchA, "a", "branch a"), writeScoped(branchB, "b", "branch b"), writeScoped(other, "o", "other story")
	if rootA, err := WorkspaceScopeRoot(ws, branchA); err != nil || strings.Contains(rootA, "../../a") || !strings.Contains(filepath.ToSlash(rootA), "/artifacts/game/story-") {
		t.Fatalf("unexpected scope root %q err=%v", rootA, err)
	}
	noErr(t, RemoveWorkspaceScope(ws, branchA))
	if _, err := os.Stat(pA); !os.IsNotExist(err) {
		t.Fatalf("removed branch artifact still exists: %v", err)
	}
	assertContent(t, pB, "branch b")
	assertContent(t, pOther, "other story")

	noErr(t, RemoveWorkspaceScope(ws, storyA))
	if r, _ := WorkspaceScopeRoot(ws, storyA); func() bool { _, e := os.Stat(r); return !os.IsNotExist(e) }() {
		t.Fatal("removed story scope still exists")
	}
	assertContent(t, pOther, "other story")

	for _, tc := range []struct {
		ns     string
		owners []WorkspaceScopeOwner
	}{
		{"game", nil},
		{"../game", []WorkspaceScopeOwner{{"story", "a"}}},
		{"game", []WorkspaceScopeOwner{{"../story", "a"}}},
		{"game", []WorkspaceScopeOwner{{Kind: "story"}}},
	} {
		if _, err := NewWorkspaceScope(tc.ns, tc.owners...); err == nil {
			t.Fatalf("accepted invalid scope ns=%q owners=%#v", tc.ns, tc.owners)
		}
	}

	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	noErr(t, os.WriteFile(keep, []byte("keep"), 0o600))
	unsafeScope := mustScope("game", WorkspaceScopeOwner{"story", "unsafe"})
	unsafeRoot, err := WorkspaceScopeRoot(ws, unsafeScope)
	noErr(t, err)
	_ = os.MkdirAll(filepath.Dir(unsafeRoot), 0o700)
	if os.Symlink(outside, unsafeRoot) == nil {
		if RemoveWorkspaceScope(ws, unsafeScope) == nil {
			t.Fatal("scope removal accepted symlink target")
		}
		assertContent(t, keep, "keep")
	}
}
