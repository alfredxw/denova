package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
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

func bookReviewRuntime(workspace, sessionID string) reviewapp.Runtime {
	return reviewapp.Runtime{
		Workspace: workspace, StateRoot: workspacelayout.Dir(workspace), SessionID: sessionID, BookService: book.NewService(workspace),
	}
}

func newTestCommentsStore(t *testing.T) (string, string, *comments.Service) {
	t.Helper()
	workspace := t.TempDir()
	stateRoot := workspacelayout.Dir(workspace)
	store := must(comments.ForStore(stateRoot))(t)
	t.Cleanup(func() { comments.ForgetStore(stateRoot) })
	return workspace, stateRoot, store
}

func addFileComment(t *testing.T, store *comments.Service, path, content, body, quote, prefix, suffix string, start int) comments.Comment {
	t.Helper()
	rev := workspacefs.Revision([]byte(content))
	return must(store.Add(comments.AddRequest{
		Target: comments.Target{Kind: comments.TargetKindFile, Path: path}, Body: body,
		Anchor: comments.Anchor{
			Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
			ContentSHA256: rev, Start: start, End: start + len(quote), Quote: quote,
			Prefix: prefix, Suffix: suffix, DisplayQuote: quote, EditorFrom: 7, EditorTo: 13,
		},
	}, &comments.Snapshot{Content: content, Revision: rev}))(t)
}

func addDiffComment(t *testing.T, store *comments.Service, path, body, quote string, start int) comments.Comment {
	t.Helper()
	rev := workspacefs.Revision([]byte("after"))
	return must(store.Add(comments.AddRequest{
		Target:    comments.Target{Kind: comments.TargetKindDiff, Path: path, SnapshotID: "run-1", Side: comments.SideAfter},
		SessionID: "session-1", Body: body,
		Anchor: comments.Anchor{Encoding: comments.AnchorEncodingUTF8, ContentSHA256: rev, Start: start, End: start + len(quote), Quote: quote},
	}, &comments.Snapshot{Content: "after", Revision: rev}))(t)
}

func TestDocumentReviewFeedbackResolvesCurrentAnchorAndConsumesAfterCommit(t *testing.T) {
	workspace, _, store := newTestCommentsStore(t)
	path, before := "chapters/ch01.md", "Alpha target Omega\n"
	mustWriteFile(t, filepath.Join(workspace, filepath.FromSlash(path)), []byte(before))
	comment := addFileComment(t, store, path, before, "Make this image more specific.", "target", "Alpha ", " Omega\n", len("Alpha "))
	after := "Intro\n" + before
	mustWriteFile(t, filepath.Join(workspace, filepath.FromSlash(path)), []byte(after))

	runtime := bookReviewRuntime(workspace, "")
	req := agentchat.ChatRequest{CommentIDs: []string{comment.ID}}
	mustOK(t, reviewapp.Resolve(t.Context(), runtime, &req))
	if len(req.ResolvedReviewFeedback) != 1 {
		t.Fatalf("resolved document feedback = %#v", req.ResolvedReviewFeedback)
	}
	if r := req.ResolvedReviewFeedback[0]; r.Target.Kind != comments.TargetKindFile || r.Target.Path != path || r.Body != comment.Body || r.Anchor.ContentSHA256 != workspacefs.Revision([]byte(after)) || r.Anchor.Start != len("Intro\nAlpha ") {
		t.Fatalf("document anchor was not projected from the canonical file: %#v", r)
	}
	mustOK(t, reviewapp.Consume(t.Context(), runtime, req, "effect-doc-review"))
	if pending := store.List(comments.Filter{}); len(pending) != 0 {
		t.Fatalf("document feedback remained pending after commit: %#v", pending)
	}
}

