package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"denova/internal/agents"
	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentexecution "denova/internal/agents/execution"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"
	reviewapp "denova/internal/app/review"
	"denova/internal/book"
	"denova/internal/book/lore"
	workspacelayout "denova/internal/workspace"
	"denova/internal/workspace/comments"
	workspacefs "denova/internal/workspace/fs"

	agentmodel "github.com/alfredxw/denova/agent/model"
)

func bookReviewRuntime(workspace string, sess *session.Session) reviewapp.Runtime {
	sessionID := ""
	if sess != nil {
		sessionID = sess.ID
	}
	return reviewapp.Runtime{
		Workspace:   workspace,
		StateRoot:   workspacelayout.Dir(workspace),
		SessionID:   sessionID,
		BookService: book.NewService(workspace),
	}
}

func TestDocumentReviewFeedbackResolvesCurrentAnchorAndConsumesAfterCommit(t *testing.T) {
	workspace := t.TempDir()
	stateRoot := workspacelayout.Dir(workspace)
	path := "chapters/ch01.md"
	before := "Alpha target Omega\n"
	if err := os.MkdirAll(filepath.Join(workspace, "chapters"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, filepath.FromSlash(path)), []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := comments.ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })
	start := len("Alpha ")
	beforeRev := workspacefs.Revision([]byte(before))
	comment, err := store.Add(comments.AddRequest{
		Target: comments.Target{Kind: comments.TargetKindFile, Path: path},
		Body:   "Make this image more specific.",
		Anchor: comments.Anchor{
			Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
			ContentSHA256: beforeRev, Start: start, End: start + len("target"), Quote: "target",
			Prefix: "Alpha ", Suffix: " Omega\n", DisplayQuote: "target", EditorFrom: 7, EditorTo: 13,
		},
	}, &comments.Snapshot{Content: before, Revision: beforeRev})
	if err != nil {
		t.Fatal(err)
	}
	after := "Intro\n" + before
	if err := os.WriteFile(filepath.Join(workspace, filepath.FromSlash(path)), []byte(after), 0o644); err != nil {
		t.Fatal(err)
	}

	runtime := bookReviewRuntime(workspace, nil)
	req := agentchat.ChatRequest{CommentIDs: []string{comment.ID}}
	if err := reviewapp.Resolve(context.Background(), runtime, &req); err != nil {
		t.Fatal(err)
	}
	if len(req.ResolvedReviewFeedback) != 1 {
		t.Fatalf("resolved document feedback = %#v", req.ResolvedReviewFeedback)
	}
	resolved := req.ResolvedReviewFeedback[0]
	if resolved.Target.Kind != comments.TargetKindFile || resolved.Target.Path != path || resolved.Body != comment.Body || resolved.Anchor.ContentSHA256 != workspacefs.Revision([]byte(after)) || resolved.Anchor.Start != len("Intro\nAlpha ") {
		t.Fatalf("document anchor was not projected from the canonical file: %#v", resolved)
	}
	if err := reviewapp.Consume(context.Background(), runtime, req, "effect-doc-review"); err != nil {
		t.Fatal(err)
	}
	if pending := store.List(comments.Filter{}); len(pending) != 0 {
		t.Fatalf("document feedback remained pending after commit: %#v", pending)
	}
}

