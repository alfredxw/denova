package sse

import (
	"maps"
	"time"

	novaApp "denova/internal/app"
	apptask "denova/internal/app/task"
)

// Transport flush window bounding display latency while coalescing provider token deltas.
const taskEventCoalesceWindow = 8 * time.Millisecond

func coalesceTaskEvents(events []apptask.Event) []apptask.Event {
	if len(events) < 2 {
		return append([]apptask.Event(nil), events...)
	}
	coalesced := make([]apptask.Event, 0, len(events))
	for _, item := range events {
		if n := len(coalesced); n > 0 {
			if merged, ok := mergeTaskEvents(coalesced[n-1], item); ok {
				coalesced[n-1] = merged
				continue
			}
		}
		coalesced = append(coalesced, item)
	}
	return coalesced
}

var coalescedCompareKeys = [...]string{
	"run_id", "display_segment_id", "display_phase", "agent_cycle",
	"agent_kind", "agent_name", "root_agent_name", "subagent",
	"subagent_session_id", "subagent_type", "parent_call_id", "id", "index", "name",
}

func mergeTaskEvents(left, right apptask.Event) (apptask.Event, bool) {
	field := coalescedTaskEventField(left.Event.Type)
	if field == "" || left.Event.Type != right.Event.Type || right.Cursor < left.Cursor {
		return apptask.Event{}, false
	}
	lm, lok := left.Event.Data.(map[string]any)
	rm, rok := right.Event.Data.(map[string]any)
	if !lok || !rok || len(lm) != len(rm) {
		return apptask.Event{}, false
	}
	lt, lok := lm[field].(string)
	rt, rok := rm[field].(string)
	if !lok || !rok {
		return apptask.Event{}, false
	}
	for _, key := range coalescedCompareKeys {
		lv, lexists := lm[key]
		rv, rexists := rm[key]
		if lexists != rexists || lv != rv {
			return apptask.Event{}, false
		}
	}
	// If any extra keys exist beyond the known metadata keys, require exact match.
	for key, lv := range lm {
		if key == field {
			continue
		}
		rv, exists := rm[key]
		if !exists {
			return apptask.Event{}, false
		}
		switch l := lv.(type) {
		case string, bool, int, int64, float64:
			if rv != lv {
				return apptask.Event{}, false
			}
		case []string:
			r, ok := rv.([]string)
			if !ok || len(l) != len(r) {
				return apptask.Event{}, false
			}
			for i := range l {
				if l[i] != r[i] {
					return apptask.Event{}, false
				}
			}
		default:
			return apptask.Event{}, false
		}
	}
	merged := maps.Clone(lm)
	merged[field] = lt + rt
	return apptask.Event{
		Cursor: right.Cursor,
		Event:  novaApp.AgentEvent{Type: left.Event.Type, Data: merged},
	}, true
}

func coalescedTaskEventField(eventType string) string {
	switch eventType {
	case "chunk", "thinking":
		return "content"
	case "tool_args_delta":
		return "delta"
	default:
		return ""
	}
}

// writeCoalescedTaskEventStream preserves event order and exact delta text while
// flushing immediately at semantic boundaries and emitting keepalive heartbeats.
func writeCoalescedTaskEventStream(
	events <-chan apptask.Event,
	write func(apptask.Event) error,
	heartbeatInterval time.Duration,
	heartbeat func() error,
) (apptask.Event, error) {
	var pending *apptask.Event
	var flush <-chan time.Time
	var ticker *time.Ticker
	var heartbeatC <-chan time.Time
	if heartbeatInterval > 0 && heartbeat != nil {
		ticker = time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		heartbeatC = ticker.C
	}
	resetHeartbeat := func() {
		if ticker != nil {
			ticker.Reset(heartbeatInterval)
		}
	}
	emitImmediate := func(item apptask.Event) error {
		if err := write(item); err != nil {
			return err
		}
		resetHeartbeat()
		return nil
	}
	for {
		if pending == nil {
			select {
			case item, ok := <-events:
				if !ok {
					return apptask.Event{}, nil
				}
				if coalescedTaskEventField(item.Event.Type) == "" {
					if err := emitImmediate(item); err != nil {
						return item, err
					}
					continue
				}
				pending = &item
				flush = time.After(taskEventCoalesceWindow)
			case <-heartbeatC:
				if err := heartbeat(); err != nil {
					return apptask.Event{}, err
				}
			}
			continue
		}

		select {
		case item, ok := <-events:
			if !ok {
				if err := write(*pending); err != nil {
					return *pending, err
				}
				return apptask.Event{}, nil
			}
			if merged, ok := mergeTaskEvents(*pending, item); ok {
				pending = &merged
				continue
			}
			if err := emitImmediate(*pending); err != nil {
				return *pending, err
			}
			pending, flush = nil, nil
			if coalescedTaskEventField(item.Event.Type) == "" {
				if err := emitImmediate(item); err != nil {
					return item, err
				}
				continue
			}
			pending = &item
			flush = time.After(taskEventCoalesceWindow)
		case <-flush:
			if err := emitImmediate(*pending); err != nil {
				return *pending, err
			}
			pending, flush = nil, nil
		}
	}
}
