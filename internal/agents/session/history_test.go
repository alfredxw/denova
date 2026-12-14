package session

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	agentschema "github.com/alfredxw/denova/agent/schema"
)

func appendSegmentedHistoryRun(t *testing.T, sess *Session, runID string, displaysPerRun int) {
	t.Helper()
	now := time.Now().UTC()
	mustOK(t, sess.AppendWithMetadata(agentschema.UserMessage("user-"+runID), MessageMetadata{RunID: runID}))
	for i := 0; i < max(0, displaysPerRun-1); i++ {
		role, content, phase := "thinking", fmt.Sprintf("think-%02d-%s", i, runID), ""
		if i%2 == 1 {
			role, content, phase = "assistant", fmt.Sprintf("answer-%02d-%s", i, runID), DisplayPhaseProgress
		}
		mustOK(t, sess.AppendDisplayEvent(DisplayEvent{
			ID: fmt.Sprintf("%s-d-%02d", runID, i), Role: role, DisplayPhase: phase, Content: content, RunID: runID, CreatedAt: now,
		}))
	}
	asst := agentschema.AssistantMessage("final-"+runID, nil)
	asst.ReasoningContent = "final-think-" + runID
	mustOK(t, sess.AppendWithMetadata(asst, MessageMetadata{RunID: runID, DisplayPhase: DisplayPhaseFinal}))
}

func TestHistoryPagePaginationAnchorsAndSegmentedRuns(t *testing.T) {
	t.Run("migrated_1000_messages_paged_without_omission", func(t *testing.T) {
		dir := t.TempDir()
		f, err := os.Create(filepath.Join(dir, "long-session.jsonl"))
		mustOK(t, err)
		w := bufio.NewWriterSize(f, 256<<10)
		body := strings.Repeat("正文", 1024)
		for i := range 1000 {
			line, _ := json.Marshal(agentschema.UserMessage(fmt.Sprintf("msg-%04d-%s", i, body)))
			_, err = w.Write(append(line, '\n'))
			mustOK(t, err)
		}
		mustOK(t, w.Flush())
		mustOK(t, f.Close())

		store, _ := reopenTestSession(t, dir, "long-session")
		mustOK(t, store.Close())
		_, reopened := reopenTestSession(t, dir, "long-session")
		seen := make(map[string]bool, 1000)
		for before := -1; ; {
			page, err := reopened.ReadHistoryPage(t.Context(), before, 73)
			mustOK(t, err)
			for _, e := range page.Entries {
				parts := strings.SplitN(e.Content, "-", 3)
				if len(parts) < 2 || seen[parts[1]] {
					t.Fatalf("duplicate or malformed entry: %q", e.Content)
				}
				seen[parts[1]] = true
			}
			if !page.HasMore {
				break
			}
			before = page.NextBefore
		}
		if len(seen) != 1000 {
			t.Fatalf("paged entries = %d, want 1000", len(seen))
		}
		mustOK(t, reopened.Append(agentschema.UserMessage("msg-1000")))
		if reopened.MessageCount() != 1001 {
			t.Fatalf("MessageCount = %d, want 1001", reopened.MessageCount())
		}
	})

	t.Run("single_long_run_and_sparse_anchor_turns", func(t *testing.T) {
		dir := t.TempDir()
		store := newTestStore(t, dir)
		single, err := store.GetOrCreate("single-long")
		mustOK(t, err)
		appendSegmentedHistoryRun(t, single, "long", 138)
		page, err := single.ReadHistoryPage(t.Context(), -1, 100)
		mustOK(t, err)
		if page.Total != 139 || len(page.Entries) != 139 || page.Entries[0].Role != "user" || page.HasMore {
			t.Fatalf("single long run split: len=%d total=%d hasMore=%t", len(page.Entries), page.Total, page.HasMore)
		}

		// 13 runs * 20 rows = 260 rows across 256-row anchor boundary.
		seg, err := store.GetOrCreate("segmented")
		mustOK(t, err)
		for i := range 13 {
			appendSegmentedHistoryRun(t, seg, fmt.Sprintf("run-%03d", i), 19)
		}
		// 700-display single run matches full page across multiple pages.
		longSeg, err := store.GetOrCreate("segmented-long")
		mustOK(t, err)
		appendSegmentedHistoryRun(t, longSeg, "big", 700)
		mustOK(t, store.Close())

		reopenedStore := newTestStore(t, dir)
		segReopened, err := reopenedStore.Get("segmented")
		mustOK(t, err)
		var all []HistoryEntry
		for before := -1; ; {
			p, err := segReopened.ReadHistoryPage(t.Context(), before, 37)
			mustOK(t, err)
			if len(p.Entries) > 0 && p.Entries[0].Role != "user" {
				t.Fatalf("page split a turn at role %q", p.Entries[0].Role)
			}
			all = append(append([]HistoryEntry(nil), p.Entries...), all...)
			if !p.HasMore {
				break
			}
			before = p.NextBefore
		}
		if len(all) != 260 || all[19].DisplayPhase != DisplayPhaseFinal {
			t.Fatalf("segmented total=%d finalPhase=%q", len(all), all[19].DisplayPhase)
		}

		longReopened, err := reopenedStore.Get("segmented-long")
		mustOK(t, err)
		var got []HistoryEntry
		for before := -1; ; {
			p, err := longReopened.ReadHistoryPage(t.Context(), before, 37)
			mustOK(t, err)
			got = append(p.Entries, got...)
			if !p.HasMore {
				break
			}
			before = p.NextBefore
		}
		fullPage, err := longReopened.ReadHistoryPage(t.Context(), -1, 800)
		mustOK(t, err)
		if len(got) != 701 || !reflect.DeepEqual(got, fullPage.Entries) {
			t.Fatalf("long segmented turn changed across pages: got=%d want=%d", len(got), len(fullPage.Entries))
		}
	})
}

