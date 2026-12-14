package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentinteraction "github.com/alfredxw/denova/agent/lifecycle/interaction"
)

type agentRunInput struct {
	CommandID string `json:"commandId"`
	Input     struct {
		Text    string          `json:"text"`
		Context json.RawMessage `json:"context,omitempty"`
	} `json:"input"`
}

type streamEvent struct {
	sequence uint64
	Kind     string
	Data     any
}

func (e *agentExecution) consume(event agentevent.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	kind := "state"
	var data any
	switch payload := event.Payload.(type) {
	case agentevent.RunStarted:
		e.receipt.Result.Status = "running"
	case agentevent.AssistantDelta:
		e.receipt.Result.Text += payload.Delta
		kind, data = "delta", map[string]string{"delta": payload.Delta}
	case agentevent.InteractionRequested:
		e.receipt.Result.Status = "waiting"
		e.interactions = append(e.interactions, payload.Request)
		kind, data = "interaction", payload.Request
	case agentevent.InteractionResolved:
		e.receipt.Result.Status = "running"
		e.interactions = slices.DeleteFunc(e.interactions, func(req agentinteraction.InteractionRequest) bool { return req.ID == payload.ID })
	default:
		return
	}
	if kind == "state" {
		data = map[string]string{"status": e.receipt.Result.Status}
	}
	e.next++
	e.events = append(e.events, streamEvent{sequence: e.next, Kind: kind, Data: data})
	if len(e.events) > 256 {
		e.events = slices.Clone(e.events[len(e.events)-256:])
	}
}

func (e *agentExecution) finish(status string, runErr error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	select {
	case <-e.done:
		return
	default:
	}
	defer close(e.done)
	e.interactions = nil
	e.receipt.Result.Status = status
	if runErr != nil {
		_, e.receipt.Result.Error = ErrorResponse(runErr)
		slog.Warn("platform_agent_run_failed", "run", e.receipt.Result.Run.RunID, "error", runErr)
	}
	if snapshot, err := e.session.Snapshot(context.Background()); err == nil {
		for _, run := range snapshot.RecentRuns {
			if e.run != nil && run.ID == e.run.ID() {
				e.receipt.Result.Text = run.Output
			}
		}
	}
	if status == "completed" {
		page, err := e.product.ReadHistoryPage(context.Background(), -1, 100)
		if err != nil {
			e.receipt.Result.Status = "incomplete"
			_, e.receipt.Result.Error = ErrorResponse(err)
		}
		for i := len(page.Entries) - 1; i >= 0; i-- {
			entry := page.Entries[i]
			if e.run == nil || entry.RunID != e.run.ID() || entry.Role != "assistant" || entry.ID == "" {
				continue
			}
			e.receipt.Result.Completion = &struct {
				Agent    AgentRef `json:"agent"`
				RecordID string   `json:"recordId"`
			}{Agent: e.receipt.Result.Run.Agent, RecordID: entry.ID}
			break
		}
	}
	raw, err := json.Marshal(e.receipt)
	if err == nil {
		_, err = e.product.SetPlatformRecord(context.Background(), "request/"+stableID(e.receipt.CommandID), e.revision, raw)
	}
	if err != nil {
		e.receipt.Result.Status = "incomplete"
		_, e.receipt.Result.Error = ErrorResponse(err)
		slog.Error("platform_agent_receipt_commit_failed", "run", e.receipt.Result.Run.RunID, "error", err)
	}
	e.next++
	e.events = append(e.events, streamEvent{sequence: e.next, Kind: "result", Data: e.receipt.Result})
	slog.Info("platform_agent_run_settled", "run", e.receipt.Result.Run.RunID, "status", e.receipt.Result.Status)
}

