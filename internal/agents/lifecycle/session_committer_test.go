package lifecycle

import (
	"context"
	"testing"

	agentchat "denova/internal/agents/chat"
	agentconversation "denova/internal/agents/conversation"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/session"

	"github.com/alfredxw/denova/agent"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentcanonical "github.com/alfredxw/denova/agent/session/canonical"
)

func TestSessionConversationBoundaryCommitsPublicHashesIdempotently(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.GetOrCreate("public-boundary")
	if err != nil {
		t.Fatal(err)
	}
	options := agentrun.Options{
		AgentKind: agentrun.AgentKindIDE, SessionID: sess.ID, Workspace: "/book",
		RootAgentName: "DenovaAgent",
	}
	conversation := agentconversation.NewSessionConversationForAgent(sess, nil, options.AgentKind)
	inputCallbacks := 0
	var committedMessageID, committedRunID string
	var committedCycle int
	attachment := agentschema.Attachment{ID: "att_0123456789abcdef0123456789abcdef", Name: "reference.png", MediaType: "image/png", Size: 8, Path: "/state/reference.png", SHA256: "digest"}
	chatRequest := agentchat.ChatRequest{CommandID: "command-1", Message: "first request", AttachedFiles: []agentschema.Attachment{attachment}}
	committer, err := NewSessionConversationCommitter(SessionCommitterConfig{
		Conversation: conversation, Session: sess, Options: options,
		Request: chatRequest,
		InputEffect: agentrun.InputCommitEffectFuncs{
			ApplyFunc: func(context.Context, agentrun.InputCommitEffectRequest) error {
				inputCallbacks++
				return nil
			},
		},
		OnOutputCommitted: func(messageID, runID string, cycle int) {
			committedMessageID, committedRunID, committedCycle = messageID, runID, cycle
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := NewConversationBoundary(ConversationBoundaryConfig{
		Conversation:      conversation,
		Request:           chatRequest,
		Options:           options,
		ContextIdentity:   agentschema.CapabilityIdentity{Kind: "context.session-boundary-test", Version: 1},
		CanonicalIdentity: agentschema.CapabilityIdentity{Kind: "canonical.session-boundary-test", Version: 1},
		Committer:         committer,
	})
	if err != nil {
		t.Fatal(err)
	}
	inputIdentity := agentcanonical.CommitIdentity{
		CommandID: "command-1", RunID: "run-1", Cycle: 1, Stage: agentcanonical.CommitInput,
	}
	input := agent.Input{Text: "first request", Attachments: []agentschema.Attachment{attachment}}
	inputReceipt, err := boundary.CanonicalAdapter().MaterializeInput(context.Background(), agentcanonical.InputCommitRequest{
		Identity: inputIdentity, Hash: "public-input-hash", Input: input,
	})
	if err != nil || inputReceipt.Revision == "" {
		t.Fatalf("input receipt=%#v error=%v", inputReceipt, err)
	}
	replayedInput, err := boundary.CanonicalAdapter().MaterializeInput(context.Background(), agentcanonical.InputCommitRequest{
		Identity: inputIdentity, Hash: "public-input-hash", Input: input,
	})
	if err != nil || replayedInput.Revision != inputReceipt.Revision || inputCallbacks != 1 {
		t.Fatalf("replayed input=%#v callbacks=%d error=%v", replayedInput, inputCallbacks, err)
	}
	outputIdentity := inputIdentity
	outputIdentity.Stage = agentcanonical.CommitOutput
	outputReceipt, err := boundary.CanonicalAdapter().CommitOutput(context.Background(), agentcanonical.OutputCommitRequest{
		Identity: outputIdentity, Hash: "public-output-hash", Message: *agentschema.AssistantMessage("answer", nil),
	})
	if err != nil || outputReceipt.Revision == "" {
		t.Fatalf("output receipt=%#v error=%v", outputReceipt, err)
	}
	history := sess.History()
	if len(history) != 2 || history[0].Content != "first request" || history[1].Content != "answer" ||
		len(history[0].Attachments) != 1 || history[0].Attachments[0] != attachment {
		t.Fatalf("session history=%#v", history)
	}
	if committedMessageID == "" || committedMessageID != history[1].ID || committedRunID != "run-1" || committedCycle != 1 {
		t.Fatalf("OnOutputCommitted = (%q, %q, %d), want (%q, run-1, 1)", committedMessageID, committedRunID, committedCycle, history[1].ID)
	}
	if !history[1].Canonical {
		t.Fatal("committed assistant reply should be marked Canonical")
	}
}
