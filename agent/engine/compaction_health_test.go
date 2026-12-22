package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	agenthistory "github.com/alfredxw/denova/agent/context/history"
)

func TestAutomaticCompactionHealthCountsConsecutiveFailuresPerOperation(t *testing.T) {
	limit := 3
	failure := errors.New("Compaction model returned an invalid checkpoint: unexpected tool calls (1)")
	var health compactionHealthState
	present := false
	for index := 1; index <= limit; index++ {
		// Candidate fingerprints shift every cycle while the operation stays.
		health = nextCompactionHealth(health, present, "run-1", fmt.Sprintf("fingerprint-%d", index), failure)
		present = true
		if health.OperationID != "run-1" || health.ConsecutiveFailures != index {
			t.Fatalf("failure %d: health=%#v, want operation run-1 consecutive %d", index, health, index)
		}
		fuse := health.matchesAttempt("run-1", "fingerprint-unrelated") && health.ConsecutiveFailures >= limit
		if fuse != (index >= limit) {
			t.Fatalf("failure %d: fuse=%v, want %v", index, fuse, index >= limit)
		}
	}

	// A new operation/run must start a fresh failure count even when the
	// candidate fingerprint happens to repeat.
	fresh := nextCompactionHealth(health, true, "run-2", "fingerprint-3", failure)
	if fresh.OperationID != "run-2" || fresh.ConsecutiveFailures != 1 {
		t.Fatalf("new operation health=%#v, want consecutive 1", fresh)
	}
	if fresh.matchesAttempt("run-2", "fingerprint-unrelated") && fresh.ConsecutiveFailures >= limit {
		t.Fatal("new operation inherited the open failure fuse")
	}
}

func TestAutomaticCompactionHealthTruncatesFailureCode(t *testing.T) {
	health := nextCompactionHealth(compactionHealthState{}, false, "run-1", "fp", errors.New(strings.Repeat("x", 700)))
	if len(health.FailureCode) != 512 {
		t.Fatalf("failure code length = %d, want 512", len(health.FailureCode))
	}
}

func TestLegacyCompactionHealthDecodesWithoutOperationID(t *testing.T) {
	states := map[string]json.RawMessage{
		agenthistory.CompactionHealthCapability: json.RawMessage(`{"fingerprint":"legacy-fp","consecutive_failures":2,"failure_code":"old failure"}`),
	}
	health, present, err := compactionHealthStateFrom(states)
	if err != nil || !present {
		t.Fatalf("legacy health decode: present=%v err=%v", present, err)
	}
	if health.OperationID != "" || health.Fingerprint != "legacy-fp" || health.ConsecutiveFailures != 2 || health.FailureCode != "old failure" {
		t.Fatalf("legacy health=%#v", health)
	}
	if !health.matchesAttempt("run-1", "legacy-fp") || health.matchesAttempt("run-1", "other-fp") {
		t.Fatal("legacy record did not fall back to the fingerprint comparison")
	}
	incremented := nextCompactionHealth(health, true, "run-1", "legacy-fp", errors.New("still failing"))
	if incremented.OperationID != "run-1" || incremented.ConsecutiveFailures != 3 {
		t.Fatalf("legacy matching fingerprint health=%#v, want upgraded operation count 3", incremented)
	}
	reset := nextCompactionHealth(health, true, "run-1", "other-fp", errors.New("different"))
	if reset.ConsecutiveFailures != 1 {
		t.Fatalf("legacy mismatched fingerprint health=%#v, want consecutive 1", reset)
	}
}

func TestCompactionSuccessClearsDurableHealth(t *testing.T) {
	states := map[string]json.RawMessage{
		agenthistory.CompactionHealthCapability: json.RawMessage(`{"operation_id":"run-1","fingerprint":"fp","consecutive_failures":2,"failure_code":"old failure"}`),
	}
	var events []Event
	sink := func(event Event) error {
		events = append(events, event)
		return nil
	}
	if err := clearCompactionHealth(sink, true); err != nil {
		t.Fatal(err)
	}
	delete(states, agenthistory.CompactionHealthCapability)
	if len(events) != 1 {
		t.Fatalf("events=%d, want 1 delete", len(events))
	}
	state, ok := events[0].(CapabilityState)
	if !ok || state.Capability != agenthistory.CompactionHealthCapability || !state.Delete {
		t.Fatalf("clear event=%#v, want capability delete", events[0])
	}
	if _, present, err := compactionHealthStateFrom(states); err != nil || present {
		t.Fatalf("cleared health persisted: present=%v err=%v", present, err)
	}
	if err := clearCompactionHealth(sink, false); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("absent health emitted an event: %#v", events)
	}
}
