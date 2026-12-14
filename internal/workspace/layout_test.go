package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceLayoutLegacyFallback(t *testing.T) {
	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Empty generated lore in .denova keeps legacy .nova target
	ws1 := t.TempDir()
	cur1, leg1 := filepath.Join(ws1, DataDirName, "lore", "items.json"), filepath.Join(ws1, LegacyDataDirName, "lore", "items.json")
	write(cur1, `{"version":1,"items":[]}`)
	write(leg1, `{"version":1,"items":[{"id":"hero"}]}`)
	if got := Path(ws1, "lore", "items.json"); got != leg1 {
		t.Fatalf("Path=%s want %s", got, leg1)
	}
	if got := Rel(ws1, "lore", "items.json"); got != ".nova/lore/items.json" {
		t.Fatalf("Rel=%s", got)
	}

	// Both populated keeps current .denova
	ws2 := t.TempDir()
	cur2, leg2 := filepath.Join(ws2, DataDirName, "lore", "items.json"), filepath.Join(ws2, LegacyDataDirName, "lore", "items.json")
	write(cur2, `{"version":1,"items":[{"id":"current"}]}`)
	write(leg2, `{"version":1,"items":[{"id":"legacy"}]}`)
	if got := Path(ws2, "lore", "items.json"); got != cur2 {
		t.Fatalf("Path=%s want %s", got, cur2)
	}

	// Ephemeral runs in .denova falls back to legacy .nova
	ws3 := t.TempDir()
	write(filepath.Join(ws3, DataDirName, "runs", "run.jsonl"), `{"type":"run_created"}`)
	write(filepath.Join(ws3, LegacyDataDirName, "lore", "items.json"), `{"version":1,"items":[{"id":"hero"}]}`)
	if got := DirName(ws3); got != LegacyDataDirName {
		t.Fatalf("DirName=%s want %s", got, LegacyDataDirName)
	}
}