func TestLoreReviewFeedbackResolvesStructuredTargetAndCurrentAnchor(t *testing.T) {
	workspace := t.TempDir()
	stateRoot := workspacelayout.Dir(workspace)
	loreStore := lore.NewStore(workspace)
	disabled := false
	item, err := loreStore.Create(lore.ItemInput{
		ID: "hero", Enabled: &disabled, Type: "character", Name: "林川", Content: "谨慎的旅人。\n他害怕失去同伴。",
	})
	if err != nil {
		t.Fatal(err)
	}
	quote := "害怕失去同伴"
	start := len("谨慎的旅人。\n他")
	commentStore, err := comments.ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })
	beforeRev := workspacefs.Revision([]byte(item.Content))
	comment, err := commentStore.Add(comments.AddRequest{
		Target: comments.Target{Kind: comments.TargetKindLore, LoreID: item.ID, Field: comments.TargetFieldLoreContent},
		Body:   "说明这种恐惧来自哪次事件。",
		Anchor: comments.Anchor{
			Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
			ContentSHA256: beforeRev, Start: start, End: start + len(quote), Quote: quote,
			Prefix: "。\n他", Suffix: "。", DisplayQuote: quote,
		},
	}, &comments.Snapshot{Content: item.Content, Revision: beforeRev})
	if err != nil {
		t.Fatal(err)
	}
	updatedContent := "角色底色：\n" + item.Content
	if _, err := loreStore.Update(item.ID, lore.ItemInput{
		Type: item.Type, Name: item.Name, Content: updatedContent, BaseRevision: item.UpdatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	afterRev := workspacefs.Revision([]byte(updatedContent))

	runtime := bookReviewRuntime(workspace, nil)
	req := agentchat.ChatRequest{CommentIDs: []string{comment.ID}}
	if err := reviewapp.Resolve(context.Background(), runtime, &req); err != nil {
		t.Fatal(err)
	}
	resolved := req.ResolvedReviewFeedback[0]
	if resolved.Target.Kind != comments.TargetKindLore || resolved.Target.LoreID != item.ID || resolved.Target.Field != comments.TargetFieldLoreContent || resolved.Target.Name != item.Name {
		t.Fatalf("resolved lore target = %#v", resolved.Target)
	}
	if resolved.Target.Snapshot == nil || resolved.Target.Snapshot.Revision != afterRev || resolved.Target.Snapshot.Content != updatedContent {
		t.Fatalf("disabled lore target is missing its canonical review snapshot: %#v", resolved.Target)
	}
	if resolved.Anchor.ContentSHA256 != afterRev || resolved.Anchor.Start != len("角色底色：\n")+start || resolved.Body != comment.Body {
		t.Fatalf("resolved lore feedback = %#v", resolved)
	}
}

func TestReviewFeedbackResolvesAndConsumesDocumentAndDiffSelectionsTogether(t *testing.T) {
	workspace := t.TempDir()
	stateRoot := workspacelayout.Dir(workspace)
	changePath := "chapters/change.md"
	documentPath := "chapters/document.md"
	if err := os.MkdirAll(filepath.Join(workspace, "chapters"), 0o755); err != nil {
		t.Fatal(err)
	}
	documentContent := "Alpha target Omega\n"
	if err := os.WriteFile(filepath.Join(workspace, filepath.FromSlash(documentPath)), []byte(documentContent), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := comments.ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })

	afterRev := workspacefs.Revision([]byte("after"))
	diffComment, err := store.Add(comments.AddRequest{
		Target:    comments.Target{Kind: comments.TargetKindDiff, Path: changePath, SnapshotID: "run-1", Side: comments.SideAfter},
		SessionID: "session-1",
		Body:      "Clarify the diff transition.",
		Anchor: comments.Anchor{
			Encoding: comments.AnchorEncodingUTF8, ContentSHA256: afterRev,
			Start: 0, End: len("after"), Quote: "after",
		},
	}, &comments.Snapshot{Content: "after", Revision: afterRev})
	if err != nil {
		t.Fatal(err)
	}

	docRev := workspacefs.Revision([]byte(documentContent))
	documentStart := len("Alpha ")
	documentComment, err := store.Add(comments.AddRequest{
		Target: comments.Target{Kind: comments.TargetKindFile, Path: documentPath},
		Body:   "Make the document image more specific.",
		Anchor: comments.Anchor{
			Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
			ContentSHA256: docRev, Start: documentStart, End: documentStart + len("target"),
			Quote: "target", Prefix: "Alpha ", Suffix: " Omega\n", DisplayQuote: "target",
		},
	}, &comments.Snapshot{Content: documentContent, Revision: docRev})
	if err != nil {
		t.Fatal(err)
	}

	runtime := bookReviewRuntime(workspace, &session.Session{ID: "session-1"})
	req := agentchat.ChatRequest{CommentIDs: []string{" " + diffComment.ID, diffComment.ID, documentComment.ID}}
	if err := reviewapp.Resolve(context.Background(), runtime, &req); err != nil {
		t.Fatal(err)
	}
	if len(req.CommentIDs) != 2 || len(req.ResolvedReviewFeedback) != 2 || req.ResolvedReviewFeedback.CommentCount() != 2 {
		t.Fatalf("resolved feedback = %#v ids=%#v", req.ResolvedReviewFeedback, req.CommentIDs)
	}
	if err := reviewapp.Consume(context.Background(), runtime, req, "effect-mixed-review"); err != nil {
		t.Fatal(err)
	}
	if pending := store.List(comments.Filter{}); len(pending) != 0 {
		t.Fatalf("feedback was not consumed atomically: %#v", pending)
	}
}