func TestHistoryPageBoundsOversizedToolLoopsAndLatePatch(t *testing.T) {
	for _, tc := range []struct {
		name         string
		count, bytes int
		latePatch    bool
	}{
		{"late_patch_1024", 1024, 2048, true},
		{"byte_budget_80x128k", 80, 128 << 10, false},
		{"row_budget_600", 600, 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			f, err := os.Create(filepath.Join(dir, "tools.jsonl"))
			mustOK(t, err)
			w := bufio.NewWriter(f)
			enc := json.NewEncoder(w)
			mustOK(t, enc.Encode(map[string]string{"role": "user", "content": "Read all"}))
			body := strings.Repeat("x", tc.bytes)
			for i := range tc.count {
				mustOK(t, enc.Encode(map[string]any{
					"type": historyTypeDisplay, "record_id": fmt.Sprint(i), "id": fmt.Sprint(i),
					"role": "tool_call", "name": "read", "args": `{}`, "result": body, "status": "success", "run_id": "r1",
				}))
			}
			if tc.latePatch {
				mustOK(t, enc.Encode(map[string]any{"type": "display_patch", "target_record_id": "0", "result": "late result", "args_append": " complete"}))
			}
			mustOK(t, w.Flush())
			mustOK(t, f.Close())

			_, sess := reopenTestSession(t, dir, "tools")
			seen := make(map[string]bool, tc.count)
			before, pages := -1, 0
			for {
				page, err := sess.ReadHistoryPage(t.Context(), before, 50)
				mustOK(t, err)
				pages++
				pageBytes := 0
				for _, e := range page.Entries {
					if e.Role == "user" {
						continue
					}
					want := body
					if tc.latePatch && e.ID == "0" {
						want = "late result"
						if e.Args != "{} complete" {
							t.Fatalf("late patch args = %q", e.Args)
						}
					}
					if seen[e.ID] || e.Result != want {
						t.Fatalf("duplicate or changed tool %q", e.ID)
					}
					seen[e.ID] = true
					pageBytes += len(e.Result) + len(e.Args)
				}
				if pageBytes > historyPageMaxBytes || len(page.Entries) > historyPageMaxRows {
					t.Fatalf("unbounded page: bytes=%d rows=%d", pageBytes, len(page.Entries))
				}
				if !page.HasMore {
					break
				}
				if before >= 0 && page.NextBefore >= before {
					t.Fatal("pagination did not advance")
				}
				before = page.NextBefore
			}
			if len(seen) != tc.count || pages < 2 {
				t.Fatalf("results=%d pages=%d", len(seen), pages)
			}
		})
	}
}

func TestSearchHistoryContentCJKUnicodeAndLiveMutations(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writer := newTestStore(t, dir)
	sess, err := writer.GetOrCreate("search")
	mustOK(t, err)
	mustOK(t, sess.Append(agentschema.UserMessage("主角手持长剑踏入古城，口中念着 ÜBER Dragon 咒语。")))
	appendSegmentedHistoryRun(t, sess, "old", 40)

	reader := newTestStore(t, dir)
	check := func(query string, want bool) {
		t.Helper()
		excerpt, err := reader.SearchHistoryContent(ctx, "search", query)
		if err != nil || (excerpt != "") != want {
			t.Fatalf("query=%q excerpt=%q want=%t err=%v", query, excerpt, want, err)
		}
		if want && !strings.Contains(strings.ToLower(excerpt), strings.ToLower(query)) {
			t.Fatalf("excerpt %q lost query %q", excerpt, query)
		}
	}
	for _, tc := range []struct {
		q    string
		want bool
	}{
		{"剑", true}, {"长剑", true}, {"古城", true}, {"dragon", true}, {"über", true},
		{"answer-01-old", true}, {"think-00-old", false}, {"new beacon", false},
	} {
		check(tc.q, tc.want)
	}
	if len(reader.cache) != 0 {
		t.Fatal("search materialized execution Session")
	}
	mustOK(t, sess.Append(agentschema.UserMessage("new Beacon")))
	check("new beacon", true)
	mustOK(t, sess.AppendDisplayEvent(DisplayEvent{ID: "preview", Role: "assistant", Content: "progress preview", DisplayPhase: DisplayPhaseProgress}))
	check("progress preview", true)
	mustOK(t, writer.DeleteByPrefix("search"))
	if _, err := reader.SearchHistoryContent(ctx, "search", "new beacon"); !os.IsNotExist(err) {
		t.Fatalf("deleted session search err = %v, want os.ErrNotExist", err)
	}
}
