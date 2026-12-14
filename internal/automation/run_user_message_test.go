package automation

import (
	"strings"
	"testing"
)

func TestBuildRunUserMessageIncludesScopeAndEvidence(t *testing.T) {
	task := Task{
		Name:   "Daily Review",
		Target: ExecutionTarget{Kind: TargetKindWorkspace},
		Prompt: "Review the newly added chapter.",
	}
	run := RunRecord{
		Trigger: TriggerChapterBatch,
		TriggerEvidence: []TriggerEvidence{{
			Source: "chapter_batch", Title: "Chapter 3", Ref: "chapters/ch03.md", Snippet: "Opening scene",
		}},
	}
	message := BuildRunUserMessage(task, run)
	for _, expected := range []string{
		"Task name: Daily Review",
		"Trigger source: " + TriggerChapterBatch,
		"[chapter_batch] Chapter 3 — chapters/ch03.md",
		"Review the newly added chapter.",
		"Use available tools to read the workspace files, lore, and state required by the task",
	} {
		if !strings.Contains(message, expected) {
			t.Fatalf("message missing %q:\n%s", expected, message)
		}
	}
}

func TestBuildRunUserMessageFallsBackToGenericPrompt(t *testing.T) {
	task := Task{Name: "Scheduled Task", Target: ExecutionTarget{Kind: TargetKindWorkspace}}
	run := RunRecord{Trigger: TriggerSchedule}
	message := BuildRunUserMessage(task, run)
	if !strings.Contains(message, GenericTaskPrompt) {
		t.Fatalf("empty prompt should fall back to GenericTaskPrompt:\n%s", message)
	}
}
