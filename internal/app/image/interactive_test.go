package imageapp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"denova/internal/assetstore"
	imageasset "denova/internal/image/asset"
	"denova/internal/interactive"
)

func TestHasSettledInteractiveImageIgnoresLegacyRunningAndError(t *testing.T) {
	settledRaw, _ := json.Marshal(imageasset.InteractiveResult{
		Schema:    imageasset.InteractiveResultSchema,
		StoryID:   "s1",
		BranchID:  "main",
		TurnID:    "t1",
		ImagePath: "assets/game/s1/done.png",
	})
	tests := []struct {
		name   string
		events []interactive.DisplayEvent
		want   bool
	}{
		{
			name:   "legacy running does not count as settled",
			events: []interactive.DisplayEvent{{ID: "cmd-1", Role: "tool_call", Name: interactiveImageToolName, Status: "running"}},
			want:   false,
		},
		{
			name:   "legacy error does not count as settled",
			events: []interactive.DisplayEvent{{ID: "cmd-1", Role: "tool_call", Name: interactiveImageToolName, Status: "error", Result: `{"schema":"interactive_image_error.v1","error":"timeout"}`}},
			want:   false,
		},
		{
			name:   "success without image path does not count as settled",
			events: []interactive.DisplayEvent{{ID: "cmd-1", Role: "tool_call", Name: interactiveImageToolName, Status: "success", Result: `{}`}},
			want:   false,
		},
		{
			name:   "settled success with image path counts as settled",
			events: []interactive.DisplayEvent{{ID: "cmd-1", Role: "tool_call", Name: interactiveImageToolName, Status: "success", Result: string(settledRaw)}},
			want:   true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasSettledInteractiveImage(tc.events); got != tc.want {
				t.Fatalf("hasSettledInteractiveImage() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestInteractiveImageCommandProjectionReadsLegacyAndCanonicalErrorFields(t *testing.T) {
	img, settled, err := interactiveImageCommandProjection([]interactive.DisplayEvent{
		{ID: "ev-running", Role: "tool_call", Name: interactiveImageToolName, Status: "running"},
	}, "ev-running")
	if settled || img != nil || err != nil {
		t.Fatalf("running event should remain unsettled: img=%+v settled=%t err=%v", img, settled, err)
	}

	_, settled, err = interactiveImageCommandProjection([]interactive.DisplayEvent{
		{ID: "ev-legacy-err", Role: "tool_call", Name: interactiveImageToolName, Status: "error", Result: `{"schema":"interactive_image_error.v1","error":"upstream 429"}`},
	}, "ev-legacy-err")
	if !settled || err == nil || !strings.Contains(err.Error(), "upstream 429") {
		t.Fatalf("legacy error field not decoded: settled=%t err=%v", settled, err)
	}

	_, settled, err = interactiveImageCommandProjection([]interactive.DisplayEvent{
		{ID: "ev-msg-err", Role: "tool_call", Name: interactiveImageToolName, Status: "error", Result: `{"schema":"interactive_image_error.v1","message":"safety policy blocked"}`},
	}, "ev-msg-err")
	if !settled || err == nil || !strings.Contains(err.Error(), "safety policy blocked") {
		t.Fatalf("canonical message field not decoded: settled=%t err=%v", settled, err)
	}
}

func TestDiscardInteractiveImageRemovesOrphanAsset(t *testing.T) {
	ws := t.TempDir()
	dir, err := assetstore.GameDirectory("story-cleanup")
	if err != nil {
		t.Fatal(err)
	}
	relPath := assetstore.NewPath(dir, "png")
	if err := assetstore.Save(context.Background(), ws, assetstore.File{Path: relPath, Data: []byte("png-bytes")}); err != nil {
		t.Fatal(err)
	}
	absPath := filepath.Join(ws, filepath.FromSlash(relPath))
	if _, err := os.Stat(absPath); err != nil {
		t.Fatalf("expected saved asset at %s: %v", absPath, err)
	}

	discardInteractiveImage(ws, &imageasset.InteractiveResult{ImagePath: relPath})
	if _, err := os.Stat(absPath); !os.IsNotExist(err) {
		t.Fatalf("expected discarded orphan asset to be removed, stat err = %v", err)
	}
}