func TestLoreReviewFeedbackResolvesStructuredTargetAndCurrentAnchor(t *testing.T) {
	workspace, _, commentStore := newTestCommentsStore(t)
	loreStore, disabled := lore.NewStore(workspace), false
	item := must(loreStore.Create(lore.ItemInput{
		ID: "hero", Enabled: &disabled, Type: "character", Name: "林川", Content: "谨慎的旅人。\n他害怕失去同伴。",
	}))(t)
	quote, start, beforeRev := "害怕失去同伴", len("谨慎的旅人。\n他"), workspacefs.Revision([]byte(item.Content))
	comment := must(commentStore.Add(comments.AddRequest{
		Target: comments.Target{Kind: comments.TargetKindLore, LoreID: item.ID, Field: comments.TargetFieldLoreContent},
		Body:   "说明这种恐惧来自哪次事件。",
		Anchor: comments.Anchor{
			Kind: comments.AnchorKindTextRange, Encoding: comments.AnchorEncodingUTF8,
			ContentSHA256: beforeRev, Start: start, End: start + len(quote), Quote: quote, Prefix: "。\n他", Suffix: "。", DisplayQuote: quote,
		},
	}, &comments.Snapshot{Content: item.Content, Revision: beforeRev}))(t)
	updatedContent := "角色底色：\n" + item.Content
	_ = must(loreStore.Update(item.ID, lore.ItemInput{Type: item.Type, Name: item.Name, Content: updatedContent, BaseRevision: item.UpdatedAt}))(t)
	afterRev := workspacefs.Revision([]byte(updatedContent))

	req := agentchat.ChatRequest{CommentIDs: []string{comment.ID}}
	mustOK(t, reviewapp.Resolve(t.Context(), bookReviewRuntime(workspace, ""), &req))
	r := req.ResolvedReviewFeedback[0]
	if r.Target.Kind != comments.TargetKindLore || r.Target.LoreID != item.ID || r.Target.Field != comments.TargetFieldLoreContent || r.Target.Name != item.Name {
		t.Fatalf("resolved lore target = %#v", r.Target)
	}
	if r.Target.Snapshot == nil || r.Target.Snapshot.Revision != afterRev || r.Target.Snapshot.Content != updatedContent {
		t.Fatalf("disabled lore target is missing its canonical review snapshot: %#v", r.Target)
	}
	if r.Anchor.ContentSHA256 != afterRev || r.Anchor.Start != len("角色底色：\n")+start || r.Body != comment.Body {
		t.Fatalf("resolved lore feedback = %#v", r)
	}
}

func TestReviewFeedbackResolvesAndConsumesDocumentAndDiffSelectionsTogether(t *testing.T) {
	workspace, _, store := newTestCommentsStore(t)
	documentPath, documentContent := "chapters/document.md", "Alpha target Omega\n"
	mustWriteFile(t, filepath.Join(workspace, filepath.FromSlash(documentPath)), []byte(documentContent))
	diffComment := addDiffComment(t, store, "chapters/change.md", "Clarify the diff transition.", "after", 0)
	docComment := addFileComment(t, store, documentPath, documentContent, "Make the document image more specific.", "target", "Alpha ", " Omega\n", len("Alpha "))

	runtime := bookReviewRuntime(workspace, "session-1")
	req := agentchat.ChatRequest{CommentIDs: []string{" " + diffComment.ID, diffComment.ID, docComment.ID}}
	mustOK(t, reviewapp.Resolve(t.Context(), runtime, &req))
	if len(req.CommentIDs) != 2 || len(req.ResolvedReviewFeedback) != 2 || req.ResolvedReviewFeedback.CommentCount() != 2 {
		t.Fatalf("resolved feedback = %#v ids=%#v", req.ResolvedReviewFeedback, req.CommentIDs)
	}
	mustOK(t, reviewapp.Consume(t.Context(), runtime, req, "effect-mixed-review"))
	if pending := store.List(comments.Filter{}); len(pending) != 0 {
		t.Fatalf("feedback was not consumed atomically: %#v", pending)
	}
}

