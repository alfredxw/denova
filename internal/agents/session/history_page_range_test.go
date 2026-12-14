package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestHistoryPagesBoundLongToolTurnReads(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "long-tools.jsonl")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := bufio.NewWriter(file)
	encoder := json.NewEncoder(writer)
	encode := func(value any) {
		t.Helper()
		if err := encoder.Encode(value); err != nil {
			t.Fatal(err)
		}
	}
	encode(map[string]string{"role": "user", "content": "Read all chapters"})
	const count = 1_024
	body := strings.Repeat("x", 2_048)
	for i := 0; i < count; i++ {
		id := fmt.Sprint(i)
		encode(map[string]any{
			"type": historyTypeDisplay, "record_id": id,
			"id": id, "role": "tool_call", "name": "read",
			"args": `{}`, "result": body, "status": "success", "run_id": "one-run",
		})
	}
	encode(map[string]any{
		"type": "display_patch", "target_record_id": "0",
		"result": "late result", "args_append": " complete",
	})
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get("long-tools"); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.Get("long-tools")
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for before := -1; ; {
		page, err := sess.ReadHistoryPage(t.Context(), before, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range page.Entries {
			if entry.Role == "user" {
				continue
			}
			want := body
			if entry.ID == "0" {
				want = "late result"
				if entry.Args != "{} complete" {
					t.Fatalf("late argument patch changed: %q", entry.Args)
				}
			}
			if seen[entry.ID] || entry.Result != want {
				t.Fatalf("duplicate or incomplete tool %q", entry.ID)
			}
			seen[entry.ID] = true
		}
		if !page.HasMore {
			break
		}
		if before >= 0 && page.NextBefore >= before {
			t.Fatal("pagination did not advance")
		}
		before = page.NextBefore
	}
	if len(seen) != count {
		t.Fatalf("paged tools=%d want=%d", len(seen), count)
	}
}

func TestHistoryPagesKeepSegmentedAssistantCopiesHiddenAcrossTurnAnchors(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := store.GetOrCreate("segmented-long-turn")
	if err != nil {
		t.Fatal(err)
	}
	var revision uint64
	appendSegmentedHistoryRun(t, sess, "long-run", 700, &revision)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err = store.Get("segmented-long-turn")
	if err != nil {
		t.Fatal(err)
	}
	var got []HistoryEntry
	for before := -1; ; {
		page, err := sess.ReadHistoryPage(t.Context(), before, 37)
		if err != nil {
			t.Fatal(err)
		}
		got = append(page.Entries, got...)
		if !page.HasMore {
			break
		}
		before = page.NextBefore
	}
	if len(got) != 701 {
		t.Fatalf("paged segmented rows=%d want=701", len(got))
	}
	fullPage, err := sess.ReadHistoryPage(t.Context(), -1, 800)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, fullPage.Entries) {
		t.Fatalf("segmented reply changed across pages: got=%d want=%d", len(got), len(fullPage.Entries))
	}
}