func TestCommittedReviewFeedbackPersistsWithUserMessageAndDisappearsAfterReload(t *testing.T) {
	workspace := t.TempDir()
	stateRoot := workspacelayout.Dir(workspace)
	path := "chapters/ch01.md"
	store, err := comments.ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })
	afterRev := workspacefs.Revision([]byte("after"))
	comment, err := store.Add(comments.AddRequest{
		Target:    comments.Target{Kind: comments.TargetKindDiff, Path: path, SnapshotID: "run-1", Side: comments.SideAfter},
		SessionID: "session-1",
		Body:      "Clarify the transition.",
		Anchor:    comments.Anchor{Encoding: comments.AnchorEncodingUTF8, ContentSHA256: afterRev, Start: 2, End: 5, Quote: "ter"},
	}, &comments.Snapshot{Content: "after", Revision: afterRev})
	if err != nil {
		t.Fatal(err)
	}

	sessionDir := filepath.Join(t.TempDir(), "sessions")
	sessionStore, err := session.NewStore(sessionDir)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := sessionStore.GetOrCreate("session-1")
	if err != nil {
		t.Fatal(err)
	}
	runtime := reviewapp.Runtime{Workspace: workspace, StateRoot: stateRoot, SessionID: sess.ID}
	req := agentchat.ChatRequest{
		CommandID: "review-feedback-commit", Message: "Please handle this review comment.",
		CommentIDs: []string{comment.ID},
	}
	if err := reviewapp.Resolve(context.Background(), runtime, &req); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var callbackSawDurableReference bool
	var emittedEventTypes []string
	options := reviewapp.BindInputCommit(agentrun.Options{
		AgentKind: agentrun.AgentKindIDE,
		ProjectID: "project-test",
		SessionID: sess.ID,
		Workspace: workspace,
	}, runtime, req)
	consumeFeedback := options.InputCommitEffect
	options.InputCommitEffect = agentrun.InputCommitEffectFuncs{ApplyFunc: func(ctx context.Context, effect agentrun.InputCommitEffectRequest) error {
		history := sess.History()
		if len(history) != 1 || len(history[0].UserReferences) != 1 {
			return fmt.Errorf("review reference was not durable before comment consumption: %#v", history)
		}
		callbackSawDurableReference = history[0].UserReferences[0].ID == comment.ID
		return consumeFeedback.Apply(ctx, effect)
	}}
	executionRuntime := agentexecution.NewEphemeralRuntime()
	t.Cleanup(func() { _ = executionRuntime.Close(context.Background()) })
	operation, err := startPublicExecutionCycle(
		executionRuntime, ctx, &reviewFeedbackCommitChatModel{},
		agentconversation.NewSessionConversation(sess), nil, req, options,
		func(event agentrun.Event) { emittedEventTypes = append(emittedEventTypes, event.Type) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if outcome := operation.Wait(ctx); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("review feedback execution outcome = %#v", outcome)
	}
	if !callbackSawDurableReference {
		t.Fatal("comment consumption ran before the durable user-message reference was visible")
	}
	workspaceChangeIndex, doneIndex := -1, -1
	for index, eventType := range emittedEventTypes {
		switch eventType {
		case "workspace_change":
			if workspaceChangeIndex < 0 {
				workspaceChangeIndex = index
			}
		case "done":
			if doneIndex < 0 {
				doneIndex = index
			}
		}
	}
	if workspaceChangeIndex < 0 || doneIndex < 0 || workspaceChangeIndex >= doneIndex {
		t.Fatalf("review consumption event must precede terminal done: %v", emittedEventTypes)
	}

	reloadedStore, err := session.NewStore(sessionDir)
	if err != nil {
		t.Fatal(err)
	}
	reloadedSession, err := reloadedStore.Get("session-1")
	if err != nil {
		t.Fatal(err)
	}
	history := reloadedSession.History()
	if len(history) != 3 || len(history[0].UserReferences) != 1 || history[1].Role != "assistant" || history[2].Role != "execution_summary" {
		t.Fatalf("reloaded user message lost review references: %#v", history)
	}
	reference := history[0].UserReferences[0]
	if reference.Kind != "review_comment" || reference.ID != comment.ID || reference.Label != path || reference.Detail != comment.Body {
		t.Fatalf("reloaded review reference = %#v", reference)
	}

	comments.ForgetStore(stateRoot)
	reloadedComments, err := comments.ForStore(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	if pending := reloadedComments.List(comments.Filter{}); len(pending) != 0 {
		t.Fatalf("submitted comment reappeared after store reload: %#v", pending)
	}
}

type reviewFeedbackCommitChatModel struct{}

func (*reviewFeedbackCommitChatModel) Generate(context.Context, []*agents.Message, ...agentmodel.ModelOption) (*agents.Message, error) {
	return agents.AssistantMessage("Acknowledged.", nil), nil
}

func (*reviewFeedbackCommitChatModel) Stream(context.Context, []*agents.Message, ...agentmodel.ModelOption) (*agents.StreamReader[*agents.Message], error) {
	return agents.StreamReaderFromArray([]*agents.Message{agents.AssistantMessage("Acknowledged.", nil)}), nil
}

func TestResolveReviewFeedbackRejectsForgedCommentWithinCapturedRuntime(t *testing.T) {
	workspace := t.TempDir()
	stateRoot := workspacelayout.Dir(workspace)
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })
	req := agentchat.ChatRequest{CommentIDs: []string{"forged"}}
	var cmtErr *comments.Error
	runtime := reviewapp.Runtime{Workspace: workspace, StateRoot: stateRoot, SessionID: "session-1"}
	if err := reviewapp.Resolve(context.Background(), runtime, &req); !errors.As(err, &cmtErr) || cmtErr.Code != comments.ErrorCodeNotFound {
		t.Fatalf("forged feedback error=%v", err)
	}

	err := reviewapp.Resolve(context.Background(), runtime, &req)
	if !errors.As(err, &cmtErr) || cmtErr.Code != comments.ErrorCodeNotFound || errors.Is(err, ErrWorkspaceChanged) {
		t.Fatalf("captured runtime lookup error=%v", err)
	}
}

