package agentrun

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestLogFullModelInputRespectsToggleAndRetentionLimit(t *testing.T) {
	previousPath := modelInputLogPath
	previousEnabled := modelInputLogEnabled.Load()
	modelInputLogPath = filepath.Join(t.TempDir(), "llm-inputs.jsonl")
	t.Cleanup(func() {
		modelInputLogPath = previousPath
		SetModelInputLoggingEnabled(previousEnabled)
	})

	SetModelInputLoggingEnabled(false)
	if id := logFullModelInput(modelInputLogOptions{AgentKind: AgentKindIDE, Messages: []*agentschema.Message{agentschema.UserMessage("ignored")}}); id != "" {
		t.Fatalf("disabled logger returned call id %q", id)
	}
	if _, err := os.Stat(modelInputLogPath); !os.IsNotExist(err) {
		t.Fatalf("disabled logger created file: %v", err)
	}

	SetModelInputLoggingEnabled(true)
	for i := range modelInputLogMaxLines + 4 {
		id := logFullModelInput(modelInputLogOptions{
			AgentKind: AgentKindIDE,
			Config:    providers.ModelConfig{Model: "test-model"},
			Messages:  []*agentschema.Message{agentschema.UserMessage(fmt.Sprintf("msg-%d", i))},
		})
		if id == "" {
			t.Fatalf("enabled logger skipped entry %d", i)
		}
	}
	data, err := os.ReadFile(modelInputLogPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != modelInputLogMaxLines {
		t.Fatalf("retained lines = %d, want %d", len(lines), modelInputLogMaxLines)
	}
	var last modelInputLogRecord
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	if last.MessageCount != 1 || last.Messages[0].Content != fmt.Sprintf("msg-%d", modelInputLogMaxLines+3) {
		t.Fatalf("last logged record = %#v", last)
	}
}