func (s *AgentService) loadRun(ctx context.Context, caller *activation, runID string) (RunResult, *agentExecution, error) {
	sessionID, key, ok := strings.Cut(runID, ".")
	if !ok || len(key) != 64 {
		return RunResult{}, nil, failure("NOT_FOUND", "Unknown run")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	product, _, err := s.authorizedSession(ctx, caller, sessionID)
	if err != nil {
		return RunResult{}, nil, err
	}
	raw, _, err := product.PlatformRecord(ctx, "request/"+key)
	if err != nil {
		return RunResult{}, nil, err
	}
	if len(raw) == 0 {
		return RunResult{}, nil, failure("NOT_FOUND", "Unknown run")
	}
	var receipt agentReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return RunResult{}, nil, err
	}
	execution := s.live[sessionID]
	if execution != nil && execution.receipt.CommandID != receipt.CommandID {
		execution = nil
	}
	return s.resultLocked(receipt), execution, nil
}

func registerAgentRoutes(handle apiRouteRegistrar) {
	handle("GET /agents/definitions", func(w http.ResponseWriter, _ *http.Request, r *Runtime, caller *activation) error {
		s := r.manager.agents
		items := []string{}
		if _, err := s.definition(r, caller, "builtin/assistant"); err == nil {
			items = append(items, "builtin/assistant")
		}
		for _, entry := range caller.release.Manifest.privateAgents() {
			if id := "local:" + entry.ID; func() bool { _, err := s.definition(r, caller, id); return err == nil }() {
				items = append(items, id)
			}
		}
		return writeOK(w, map[string]any{"items": items})
	})
	handle("POST /agents/sessions", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[EnsureAgentSession](req)
		if err != nil {
			return err
		}
		session, created, err := r.manager.agents.ensure(req.Context(), r, caller, input)
		if err != nil {
			return err
		}
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeResponse(w, status, session)
		return nil
	})
	handle("GET /agents/sessions/{sessionId}", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		s := r.manager.agents
		s.mu.Lock()
		defer s.mu.Unlock()
		id := req.PathValue("sessionId")
		_, cfg, err := s.authorizedSession(req.Context(), caller, id)
		if err != nil {
			return err
		}
		return writeOK(w, AgentSession{Ref: agentReference(cfg.Scope.ProjectID, id), Definition: cfg.Definition, Key: cfg.Key})
	})
	handle("GET /agents/sessions/{sessionId}/history", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		s := r.manager.agents
		s.mu.Lock()
		defer s.mu.Unlock()
		product, _, err := s.authorizedSession(req.Context(), caller, req.PathValue("sessionId"))
		if err != nil {
			return err
		}
		before := -1
		if c := req.URL.Query().Get("cursor"); c != "" {
			before, _ = strconv.Atoi(c)
		}
		limit, _ := strconv.Atoi(req.URL.Query().Get("limit"))
		if limit <= 0 || limit > 100 {
			limit = 50
		}
		page, err := product.ReadHistoryPage(req.Context(), before, limit)
		if err != nil {
			return err
		}
		items := make([]map[string]any, 0, len(page.Entries))
		for _, e := range page.Entries {
			items = append(items, map[string]any{"recordId": e.ID, "role": e.Role, "text": e.Content, "createdAt": e.CreatedAt})
		}
		cursor := ""
		if page.HasMore {
			cursor = strconv.Itoa(page.NextBefore)
		}
		return writeOK(w, map[string]any{"items": items, "cursor": cursor})
	})
	handle("POST /agents/sessions/{sessionId}/runs", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		input, err := readJSONBody[agentRunInput](req)
		if err != nil {
			return err
		}
		result, err := r.manager.agents.start(req.Context(), r, caller, req.PathValue("sessionId"), input.CommandID, input.Input.Text, input.Input.Context)
		if err != nil {
			return err
		}
		writeResponse(w, http.StatusAccepted, result)
		return nil
	})
	handle("GET /agents/sessions/{sessionId}/runs", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		s := r.manager.agents
		s.mu.Lock()
		defer s.mu.Unlock()
		product, _, err := s.authorizedSession(req.Context(), caller, req.PathValue("sessionId"))
		if err != nil {
			return err
		}
		raw, _, err := product.PlatformRecord(req.Context(), "request/"+stableID(req.URL.Query().Get("commandId")))
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return failure("NOT_FOUND", "Unknown commandId")
		}
		var receipt agentReceipt
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return err
		}
		return writeOK(w, s.resultLocked(receipt))
	})
	handle("GET /agents/runs/{runId}", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		result, _, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
		return writeJSONResult(w, result, err)
	})
	handle("GET /agents/runs/{runId}/events", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		result, execution, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
		if err != nil {
			return err
		}
		return serveAgentEvents(w, req, execution, result)
	})
	handle("POST /agents/runs/{runId}/cancel", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		result, execution, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
		if err != nil {
			return err
		}
		if execution != nil && execution.run != nil {
			if _, err := execution.run.Abort(req.Context(), agentevent.AbortRequest{Reason: "Cancelled by caller"}); err != nil {
				return err
			}
		}
		return writeOK(w, result)
	})
	handle("POST /agents/runs/{runId}/interactions/{interactionId}/responses", func(w http.ResponseWriter, req *http.Request, r *Runtime, caller *activation) error {
		_, execution, err := r.manager.agents.loadRun(req.Context(), caller, req.PathValue("runId"))
		if err != nil {
			return err
		}
		if execution == nil || execution.run == nil {
			return failure("RUNTIME_UNAVAILABLE", "Run is not active")
		}
		snapshot, err := execution.session.Snapshot(req.Context())
		if err != nil {
			return err
		}
		interactionID := req.PathValue("interactionId")
		if !slices.ContainsFunc(snapshot.PendingInteractions, func(i agentinteraction.InteractionRequest) bool {
			return i.ID == interactionID && i.Kind == agentinteraction.InteractionAsk
		}) {
			return failure("PERMISSION_DENIED", "Only ordinary questions can be answered through the consumer API")
		}
		answer, err := readJSONBody[agentinteraction.InteractionResponse](req)
		if err != nil {
			return err
		}
		if err := execution.run.Respond(req.Context(), interactionID, answer); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
}

func serveAgentEvents(w http.ResponseWriter, request *http.Request, execution *agentExecution, result RunResult) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return failure("UNSUPPORTED", "Streaming is unavailable")
	}
	lastID := request.Header.Get("Last-Event-ID")
	var after uint64
	var interactions []agentinteraction.InteractionRequest
	if execution != nil {
		execution.mu.Lock()
		if lastID != "" {
			generation, sequence, _ := strings.Cut(lastID, ":")
			after, _ = strconv.ParseUint(sequence, 10, 64)
			if generation != execution.generation || after > execution.next || (len(execution.events) > 0 && after+1 < execution.events[0].sequence) {
				execution.mu.Unlock()
				return failure("CURSOR_EXPIRED", "Request a new snapshot")
			}
		}
		result, after, interactions = execution.receipt.Result, execution.next, slices.Clone(execution.interactions)
		execution.mu.Unlock()
	} else if lastID != "" {
		return failure("CURSOR_EXPIRED", "Request a new snapshot after restart")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	send := func(kind, cursor string, data any) error {
		encoded, err := json.Marshal(data)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", cursor, kind, encoded)
		flusher.Flush()
		return err
	}
	cursor := ""
	if execution != nil {
		cursor = execution.generation + ":" + strconv.FormatUint(after, 10)
	}
	if send("snapshot", cursor, map[string]any{"snapshot": result, "cursor": cursor}) != nil || execution == nil {
		return nil
	}
	for _, interaction := range interactions {
		if send("interaction", cursor, interaction) != nil {
			return nil
		}
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-request.Context().Done():
			return nil
		case <-ticker.C:
		}
		execution.mu.Lock()
		events, next := slices.Clone(execution.events), execution.next
		execution.mu.Unlock()
		if len(events) > 0 && after+1 < events[0].sequence {
			_ = send("error", "", map[string]string{"code": "CURSOR_EXPIRED"})
			return nil
		}
		for _, event := range events {
			if event.sequence <= after {
				continue
			}
			if send(event.Kind, execution.generation+":"+strconv.FormatUint(event.sequence, 10), event.Data) != nil {
				return nil
			}
		}
		after = next
		select {
		case <-execution.done:
			return nil
		default:
		}
	}
}