func TestDocumentReviewFeedbackRetainsHistoricalQuotesAfterEdits(t *testing.T) {
	const before = "Alpha target Omega\nUnchanged note\n"
	for _, test := range []struct{ name, after string }{
		{"surrounding text changed", "New context target Omega\nUnchanged note\n"},
		{"quoted text rewritten", "Alpha revised image Omega\nUnchanged note\n"},
		{"quoted text deleted", "Unchanged note\n"},
		{"quoted context duplicated", "Alpha target Omega\nAlpha target Omega\nUnchanged note\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, workspace := context.Background(), t.TempDir()
			stateRoot, path := workspacelayout.Dir(workspace), "chapter.md"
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
				Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8, ContentSHA256: snapshot.Revision,
				Start: len("Alpha "), End: len("Alpha target"), Quote: "target", Prefix: "Alpha ", Suffix: " Omega\n", DisplayQuote: "target",
			}
			historical, err := store.Add(comments.AddRequest{Target: comments.Target{Kind: comments.TargetKindFile, Path: path}, Body: "Make this image more specific.", Anchor: anchor}, &snapshot)
			if err != nil {
				t.Fatal(err)
			}
			current, err := store.Add(comments.AddRequest{
				Target: historical.Target, Body: "Keep this note.",
				Anchor: comments.Anchor{Kind: anchor.Kind, Encoding: anchor.Encoding, ContentSHA256: anchor.ContentSHA256, Start: len("Alpha target Omega\n"), End: len(before) - 1, Quote: "Unchanged note", DisplayQuote: "Unchanged note"},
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
			if block, ok := request.ResolvedReviewFeedback.ModelContextBlock(); !ok || !strings.Contains(block, `"anchor_status":"historical"`) || !strings.Contains(block, `"anchor_status":"current"`) {
				t.Fatalf("model cannot distinguish historical and current anchors: %s", block)
			}
			if stored, err := store.GetPendingByIDs([]string{historical.ID}); err != nil || len(stored) != 1 || !reflect.DeepEqual(stored[0].Anchor, historical.Anchor) {
				t.Fatalf("projection changed stored quote: %#v err=%v", stored, err)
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
