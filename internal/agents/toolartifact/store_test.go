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

func TestStateStorePublishVerifyRelocateAndConcurrentReplay(t *testing.T) {
	parent := t.TempDir()
	oldRoot, newRoot := filepath.Join(parent, "old-root"), filepath.Join(parent, "new-root")
	noErr(t, os.MkdirAll(oldRoot, 0o700))
	store, err := NewStateStore(oldRoot, "story/../../sensitive-title")
	noErr(t, err)
	req := agenttool.ToolArtifactRequest{ToolName: "read", ToolCallID: "call/../../42", Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput, MIMEType: "text/plain; charset=utf-8", Extension: "log"}
	ref := commitArtifact(t, store, req, "complete result")
	if filepath.IsAbs(ref.ReadablePath) || strings.Contains(ref.ReadablePath, "\\") || strings.Contains(ref.ReadablePath, "sensitive-title") || !strings.HasPrefix(ref.ReadablePath, "artifacts/scope-") || !ref.Complete {
		t.Fatalf("unsafe ref: %#v", ref)
	}
	noErr(t, store.VerifyToolArtifact(context.Background(), ref, req))
	forged := ref
	forged.ID = "forged"
	if store.VerifyToolArtifact(context.Background(), forged, req) == nil {
		t.Fatal("accepted forged ID")
	}

	att := commitArtifact(t, store, agenttool.ToolArtifactRequest{ToolName: "render", ToolCallID: "same", MIMEType: "image/png", Extension: "png"}, "a")
	out := commitArtifact(t, store, agenttool.ToolArtifactRequest{ToolName: "render", ToolCallID: "same", Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput, MIMEType: "text/plain", Extension: "txt"}, "b")
	raw := commitArtifact(t, store, agenttool.ToolArtifactRequest{ToolName: "render", ToolCallID: "same", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, MIMEType: "text/plain", Extension: "txt"}, "c")
	if att.Purpose != agentschema.ToolArtifactPurposeAttachment || att.ID == out.ID || out.ID == raw.ID || att.ID == raw.ID {
		t.Fatalf("purpose separation failed: %#v %#v %#v", att, out, raw)
	}

	noErr(t, os.Rename(oldRoot, newRoot))
	reopened, err := NewStateStore(newRoot, "story/../../sensitive-title")
	noErr(t, err)
	noErr(t, reopened.VerifyToolArtifact(context.Background(), ref, req))
	resolved, err := reopened.ResolveToolArtifactPath(context.Background(), ref.ReadablePath)
	noErr(t, err)
	assertContent(t, resolved, "complete result")
	if _, err := NewBoundedStore(t.TempDir(), filepath.Join(t.TempDir(), "artifacts")); err == nil {
		t.Fatal("accepted root outside boundary")
	}

	const writers = 8
	cStore, err := NewStateStore(t.TempDir(), "story-session-1")
	noErr(t, err)
	refs, errs := make(chan agentschema.ToolArtifactRef, writers), make(chan error, writers)
	var wg sync.WaitGroup
	for range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := cStore.BeginToolArtifact(context.Background(), agenttool.ToolArtifactRequest{ToolName: "read", ToolCallID: "same", Purpose: agentschema.ToolArtifactPurposeCompleteModelOutput, MIMEType: "text/plain", Extension: "txt"})
			if err != nil {
				errs <- err
				return
			}
			_, _ = w.Write([]byte("same output"))
			if r, err := w.Commit(); err != nil {
				errs <- err
			} else {
				refs <- r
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
	for r := range refs {
		if first.ID == "" {
			first = r
		} else if r.ID != first.ID || r.ReadablePath != first.ReadablePath || r.SHA256 != first.SHA256 {
			t.Fatalf("concurrent replay diverged: %#v vs %#v", first, r)
		}
	}

	if runtime.GOOS != "windows" {
		stateRoot := t.TempDir()
		_ = os.Chmod(stateRoot, 0o755)
		pStore, err := NewStateStore(stateRoot, "legacy")
		noErr(t, err)
		artRoot := filepath.Join(pStore.boundaryRoot, filepath.FromSlash(pStore.artifactRoot))
		noErr(t, os.MkdirAll(artRoot, 0o755))
		_ = os.Chmod(artRoot, 0o755)
		pReq := agenttool.ToolArtifactRequest{ToolName: "read", ToolCallID: "legacy", Purpose: agentschema.ToolArtifactPurposeCompleteToolOutput, MIMEType: "text/plain", Extension: "txt"}
		pRef := commitArtifact(t, pStore, pReq, "legacy")
		rp, err := pStore.ResolveToolArtifactPath(context.Background(), pRef.ReadablePath)
		noErr(t, err)
		_ = os.Chmod(artRoot, 0o755)
		_ = os.Chmod(rp, 0o644)
		commitArtifact(t, pStore, pReq, "legacy")
		for p, want := range map[string]os.FileMode{artRoot: 0o700, rp: 0o600, stateRoot: 0o755} {
			if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
				t.Fatalf("perm(%q)=%#o err=%v want=%#o", p, info.Mode().Perm(), err, want)
			}
		}
	}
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
	branchB := mustScope("game", WorkspaceScopeOwner{"story", "story/../../a"}, WorkspaceScopeOwner{"branch", "alt"})
	other := mustScope("game", WorkspaceScopeOwner{"story", "story-b"}, WorkspaceScopeOwner{"branch", "main"})

	pA, pB, pOther := writeScoped(branchA, "a", "branch a"), writeScoped(branchB, "b", "branch b"), writeScoped(other, "o", "other")
	if rootA, err := WorkspaceScopeRoot(ws, branchA); err != nil || strings.Contains(rootA, "../../a") || !strings.Contains(filepath.ToSlash(rootA), "/artifacts/game/story-") {
		t.Fatalf("rootA=%q err=%v", rootA, err)
	}
	noErr(t, RemoveWorkspaceScope(ws, branchA))
	if _, err := os.Stat(pA); !os.IsNotExist(err) {
		t.Fatal("branchA still exists")
	}
	assertContent(t, pB, "branch b")
	noErr(t, RemoveWorkspaceScope(ws, storyA))
	assertContent(t, pOther, "other")

	for _, tc := range []struct {
		ns     string
		owners []WorkspaceScopeOwner
	}{{"game", nil}, {"../game", []WorkspaceScopeOwner{{"story", "a"}}}, {"game", []WorkspaceScopeOwner{{"../story", "a"}}}, {"game", []WorkspaceScopeOwner{{Kind: "story"}}}} {
		if _, err := NewWorkspaceScope(tc.ns, tc.owners...); err == nil {
			t.Fatalf("accepted invalid scope %+v", tc)
		}
	}
	outside := t.TempDir()
	keep := filepath.Join(outside, "keep.txt")
	noErr(t, os.WriteFile(keep, []byte("keep"), 0o600))
	unsafe := mustScope("game", WorkspaceScopeOwner{"story", "unsafe"})
	uRoot, err := WorkspaceScopeRoot(ws, unsafe)
	noErr(t, err)
	_ = os.MkdirAll(filepath.Dir(uRoot), 0o700)
	if os.Symlink(outside, uRoot) == nil {
		if RemoveWorkspaceScope(ws, unsafe) == nil {
			t.Fatal("accepted symlink removal")
		}
		assertContent(t, keep, "keep")
	}
}
