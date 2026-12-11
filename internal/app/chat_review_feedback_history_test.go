package app

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	agentchat "denova/internal/agents/chat"
	reviewapp "denova/internal/app/review"
	workspacelayout "denova/internal/workspace"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"
)

func TestDocumentReviewFeedbackRetainsHistoricalQuotesAfterEdits(t *testing.T) {
	const before = "Alpha target Omega\nUnchanged note\n"
	for _, test := range []struct {
		name  string
		after string
	}{
		{name: "surrounding text changed", after: "New context target Omega\nUnchanged note\n"},
		{name: "quoted text rewritten", after: "Alpha revised image Omega\nUnchanged note\n"},
		{name: "quoted text deleted", after: "Unchanged note\n"},
		{name: "quoted context duplicated", after: "Alpha target Omega\nAlpha target Omega\nUnchanged note\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			workspace := t.TempDir()
			stateRoot := workspacelayout.Dir(workspace)
			path := "chapter.md"
			file := filepath.Join(workspace, path)
			if err := os.WriteFile(file, []byte(before), 0o644); err != nil {
				t.Fatal(err)
			}
			store, err := comments.ForStore(stateRoot)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { comments.ForgetStore(stateRoot) })
			snapshot := comments.Snapshot{Content: before, Revision: workspacefs.Revision([]byte(before))}
			anchor := comments.Anchor{
				Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
				ContentSHA256: snapshot.Revision, Start: len("Alpha "), End: len("Alpha target"),
				Quote: "target", Prefix: "Alpha ", Suffix: " Omega\n", DisplayQuote: "target",
			}
			historical, err := store.Add(comments.AddRequest{
				Target: comments.Target{Kind: comments.TargetKindFile, Path: path},
				Body:   "Make this image more specific.", Anchor: anchor,
			}, &snapshot)
			if err != nil {
				t.Fatal(err)
			}
			current, err := store.Add(comments.AddRequest{
				Target: historical.Target, Body: "Keep this note.",
				Anchor: comments.Anchor{
					Kind: anchor.Kind, Encoding: anchor.Encoding, ContentSHA256: anchor.ContentSHA256,
					Start: len("Alpha target Omega\n"), End: len(before) - 1,
					Quote: "Unchanged note", DisplayQuote: "Unchanged note",
				},
			}, &snapshot)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(test.after), 0o644); err != nil {
				t.Fatal(err)
			}
			runtime := bookReviewRuntime(workspace, nil)
			request := agentchat.ChatRequest{CommentIDs: []string{historical.ID, current.ID}}
			if err := reviewapp.Resolve(ctx, runtime, &request); err != nil {
				t.Fatalf("edited source blocked feedback submission: %v", err)
			}
			resolved := request.ResolvedReviewFeedback
			if len(resolved) != 2 || resolved[0].Body != historical.Body || resolved[0].Anchor.Quote != anchor.Quote || resolved[0].Anchor.ContentSHA256 != anchor.ContentSHA256 || resolved[1].Body != current.Body {
				t.Fatalf("review instructions or original quote lost: %#v", resolved)
			}
			block, ok := request.ResolvedReviewFeedback.ModelContextBlock()
			if !ok || !strings.Contains(block, `"anchor_status":"historical"`) || !strings.Contains(block, `"anchor_status":"current"`) {
				t.Fatalf("model cannot distinguish historical and current anchors: %s", block)
			}
			stored, err := store.GetPendingByIDs([]string{historical.ID})
			if err != nil || len(stored) != 1 || !reflect.DeepEqual(stored[0].Anchor, historical.Anchor) {
				t.Fatalf("projection changed the stored source quote: %#v err=%v", stored, err)
			}
			if err := reviewapp.Consume(ctx, runtime, request, "effect-historical-review"); err != nil {
				t.Fatal(err)
			}
			if pending := store.List(comments.Filter{}); len(pending) != 0 {
				t.Fatalf("submitted historical feedback remained pending: %#v", pending)
			}
		})
	}
}
