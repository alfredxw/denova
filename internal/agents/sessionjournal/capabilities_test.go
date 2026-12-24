package sessionjournal

import (
	"encoding/json"
	"testing"

	"denova/internal/agents/conversationjournal"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestCapabilityRecoveryAndUpdate(t *testing.T) {
	var projection Projection
	key := agentsession.Named("capability-recovery")
	for i, state := range []string{`{"items":["first"]}`, `{"items":["second"]}`, "", `{"items":["restored"]}`} {
		kind, data := capabilitySetKind, map[string]any{"capability": "todo"}
		if state == "" {
			kind = capabilityDeleteKind
		} else {
			data["state"] = json.RawMessage(state)
		}
		body, _ := json.Marshal(data)
		rev := agentsession.Revision(i + 1)
		payload, _ := json.Marshal(Envelope{Type: RecordType, Key: key, Revision: rev, Kind: kind, Version: 1, Data: body})
		if handled, err := projection.Apply(conversationjournal.Record{Location: conversationjournal.Location{Cursor: conversationjournal.Cursor(i + 1)}, Payload: payload}); err != nil || !handled {
			t.Fatalf("apply: handled=%v err=%v", handled, err)
		}
		snapshot, err := json.Marshal(projection)
		if err != nil {
			t.Fatal(err)
		}
		var restored Projection
		if err := json.Unmarshal(snapshot, &restored); err != nil || restored.Normalize() != nil {
			t.Fatalf("restore/normalize failed: %v", err)
		}
		for _, current := range []*Projection{&projection, &restored} {
			if value, present, err := current.Capability(key, "todo"); err != nil || present != (state != "") || string(value) != state {
				t.Fatalf("rev %d: value=%s present=%v err=%v", rev, value, present, err)
			}
			if value, present, err := current.Capability(key, "missing"); err != nil || present || value != nil {
				t.Fatalf("missing capability: value=%s present=%v err=%v", value, present, err)
			}
			next, err := current.CapabilityUpdate(key, "todo", func(raw json.RawMessage, found bool) (json.RawMessage, error) {
				if string(raw) != state || found != (state != "") {
					t.Fatalf("stale capability: %s, %v", raw, found)
				}
				return json.RawMessage(`{"items":["next"]}`), nil
			})
			if err != nil || next == nil || next.Revision != rev+1 {
				t.Fatalf("update: envelope=%+v err=%v", next, err)
			}
		}
	}
}

func TestCapabilityChangesArePreparedAtomically(t *testing.T) {
	var projection Projection
	key := agentsession.Named("atomic-capabilities")
	if _, err := projection.CapabilityChanges(key, func(CapabilityReader) (map[string]json.RawMessage, error) {
		return map[string]json.RawMessage{"control": json.RawMessage(`{"phase":"running"}`), "receipt": json.RawMessage(`invalid`)}, nil
	}); err == nil {
		t.Fatal("invalid second state accepted")
	}
	if rev, _ := projection.Revision(key); rev != 0 {
		t.Fatal("failed preparation changed the projection")
	}
	records, err := projection.CapabilityChanges(key, func(read CapabilityReader) (map[string]json.RawMessage, error) {
		if _, found, err := read("control"); err != nil || found {
			t.Fatalf("partial control state: %v", err)
		}
		return map[string]json.RawMessage{"control": json.RawMessage(`{"phase":"running"}`), "receipt": json.RawMessage(`{"command_id":"start"}`)}, nil
	})
	if err != nil || len(records) != 2 {
		t.Fatalf("prepare changes: %+v %v", records, err)
	}
	for i, record := range records {
		if record.Revision != agentsession.Revision(i+1) {
			t.Fatalf("revision gap: %+v", record)
		}
		payload, _ := json.Marshal(record)
		if _, err := projection.Apply(conversationjournal.Record{Location: conversationjournal.Location{Cursor: 1, RecordIndex: i}, Payload: payload}); err != nil {
			t.Fatal(err)
		}
	}
	if records, err := projection.CapabilityChanges(key, func(read CapabilityReader) (map[string]json.RawMessage, error) {
		raw, _, err := read("control")
		return map[string]json.RawMessage{"control": raw, "receipt": nil}, err
	}); err != nil || len(records) != 0 {
		t.Fatalf("unchanged states produced writes: %+v %v", records, err)
	}
}
