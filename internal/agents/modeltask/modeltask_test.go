package modeltask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"denova/config"
	"denova/internal/agents/decision"
	"denova/internal/automation"
	"denova/internal/book/lore"
)

func decisionTestConfig(endpoint string) *config.Config {
	return &config.Config{
		Decision: &config.DecisionSettings{
			Enabled: true, DefaultProfileID: "test", LoreClassification: true, SemanticTriggers: true,
			Endpoints: []config.DecisionEndpointSettings{{ID: "local", Endpoint: endpoint + "/v1/systemone", APIKey: "test-key"}},
			Profiles:  []config.DecisionProfileSettings{{ID: "test", EndpointID: "local", Model: "decision-test"}},
		},
		ModelEndpoints: []config.ModelEndpointSettings{{ID: "test", Provider: "openai-compatible", Protocol: "openai-chat-completions", BaseURL: endpoint + "/v1", APIKey: "test-key"}},
		ModelProfiles:  []config.ModelProfileSettings{{ID: "test", EndpointID: "test", Model: "language-test"}},
		AgentModels:    config.AgentModelSettings{Default: config.AgentModelOverride{ProfileID: "test"}},
		Language:       "en-US",
	}
}

func writeTestChat(w http.ResponseWriter, content string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": "test", "model": "language-test", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": content}, "finish_reason": "stop"}}})
}

func TestChoiceFallbackAndLoreDecisionPartialResults(t *testing.T) {
	var llmCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/systemone" {
			if r.Header.Get("Authorization") != "Bearer test-key" {
				t.Error("missing bearer authentication")
			}
			_, _ = w.Write([]byte(`{"answers":{"background":{"type":"choice","choice":"keep","confidence":0.98,"probabilities":{"keep":1}},"ambient":{"type":"choice","choice":"keep","confidence":0.1,"probabilities":{"keep":1}}}}`))
			return
		}
		llmCalls.Add(1)
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var in struct {
			Questions map[string]decision.Question `json:"questions"`
		}
		if err := json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Content), &in); err != nil || len(in.Questions) != 1 || in.Questions["ambient"].Type != "choice" {
			t.Errorf("fallback reran accepted questions: %s", req.Messages[len(req.Messages)-1].Content)
		}
		writeTestChat(w, `{"answers":{"ambient":"clear","background":"invented"}}`)
	}))
	defer srv.Close()
	cfg := decisionTestConfig(srv.URL)
	q := decision.Choice("Choose stage media.", map[string]string{"keep": "Keep", "clear": "Clear"})
	qs := map[string]decision.Question{"background": q, "ambient": q}
	selected, err := SelectChoices(t.Context(), cfg, config.AgentKindToolAgent, "test", "Completed prose", qs, .8)
	if err != nil || selected["background"] != "keep" || selected["ambient"] != "clear" || llmCalls.Load() != 1 {
		t.Fatalf("partial fallback: %v %v", selected, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := SelectChoices(ctx, cfg, config.AgentKindToolAgent, "test", "", qs, .8); err != context.Canceled || llmCalls.Load() != 1 {
		t.Fatalf("cancel: err=%v calls=%d", err, llmCalls.Load())
	}

	loreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			http.Error(w, "offline", 400)
			return
		}
		_, _ = w.Write([]byte(`{"answers":{"item_0":{"type":"choice","choice":"character","confidence":0.99,"probabilities":{"character":1}},"item_1":{"type":"choice","choice":"invented","confidence":0.99,"probabilities":{"invented":1}}}}`))
	}))
	defer loreSrv.Close()
	loreCfg := decisionTestConfig(loreSrv.URL)
	loreCfg.Workspace = t.TempDir()
	results, err := ClassifyLoreItems(t.Context(), loreCfg, []lore.ClassificationInput{{ID: "alice", Name: "Alice"}, {ID: "ambiguous", Name: "X"}})
	if err != nil || len(results) != 1 || results[0].ID != "alice" || results[0].Type != "character" {
		t.Fatalf("lost accepted classification: %+v %v", results, err)
	}
}

