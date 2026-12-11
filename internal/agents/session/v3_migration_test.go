package session

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"denova/internal/agents/conversationjournal"
	"denova/internal/agents/sessionjournal"

	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestV080JournalMigrationFoldsLegacyPatchesDropsDiscardedAndDeduplicatesAssistant(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy-v080.jsonl")
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	doneStatus := "success"
	toolResult := "chapter-content"
	discarded := "discarded"
	finalPhase := DisplayPhaseFinal
	progressPhase := DisplayPhaseProgress

	rawLines := []any{
		sessionHeader{
			Type: "session", Version: 2, ID: "legacy-v080", Title: "Legacy Chat",
			CreatedAt: now, UpdatedAt: now,
		},
		messageRecord{
			Type: historyTypeMessage, CreatedAt: now,
			Message:         *agentschema.UserMessage("Check chapter 1"),
			MessageMetadata: MessageMetadata{RunID: "run-1", ContextRevision: 1},
		},
		displayRecord{
			Type: historyTypeDisplay, RecordID: "rec-prog",
			DisplayEvent: DisplayEvent{
				ID: "seg-prog", Role: "assistant", Content: "Reading chapter 1.",
				DisplayPhase: DisplayPhaseCandidate, RunID: "run-1", CreatedAt: now,
			},
		},
		displayRecord{
			Type: historyTypeDisplay, RecordID: "rec-tool",
			DisplayEvent: DisplayEvent{
				ID: "call-1", Role: "tool_call", Name: "read", Args: `{"path":`,
				Status: "running", RunID: "run-1", CreatedAt: now,
			},
		},
		displayPatchRecord{
			Type: historyTypeDisplayPatch, TargetRecordID: "rec-tool",
			ArgsAppend: `"ch1.md"}`, Status: &doneStatus, Result: &toolResult, CreatedAt: now,
		},
		displayRecord{
			Type: historyTypeDisplay, RecordID: "rec-retry",
			DisplayEvent: DisplayEvent{
				ID: "seg-retry", Role: "assistant", Content: "Broken draft",
				RunID: "run-1", CreatedAt: now,
			},
		},
		displayPatchRecord{
			Type: historyTypeDisplayPatch, TargetRecordID: "rec-retry",
			Status: &discarded, CreatedAt: now,
		},
		// Out-of-order streaming display prefix + canonical message + late tail patch.
		displayRecord{
			Type: historyTypeDisplay, RecordID: "rec-final",
			DisplayEvent: DisplayEvent{
				ID: "seg-final", Role: "assistant", Content: "Final ",
				DisplayPhase: DisplayPhaseCandidate, RunID: "run-1", CreatedAt: now,
			},
		},
		messageRecord{
			Type: historyTypeMessage, CreatedAt: now,
			Message:         *agentschema.AssistantMessage("Final answer.", nil),
			MessageMetadata: MessageMetadata{RunID: "run-1", ContextRevision: 2},
		},
		displayPatchRecord{
			Type: historyTypeDisplayPatch, TargetRecordID: "rec-final",
			ContentAppend: "answer.", DisplayPhase: &finalPhase, CreatedAt: now,
		},
		displayPatchRecord{
			Type: historyTypeDisplayPatch, TargetRecordID: "rec-prog",
			DisplayPhase: &progressPhase, CreatedAt: now,
		},
	}

	var original bytes.Buffer
	enc := json.NewEncoder(&original)
	for _, record := range rawLines {
		if err := enc.Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, original.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.Get("legacy-v080")
	if err != nil {
		t.Fatal(err)
	}

	// Backup must preserve original v0.8.0 bytes verbatim.
	backupBytes, err := os.ReadFile(path + v3MigrationBackupSuffix)
	if err != nil {
		t.Fatalf("missing v0.8.0 migration backup: %v", err)
	}
	if !bytes.Equal(backupBytes, original.Bytes()) {
		t.Fatal("v0.8.0 migration backup does not match original file bytes")
	}

	// Migrated journal must be v3 with zero legacy display_patch or discarded rows.
	migratedBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(migratedBytes), `"display_patch"`) {
		t.Fatalf("migrated v3 journal still contains display_patch: %s", migratedBytes)
	}
	if strings.Contains(string(migratedBytes), `"discarded"`) || strings.Contains(string(migratedBytes), "Broken draft") {
		t.Fatalf("migrated v3 journal retained discarded preview: %s", migratedBytes)
	}
	if !strings.Contains(string(migratedBytes), `"version":3`) {
		t.Fatalf("migrated journal header not upgraded to v3: %s", migratedBytes)
	}

	history := sess.History()
	if len(history) != 4 {
		t.Fatalf("migrated history len = %d, want 4 (user, progress, tool, final): %#v", len(history), history)
	}
	if history[0].Role != "user" || history[0].Content != "Check chapter 1" {
		t.Fatalf("history[0] = %#v", history[0])
	}
	if history[1].Role != "assistant" || history[1].Content != "Reading chapter 1." || history[1].DisplayPhase != DisplayPhaseProgress {
		t.Fatalf("history[1] = %#v", history[1])
	}
	if history[2].Role != "tool_call" || history[2].Args != `{"path":"ch1.md"}` || history[2].Status != "success" || history[2].Result != "chapter-content" {
		t.Fatalf("history[2] = %#v", history[2])
	}
	if history[3].Role != "assistant" || history[3].Content != "Final answer." || history[3].DisplayPhase != DisplayPhaseFinal {
		t.Fatalf("history[3] = %#v", history[3])
	}

	page, err := sess.ReadHistoryPage(context.Background(), -1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 4 || len(page.Entries) != 4 {
		t.Fatalf("paged history after v3 migration = %#v", page)
	}

	// Effective model context must remain intact.
	effective := sess.GetEffectiveMessages()
	if len(effective) != 2 || effective[0].Content != "Check chapter 1" || effective[1].Content != "Final answer." {
		t.Fatalf("effective messages changed after v3 migration: %#v", effective)
	}

	// Reopen must hit the v3 fast path without modifying the journal.
	modBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	reopenedStore, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopenedStore.Close() })
	if _, err := reopenedStore.Get("legacy-v080"); err != nil {
		t.Fatal(err)
	}
	modAfter, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !modAfter.ModTime().Equal(modBefore.ModTime()) || modAfter.Size() != modBefore.Size() {
		t.Fatal("reopening an already-migrated v3 journal rewrote the file")
	}
}