func TestCommittedReviewFeedbackPersistsWithUserMessageAndDisappearsAfterReload(t *testing.T) {
	workspace, stateRoot, store := newTestCommentsStore(t)
	path := "chapters/ch01.md"
	comment := addDiffComment(t, store, path, "Clarify the transition.", "ter", 2)

	sessionDir := filepath.Join(t.TempDir(), "sessions")
	sessionStore := must(session.NewStore(sessionDir))(t)
	sess := must(sessionStore.GetOrCreate("session-1"))(t)
	runtime := reviewapp.Runtime{Workspace: workspace, StateRoot: stateRoot, SessionID: sess.ID}
	req := agentchat.ChatRequest{CommandID: "review-feedback-commit", Message: "Please handle this review comment.", CommentIDs: []string{comment.ID}}
	mustOK(t, reviewapp.Resolve(t.Context(), runtime, &req))

	var callbackSawDurableReference bool
	var emittedEventTypes []string
	options := reviewapp.BindInputCommit(agentrun.Options{AgentKind: agentrun.AgentKindIDE, ProjectID: "project-test", SessionID: sess.ID, Workspace: workspace}, runtime, req)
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
	operation := must(startPublicExecutionCycle(
		executionRuntime, t.Context(), &reviewFeedbackCommitChatModel{},
		agentconversation.NewSessionConversation(sess), nil, req, options,
		func(event agentrun.Event) { emittedEventTypes = append(emittedEventTypes, event.Type) },
	))(t)
	if outcome := operation.Wait(t.Context()); outcome.Status != agentrun.OutcomeCompleted {
		t.Fatalf("review feedback execution outcome = %#v", outcome)
	}
	if !callbackSawDurableReference {
		t.Fatal("comment consumption ran before the durable user-message reference was visible")
	}
	wsChangeIdx, doneIdx := slices.Index(emittedEventTypes, "workspace_change"), slices.Index(emittedEventTypes, "done")
	if wsChangeIdx < 0 || doneIdx < 0 || wsChangeIdx >= doneIdx {
		t.Fatalf("review consumption event must precede terminal done: %v", emittedEventTypes)
	}

	reloadedSession := must(must(session.NewStore(sessionDir))(t).Get("session-1"))(t)
	history := reloadedSession.History()
	if len(history) != 3 || len(history[0].UserReferences) != 1 || history[1].Role != "assistant" || history[2].Role != "execution_summary" {
		t.Fatalf("reloaded user message lost review references: %#v", history)
	}
	if ref := history[0].UserReferences[0]; ref.Kind != "review_comment" || ref.ID != comment.ID || ref.Label != path || ref.Detail != comment.Body {
		t.Fatalf("reloaded review reference = %#v", ref)
	}
	comments.ForgetStore(stateRoot)
	if pending := must(comments.ForStore(stateRoot))(t).List(comments.Filter{}); len(pending) != 0 {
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
	workspace, stateRoot, _ := newTestCommentsStore(t)
	req := agentchat.ChatRequest{CommentIDs: []string{"forged"}}
	var cmtErr *comments.Error
	runtime := reviewapp.Runtime{Workspace: workspace, StateRoot: stateRoot, SessionID: "session-1"}
	for range 2 {
		if err := reviewapp.Resolve(t.Context(), runtime, &req); !errors.As(err, &cmtErr) || cmtErr.Code != comments.ErrorCodeNotFound || errors.Is(err, ErrWorkspaceChanged) {
			t.Fatalf("forged feedback error=%v", err)
		}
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
			workspace, _, store := newTestCommentsStore(t)
			path := "chapter.md"
			file := filepath.Join(workspace, path)
			mustWriteFile(t, file, []byte(before))
			historical := addFileComment(t, store, path, before, "Make this image more specific.", "target", "Alpha ", " Omega\n", len("Alpha "))
			current := addFileComment(t, store, path, before, "Keep this note.", "Unchanged note", "", "", len("Alpha target Omega\n"))
			mustWriteFile(t, file, []byte(test.after))

			runtime := bookReviewRuntime(workspace, "")
			request := agentchat.ChatRequest{CommentIDs: []string{historical.ID, current.ID}}
			mustOK(t, reviewapp.Resolve(t.Context(), runtime, &request))
			resolved := request.ResolvedReviewFeedback
			if len(resolved) != 2 || resolved[0].Body != historical.Body || resolved[0].Anchor.Quote != historical.Anchor.Quote || resolved[0].Anchor.ContentSHA256 != historical.Anchor.ContentSHA256 || resolved[1].Body != current.Body {
				t.Fatalf("review instructions or original quote lost: %#v", resolved)
			}
			if block, ok := resolved.ModelContextBlock(); !ok || !strings.Contains(block, `"anchor_status":"historical"`) || !strings.Contains(block, `"anchor_status":"current"`) {
				t.Fatalf("model cannot distinguish historical and current anchors: %s", block)
			}
			if stored, err := store.GetPendingByIDs([]string{historical.ID}); err != nil || len(stored) != 1 || !reflect.DeepEqual(stored[0].Anchor, historical.Anchor) {
				t.Fatalf("projection changed stored quote: %#v err=%v", stored, err)
			}
			mustOK(t, reviewapp.Consume(t.Context(), runtime, request, "effect-historical-review"))
			if pending := store.List(comments.Filter{}); len(pending) != 0 {
				t.Fatalf("submitted historical feedback remained pending: %#v", pending)
			}
		})
	}
}
