package protocols_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alfredxw/denova/agent"
	agentexecution "github.com/alfredxw/denova/agent/engine/execution"
	agentasync "github.com/alfredxw/denova/agent/internal/async"
	agentevent "github.com/alfredxw/denova/agent/lifecycle/event"
	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/anthropicmessages"
	"github.com/alfredxw/denova/agent/model/providers/protocols/googlegenerativeai"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openaichatcompletions"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openairesponses"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
)

func TestAdaptersMakeOneHTTPAttemptAndPreserveRetryHints(t *testing.T) {
	for _, adapter := range []providers.ProtocolAdapter{anthropicmessages.NewAdapter(), openaichatcompletions.NewAdapter(), openairesponses.NewAdapter(), googlegenerativeai.NewAdapter()} {
		t.Run(string(adapter.ID()), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "4")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"message":"temporarily overloaded","type":"overloaded_error","code":"server_error"}}`))
			}))
			defer server.Close()
			model, err := adapter.New(context.Background(), providers.ModelConfig{
				Provider: providers.ProviderOpenAICompatible, Protocol: adapter.ID(), APIKey: "test-key",
				Model: "test-model", BaseURL: server.URL, HTTPClient: server.Client(),
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = model.Generate(context.Background(), []*agentschema.Message{agentschema.UserMessage("go")})
			var failure *providers.APIError
			if !errors.As(err, &failure) || !failure.Retryable() || failure.RetryDelay() != 4*time.Second || calls.Load() != 1 {
				t.Fatalf("error=%#v calls=%d", err, calls.Load())
			}
			decision := agentmodel.TransientRetry(context.Background(), agentmodel.RetryContext{Attempt: 1, Err: err, OutputState: agentmodel.ModelOutputNone})
			if decision.Action != agentmodel.RetryAgain || decision.Delay < 4*time.Second {
				t.Fatalf("retry=%#v", decision)
			}
		})
	}
}

func TestPermanentProviderFailuresDoNotRetry(t *testing.T) {
	for _, failure := range []*providers.APIError{
		{StatusCode: 401}, {StatusCode: 403}, {StatusCode: 400},
		{StatusCode: 429, Code: "insufficient_quota"}, {StatusCode: 429, Kind: "billing_hard_limit_reached"},
	} {
		decision := agentmodel.TransientRetry(context.Background(), agentmodel.RetryContext{Attempt: 1, Err: failure})
		if decision.Action != agentmodel.RetryStop {
			t.Fatalf("failure=%#v decision=%#v", failure, decision)
		}
	}
}

func firstSSEDeltaForProtocol(proto providers.ProtocolID) string {
	switch proto {
	case providers.ProtocolOpenAIChatCompletions:
		return "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"hi\"}}]}\n\n"
	case providers.ProtocolOpenAIResponses:
		return "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"status\":\"in_progress\",\"model\":\"test-model\"}}\n\nevent: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"hi\"}\n\n"
	case providers.ProtocolAnthropicMessages:
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"test-model\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\nevent: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n"
	case providers.ProtocolGoogleGenerativeAI:
		return "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]}}]}\n\n"
	default:
		panic(fmt.Sprintf("unexpected protocol %q", proto))
	}
}

func TestAdaptersSurfaceRetryableTimeoutsOnStalledHeadersAndStreams(t *testing.T) {
	adapters := []providers.ProtocolAdapter{
		anthropicmessages.NewAdapter(),
		openaichatcompletions.NewAdapter(),
		openairesponses.NewAdapter(),
		googlegenerativeai.NewAdapter(),
	}
	for _, adapter := range adapters {
		t.Run(string(adapter.ID())+"/stalled_headers", func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer func() { close(release); server.Close() }()

			model, err := adapter.New(context.Background(), providers.ModelConfig{
				Provider: providers.ProviderOpenAICompatible, Protocol: adapter.ID(), APIKey: "test-key",
				Model: "test-model", BaseURL: server.URL, HTTPClient: server.Client(),
			})
			if err != nil {
				t.Fatal(err)
			}
			// Run-level idle 180ms caps per-attempt response_header timeout at 90ms.
			runCtx, _, stopIdle := agentasync.StartIdleTimeout(context.Background(), 180*time.Millisecond)
			defer stopIdle()

			stream, err := model.Stream(runCtx, []*agentschema.Message{agentschema.UserMessage("go")})
			if err == nil {
				defer stream.Close()
				for {
					_, err = stream.Recv()
					if err != nil {
						break
					}
				}
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected deadline error from stalled headers, got %v", err)
			}
			if runCtx.Err() != nil {
				t.Fatalf("parent run context must remain alive for retry, got %v", runCtx.Err())
			}
			decision := agentmodel.TransientRetry(runCtx, agentmodel.RetryContext{Attempt: 1, Err: err, OutputState: agentmodel.ModelOutputNone})
			if decision.Action != agentmodel.RetryAgain {
				t.Fatalf("expected RetryAgain for stalled headers, got %+v (err=%v)", decision, err)
			}
		})

		t.Run(string(adapter.ID())+"/stalled_mid_stream", func(t *testing.T) {
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, firstSSEDeltaForProtocol(adapter.ID()))
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer func() { close(release); server.Close() }()

			model, err := adapter.New(context.Background(), providers.ModelConfig{
				Provider: providers.ProviderOpenAICompatible, Protocol: adapter.ID(), APIKey: "test-key",
				Model: "test-model", BaseURL: server.URL, HTTPClient: server.Client(),
			})
			if err != nil {
				t.Fatal(err)
			}
			runCtx, _, stopIdle := agentasync.StartIdleTimeout(context.Background(), 180*time.Millisecond)
			defer stopIdle()

			stream, err := model.Stream(runCtx, []*agentschema.Message{agentschema.UserMessage("go")})
			if err != nil {
				t.Fatalf("Stream() failed before first delta: %v", err)
			}
			defer stream.Close()

			var gotDelta bool
			var streamErr error
			for {
				msg, recvErr := stream.Recv()
				if recvErr != nil {
					streamErr = recvErr
					break
				}
				if msg != nil && msg.Content != "" {
					gotDelta = true
				}
			}
			if !gotDelta {
				t.Fatalf("expected at least one content delta before stall (err=%v)", streamErr)
			}
			if !errors.Is(streamErr, context.DeadlineExceeded) {
				t.Fatalf("expected deadline error on mid-stream stall, got %v", streamErr)
			}
			if runCtx.Err() != nil {
				t.Fatalf("parent run context must remain alive for retry, got %v", runCtx.Err())
			}
			decision := agentmodel.TransientRetry(runCtx, agentmodel.RetryContext{Attempt: 1, Err: streamErr, OutputState: agentmodel.ModelOutputPartial})
			if decision.Action != agentmodel.RetryAgain {
				t.Fatalf("expected RetryAgain for mid-stream stall, got %+v (err=%v)", decision, streamErr)
			}
		})
	}
}

func TestOpenAIChatCompletionsHeartbeatsKeepStreamAndRunAlive(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		frames := []string{
			": OPENROUTER PROCESSING\n\n",
			"event: ping\ndata: keep-alive\n\n",
			": OPENROUTER PROCESSING\n\n",
			"event: heartbeat\ndata: heartbeat\n\n",
			": OPENROUTER PROCESSING\n\n",
			": OPENROUTER PROCESSING\n\n",
		}
		for _, frame := range frames {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(30 * time.Millisecond):
			}
			_, _ = io.WriteString(w, frame)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ready\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer server.Close()

	model, err := openaichatcompletions.NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderOpenAICompatible, Protocol: providers.ProtocolOpenAIChatCompletions,
		APIKey: "test-key", Model: "test-model", BaseURL: server.URL, HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	// Total heartbeat silence is ~180ms, exceeding both 60ms per-attempt cap and 120ms run idle timeout.
	runCtx, _, stopIdle := agentasync.StartIdleTimeout(context.Background(), 120*time.Millisecond)
	defer stopIdle()

	stream, err := model.Stream(runCtx, []*agentschema.Message{agentschema.UserMessage("think")})
	if err != nil {
		t.Fatalf("Stream() failed: %v", err)
	}
	msg, err := agentmodel.ConcatMessageStream(stream)
	if err != nil {
		t.Fatalf("expected heartbeat-protected stream to succeed, got %v", err)
	}
	if msg.Content != "ready" {
		t.Fatalf("content = %q, want ready", msg.Content)
	}
	if runCtx.Err() != nil {
		t.Fatalf("run context unexpectedly canceled: %v", runCtx.Err())
	}
}

func TestAgentEngineRetriesStalledMidStreamAndRecovers(t *testing.T) {
	var attempts atomic.Int32
	releaseFirst := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		if n == 1 {
			_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"partial\"}}]}\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-releaseFirst:
			}
			return
		}
		_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-2\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer func() { close(releaseFirst); server.Close() }()

	model, err := openaichatcompletions.NewAdapter().New(context.Background(), providers.ModelConfig{
		Provider: providers.ProviderOpenAICompatible, Protocol: providers.ProtocolOpenAIChatCompletions,
		APIKey: "test-key", Model: "test-model", BaseURL: server.URL, HTTPClient: server.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := agent.New(context.Background(), agent.Definition{
		Name:          "retry-e2e",
		Model:         model,
		ModelIdentity: agentschema.CapabilityIdentity{Kind: "test.model", Version: 1},
		Execution: agentexecution.ExecutionPolicy{
			IdleTimeout:      200 * time.Millisecond,
			ModelMaxAttempts: 3,
			RetryIdentity:    agentschema.CapabilityIdentity{Kind: "test.retry", Version: 1},
			Retry: &agentmodel.RetryConfig{Decide: func(ctx context.Context, attempt agentmodel.RetryContext) agentmodel.RetryDecision {
				d := agentmodel.TransientRetry(ctx, attempt)
				if d.Action == agentmodel.RetryAgain {
					d.Delay = 10 * time.Millisecond
				}
				return d
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(context.Background()) }()
	sess, err := a.Session(context.Background(), agentsession.Named("retry-e2e"))
	if err != nil {
		t.Fatal(err)
	}

	run, err := sess.Run(context.Background(), agentschema.Text("hi"))
	if err != nil {
		t.Fatal(err)
	}
	var retries []agentevent.ModelRetry
	var finalContent string
	for ev := range run.Events() {
		switch p := ev.Payload.(type) {
		case agentevent.ModelRetry:
			retries = append(retries, p)
		case agentevent.AssistantFinal:
			finalContent = p.Content
		}
	}
	result, err := run.Wait(context.Background())
	if err != nil {
		t.Fatalf("expected run to recover via retry, got %v", err)
	}
	if result.Status != agentschema.ResultCompleted {
		t.Fatalf("status = %q, want completed", result.Status)
	}
	if attempts.Load() != 2 || len(retries) != 1 || retries[0].OutputState != agentmodel.ModelOutputPartial {
		t.Fatalf("attempts=%d retries=%+v", attempts.Load(), retries)
	}
	if finalContent != "recovered" {
		t.Fatalf("finalContent = %q, want recovered", finalContent)
	}
}