func TestV080JournalMigrationPreservesIncarnationHistoryHeadAndHeaderOnlyUpgrade(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)

	// Case 1: v2 checksummed journal with clear + display_patch + embedded agent_session checkpoint.
	const (
		sessionID     = "v2-active-run"
		incarnationID = "inc-stable-v2"
	)
	path := filepath.Join(dir, sessionID+".jsonl")
	headerJSON, err := json.Marshal(sessionHeader{
		Type: "session", Version: 2, ID: sessionID, IncarnationID: incarnationID,
		Title: "Active Run", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	done := "success"
	tx := func(recs ...any) []json.RawMessage {
		out := make([]json.RawMessage, len(recs))
		for i, r := range recs {
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			out[i] = raw
		}
		return out
	}

	// Cursor 1: header
	// Cursor 2: display rec-1
	// Cursor 3: display_patch rec-1 (will be folded & dropped -> shifts subsequent cursors by -1)
	// Cursor 4: clear (oldClearCursor = 4 -> newClearCursor = 3)
	// Cursor 5: user message + agent_session checkpoint referencing oldClearCursor=4
	agentKey := agentsession.Key{
		Namespace:  "denova.project.agent_chat",
		ID:         "proj-1:" + sessionID,
		Attributes: map[string]string{"project": "proj-1", "session": sessionID, "agent_kind": "ide"},
	}
	checkpointData, err := json.Marshal(map[string]any{
		"version":       2,
		"hash":          "abc",
		"message_count": 1,
		"metadata": map[string]any{
			"version": 2,
			"history_head": map[string]any{
				"identity": sessionID + "/" + incarnationID + "/4",
				"revision": "2",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conversationjournal.WriteNew(
		path,
		conversationjournal.Identity{ID: sessionID, Generation: incarnationID},
		headerJSON,
		[][]json.RawMessage{
			tx(displayRecord{
				Type: historyTypeDisplay, RecordID: "rec-tool",
				DisplayEvent: DisplayEvent{ID: "call-1", Role: "tool_call", Name: "read", Status: "running", RunID: "run-1", CreatedAt: now},
			}),
			tx(displayPatchRecord{
				Type: historyTypeDisplayPatch, TargetRecordID: "rec-tool", Status: &done, CreatedAt: now,
			}),
			tx(clearRecord{Type: historyTypeClear, CreatedAt: now, ContextRevision: 1}),
			tx(
				messageRecord{
					Type: historyTypeMessage, CreatedAt: now,
					Message: *agentschema.UserMessage("Resume me"), MessageMetadata: MessageMetadata{MessageID: "u-1", ContextRevision: 2},
				},
				sessionjournal.Envelope{
					Type: sessionjournal.RecordType, Key: agentKey, Revision: 1,
					Kind: "session.message_checkpoint", Version: 1, Data: checkpointData,
				},
			),
		},
	); err != nil {
		t.Fatal(err)
	}

	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sess, err := store.Get(sessionID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := sess.CanonicalHistoryHead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// IncarnationID MUST remain unchanged and ClearCursor remapped from 4 -> 3.
	wantIdentity := sessionID + "/" + incarnationID + "/3"
	if head.Identity != wantIdentity {
		t.Fatalf("CanonicalHistoryHead().Identity = %q, want %q", head.Identity, wantIdentity)
	}
	// Embedded checkpoint metadata must be remapped to the same new identity.
	rawMigrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawMigrated), `"denova.conversation.append"`) {
		t.Fatalf("migrated journal lost transaction envelope: %s", rawMigrated)
	}
	if !strings.Contains(string(rawMigrated), wantIdentity) {
		t.Fatalf("embedded checkpoint HistoryHead.Identity was not remapped to %q: %s", wantIdentity, rawMigrated)
	}

	// Case 2: v2 journal with NO legacy patches keeps original bytes untouched and
	// marks its sidecar index as v3-checked so subsequent opens skip full scans.
	const cleanID = "v2-clean"
	cleanPath := filepath.Join(dir, cleanID+".jsonl")
	cleanHeader, err := json.Marshal(sessionHeader{
		Type: "session", Version: 2, ID: cleanID, IncarnationID: "inc-clean",
		Title: "Clean v2", CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := conversationjournal.WriteNew(
		cleanPath,
		conversationjournal.Identity{ID: cleanID, Generation: "inc-clean"},
		cleanHeader,
		[][]json.RawMessage{
			tx(messageRecord{
				Type: historyTypeMessage, CreatedAt: now,
				Message: *agentschema.UserMessage("Hello"), MessageMetadata: MessageMetadata{MessageID: "u-clean", ContextRevision: 1},
			}),
		},
	); err != nil {
		t.Fatal(err)
	}
	cleanBefore, err := os.ReadFile(cleanPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(cleanID); err != nil {
		t.Fatal(err)
	}
	cleanAfter, err := os.ReadFile(cleanPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cleanBefore, cleanAfter) {
		t.Fatal("clean v2 journal bytes were rewritten unnecessarily")
	}
	if !sidecarConfirmsV3Checked(cleanPath) {
		t.Fatal("clean v2 journal sidecar was not marked v3-checked for O(1) subsequent opens")
	}
}
