package reviewapp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	"denova/internal/book"
	workspacelayout "denova/internal/workspace"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

func TestReviewInputEffectAtomicallyConsumesMixedCommentsAndIsIdempotent(t *testing.T) {
	ctx := context.Background()
	workspace := t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, "chapters"), 0o755); err != nil {
		t.Fatal(err)
	}
	documentPath := "chapters/document.md"
	documentContent := "Alpha target Omega\n"
	if err := os.WriteFile(filepath.Join(workspace, documentPath), []byte(documentContent), 0o644); err != nil {
		t.Fatal(err)
	}
	stateRoot := workspacelayout.Dir(workspace)
	store, err := comments.ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })

	diffComment, err := store.Add(comments.AddRequest{
		Target: comments.Target{
			Kind:       comments.TargetKindDiff,
			Path:       "chapters/change.md",
			SnapshotID: "run-effect",
			Side:       comments.SideAfter,
		},
		SessionID: "session-effect",
		Body:      "diff review",
	}, &comments.Snapshot{Content: "after", Revision: workspacefs.Revision([]byte("after"))})
	if err != nil {
		t.Fatal(err)
	}
	docRev := workspacefs.Revision([]byte(documentContent))
	documentComment, err := store.Add(comments.AddRequest{
		Target: comments.Target{Kind: comments.TargetKindFile, Path: documentPath},
		Body:   "document review",
		Anchor: comments.Anchor{
			Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
			ContentSHA256: docRev, Start: len("Alpha "), End: len("Alpha target"),
			Quote: "target", Prefix: "Alpha ", Suffix: " Omega\n", DisplayQuote: "target",
		},
	}, &comments.Snapshot{Content: documentContent, Revision: docRev})
	if err != nil {
		t.Fatal(err)
	}

	request := agentchat.ChatRequest{
		CommentIDs: []string{diffComment.ID, documentComment.ID},
	}
	runtime := Runtime{
		Workspace: workspace, StateRoot: stateRoot, SessionID: "session-effect",
		BookService: book.NewService(workspace),
	}
	if err := Resolve(ctx, runtime, &request); err != nil {
		t.Fatal(err)
	}
	if len(request.ResolvedReviewFeedback) != 2 {
		t.Fatalf("resolved comments = %#v", request.ResolvedReviewFeedback)
	}
	effect := agentrun.InputCommitEffectRequest{CommandID: "command", OperationID: "operation", Cycle: 1, Hash: "canonical-hash"}
	effectID, err := effect.ID()
	if err != nil {
		t.Fatal(err)
	}
	if err := Consume(ctx, runtime, request, effectID); err != nil {
		t.Fatalf("first consume failed: %v", err)
	}
	// Replaying the same durable effectID after a crash must succeed idempotently.
	if err := Consume(ctx, runtime, request, effectID); err != nil {
		t.Fatalf("idempotent replay failed: %v", err)
	}
	if pending := store.List(comments.Filter{}); len(pending) != 0 {
		t.Fatalf("pending comments remain after consume: %#v", pending)
	}
	// A different effectID attempting to consume already-consumed comments must fail.
	if err := Consume(ctx, runtime, request, "different-effect"); err == nil {
		t.Fatal("expected conflict when consuming with a different effectID")
	}
}