func TestSemanticDecisionRequiresEvidenceAndFallback(t *testing.T) {
	for _, mode := range []string{"negative", "supported", "unsupported", "offline", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			var llmCalls, decCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/systemone" {
					llmCalls.Add(1)
					writeTestChat(w, `{"matched":false,"confidence":0.7,"reason":"Insufficient evidence"}`)
					return
				}
				decCalls.Add(1)
				if mode == "offline" {
					http.Error(w, "unavailable", 503)
					return
				}
				choice, evidence := "satisfied", "evidence_0"
				if mode == "negative" {
					choice = "not_satisfied"
				} else if mode == "unsupported" {
					evidence = "none"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"answers": map[string]any{
					"condition": map[string]any{"type": "choice", "choice": choice, "confidence": .99, "probabilities": map[string]float64{choice: 1}},
					"evidence":  map[string]any{"type": "choice", "choice": evidence, "confidence": .99, "probabilities": map[string]float64{evidence: 1}},
				}})
			}))
			defer srv.Close()
			cfg := decisionTestConfig(srv.URL)
			cfg.Workspace, cfg.Decision.Enabled = t.TempDir(), mode != "disabled"
			rec := automation.SemanticTriggerRequest{Condition: "The gate opened", Instruction: "Evaluate the gate.",
				Context: automation.TriggerContext{Evidence: []automation.TriggerEvidence{{Ref: "turn-1", Title: "The gate", Snippet: "The gate opened."}}}}
			if mode == "supported" {
				rec.Condition = strings.Repeat("The gate opened. ", 600)
			}
			raw, err := EvaluateSemanticTrigger(t.Context(), cfg, config.AgentKindGeneral, rec)
			if err != nil {
				t.Fatal(err)
			}
			eval, err := automation.ParseSemanticEvaluation(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := automation.ValidateSemanticEvaluationEvidence(eval, rec.Context); err != nil {
				t.Fatal(err)
			}
			wantFallback := mode == "unsupported" || mode == "offline" || mode == "disabled"
			if (llmCalls.Load() == 1) != wantFallback || (mode == "disabled" && decCalls.Load() != 0) || eval.Matched != (mode == "supported") {
				t.Fatalf("mode=%s llm=%d dec=%d eval=%+v", mode, llmCalls.Load(), decCalls.Load(), eval)
			}
		})
	}
}

func TestInlineEditStreamAndValidation(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, part := range []string{"```markdown\n", "温照野缓缓按住剑柄，", "“潮汐要涨了。”", "\n```"} {
			p, _ := json.Marshal(map[string]any{"id": "c", "object": "chat.completion.chunk", "model": "mock-model", "choices": []map[string]any{{"index": 0, "delta": map[string]any{"content": part}}}})
			fmt.Fprintf(w, "data: %s\n\n", p)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	var deltas []string
	got, err := StreamInlineEdit(context.Background(), &config.Config{OpenAIModel: "mock-model", OpenAIBaseURL: srv.URL + "/v1", OpenAIAPIKey: "test-key"}, config.AgentKindIDE, InlineEditRequest{
		Mode: InlineEditModeWriting, Instruction: "让动作和语气更有压迫感", Selection: "温照野说：“潮汐快涨了。”",
		Before: "港口的夜雾越压越低。", After: "远处的钟声紧跟着响起。", StyleGuidance: "冷峻克制。",
		LoreItems: []InlineEditLoreContext{{Name: "温照野", Type: "character", Description: "港城巡夜司执事。"}},
	}, func(d string) error { deltas = append(deltas, d); return nil })
	if err != nil || len(deltas) != 4 || got != "温照野缓缓按住剑柄，“潮汐要涨了。”" {
		t.Fatalf("got=%q deltas=%d err=%v", got, len(deltas), err)
	}
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		t.Fatalf("expected zero tools, got %v", tools)
	}
	var text strings.Builder
	for _, item := range body["messages"].([]any) {
		text.WriteString(item.(map[string]any)["content"].(string) + "\n")
	}
	for _, needle := range []string{"<narrative_style>", "<lore_context>", "温照野", "<target_selection>", "<instruction>"} {
		if !strings.Contains(text.String(), needle) {
			t.Fatalf("missing %q", needle)
		}
	}
	if strings.Contains(text.String(), "send delegate") {
		t.Fatal("unexpected delegation contract")
	}

	if _, err := ResolveInlineEditModel(&config.Config{OpenAIModel: "gpt-5", OpenAIBaseURL: "https://api.openai.com/v1"}, config.AgentKindIDE); !errors.Is(err, ErrInlineEditModelNotConfigured) {
		t.Fatalf("missing key err=%v", err)
	}
	if resolved, err := ResolveInlineEditModel(&config.Config{OpenAIModel: "qwen3", OpenAIBaseURL: "http://127.0.0.1:11434/v1"}, config.AgentKindIDE); err != nil || resolved.Model != "qwen3" {
		t.Fatalf("loopback resolved=%+v err=%v", resolved, err)
	}
	if err := ValidateInlineEditRequest(InlineEditRequest{Mode: InlineEditModeWriting, Instruction: "Polish", Selection: strings.Repeat("字", InlineEditMaxSelectionChars+1)}); !errors.Is(err, ErrInlineEditSelectionTooLong) {
		t.Fatalf("oversized err=%v", err)
	}
}
