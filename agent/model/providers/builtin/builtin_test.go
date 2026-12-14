package builtin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alfredxw/denova/agent"
	"github.com/alfredxw/denova/agent/internal/testkit"
	"github.com/alfredxw/denova/agent/model/providers"
	"github.com/alfredxw/denova/agent/model/providers/protocols/openairesponses"
	agentschema "github.com/alfredxw/denova/agent/schema"
	agentsession "github.com/alfredxw/denova/agent/session"
	agenttool "github.com/alfredxw/denova/agent/tool"
	"github.com/alfredxw/denova/agent/tool/permission"
	"google.golang.org/genai"
)

func TestPresetsAndPreparedImageTransport(t *testing.T) {
	reg := testkit.Must(NewRegistry())(t)
	native := testkit.Must(reg.Resolve(providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: "google-generative-ai", Model: "gemini-3.5-flash"}))(t)
	existing := testkit.Must(reg.Resolve(providers.ModelConfig{Provider: providers.ProviderGoogle, Model: "gemini-3.5-flash"}))(t)
	if native.BaseURL != "https://generativelanguage.googleapis.com" ||
		existing.Protocol != providers.ProtocolOpenAIChatCompletions || existing.BaseURL != "https://generativelanguage.googleapis.com/v1beta/openai" {
		t.Fatalf("google resolve mismatch: native=%+v existing=%+v", native, existing)
	}

	var foundOpenAI bool
	for _, p := range testkit.Must(providerPresets())(t) {
		if p.ID == providers.ProviderOpenAI {
			foundOpenAI = true
			var compat openairesponses.Compatibility
			if err := providers.DecodeProtocolOptions(p.Endpoints[providers.ProtocolOpenAIResponses].ProtocolOptions, &compat); err != nil ||
				compat.Store != openairesponses.StoreModeFalse || !compat.IncludeEncryptedReasoning || compat.ReasoningContext != openairesponses.ReasoningContextAllTurns {
				t.Fatalf("OpenAI Responses preset = %+v err=%v", compat, err)
			}
		}
	}
	if !foundOpenAI {
		t.Fatal("missing OpenAI preset")
	}

	// All 3 protocols resize images before wire send and classify 413 as non-retryable ModelRequestTooLargeReason.
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2000, 1500)))
	p := filepath.Join(t.TempDir(), "original.png")
	_ = os.WriteFile(p, buf.Bytes(), 0o600)
	att := agentschema.Attachment{Name: "reference.png", Path: p, MediaType: "image/png", SHA256: fmt.Sprintf("%x", sha256.Sum256(buf.Bytes()))}
	for _, proto := range []providers.ProtocolID{providers.ProtocolAnthropicMessages, providers.ProtocolOpenAIResponses, providers.ProtocolOpenAIChatCompletions} {
		t.Run(string(proto), func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: testkit.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				raw, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				var body any
				_ = json.Unmarshal(raw, &body)
				images := 0
				var visit func(any)
				visit = func(v any) {
					switch x := v.(type) {
					case map[string]any:
						for k, val := range x {
							if s, ok := val.(string); ok && (strings.HasPrefix(s, "data:image/") || k == "data" && x["type"] == "base64") {
								if strings.HasPrefix(s, "data:") {
									_, s, _ = strings.Cut(s, ",")
								}
								data, _ := base64.StdEncoding.DecodeString(s)
								if d, _, err := image.DecodeConfig(bytes.NewReader(data)); err != nil || d.Width >= 2000 || d.Height >= 1500 {
									t.Fatalf("unprepared image: %+v %v", d, err)
								}
								images++
							} else {
								visit(val)
							}
						}
					case []any:
						for _, item := range x {
							visit(item)
						}
					}
				}
				visit(body)
				if images != 2 {
					t.Fatalf("images=%d want 2", images)
				}
				return &http.Response{StatusCode: 413, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"request_too_large","message":"request too large"}}`)), Request: r}, nil
			})}
			m := testkit.Must(reg.NewChatModel(t.Context(), providers.ModelConfig{Provider: providers.ProviderOpenAICompatible, Protocol: proto, Model: "claude-sonnet-4-6", BaseURL: "https://gateway.example/v1", APIKey: "test", HTTPClient: client}))(t)
			msgs := []*agentschema.Message{agentschema.UserMessageWithAttachments("inspect", []agentschema.Attachment{att}), agentschema.UserMessageWithAttachments("compare", []agentschema.Attachment{att})}
			for _, streaming := range []bool{false, true} {
				var err error
				if streaming {
					if sr, sErr := m.Stream(t.Context(), msgs); sErr != nil {
						err = sErr
					} else {
						_, err = sr.Recv()
						sr.Close()
					}
				} else {
					_, err = m.Generate(t.Context(), msgs)
				}
				var apiErr *providers.APIError
				if !errors.As(err, &apiErr) || apiErr.ModelErrorReason() != agentschema.ModelRequestTooLargeReason || apiErr.Retryable() {
					t.Fatalf("wrong classification: %v", err)
				}
			}
			if calls != 2 {
				t.Fatalf("unexpected retries: %d", calls)
			}
		})
	}
}

func TestGeminiToolLoopPreservesSignaturesAcrossReopen(t *testing.T) {
	for _, protocol := range []providers.ProtocolID{providers.ProtocolOpenAIChatCompletions, providers.ProtocolGoogleGenerativeAI} {
		for _, suspend := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/suspend=%t", protocol, suspend), func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				paused := make(chan struct{})
				var pauseNext atomic.Bool
				pauseNext.Store(suspend)
				srv := testkit.NewProtocolServer(t, func(_ int, w http.ResponseWriter, r *http.Request, req testkit.CapturedRequest) {
					var calls, results int
					checkSig := func(id string, extra any) bool {
						calls++
						var want any
						if id != "parallel" {
							want = map[string]any{"google": map[string]any{"thought_signature": "signature-" + id}}
						}
						if !reflect.DeepEqual(extra, want) {
							t.Errorf("call %s signature=%#v want %#v", id, extra, want)
							testkit.WriteJSON(w, http.StatusBadRequest, `{"error":{"message":"Function call is missing a thought_signature"}}`)
							return false
						}
						return true
					}
					if protocol == providers.ProtocolGoogleGenerativeAI {
						if req.Path != "/v1beta/models/gemini-3.1-pro-preview:streamGenerateContent" {
							t.Errorf("native path = %s", req.Path)
						}
						var native struct{ Contents []*genai.Content }
						_ = json.Unmarshal(req.Body, &native)
						for _, c := range native.Contents {
							for _, p := range c.Parts {
								if p.FunctionCall != nil {
									var extra any
									if len(p.ThoughtSignature) > 0 {
										extra = map[string]any{"google": map[string]any{"thought_signature": string(p.ThoughtSignature)}}
									}
									if !checkSig(p.FunctionCall.ID, extra) {
										return
									}
								}
								if p.FunctionResponse != nil {
									results++
								}
							}
						}
					} else {
						var body struct {
							Messages []struct {
								Role      string
								ToolCalls []struct {
									ID           string
									ExtraContent map[string]any `json:"extra_content"`
								} `json:"tool_calls"`
							}
						}
						_ = json.Unmarshal(req.Body, &body)
						for _, m := range body.Messages {
							if m.Role == "tool" {
								results++
							}
							for _, c := range m.ToolCalls {
								var extra any
								if c.ExtraContent != nil {
									extra = c.ExtraContent
								}
								if !checkSig(c.ID, extra) {
									return
								}
							}
						}
					}
					if calls != results {
						t.Errorf("unpaired history: %d calls, %d results", calls, results)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if calls == 2 && pauseNext.CompareAndSwap(true, false) {
						close(paused)
						<-r.Context().Done()
						return
					}
					if calls == 3 {
						if protocol == providers.ProtocolGoogleGenerativeAI {
							testkit.WriteSSEData(w, `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Verified all values."}]},"finishReason":"STOP"}]}`)
						} else {
							testkit.WriteSSEData(w, `{"choices":[{"index":0,"delta":{"content":"Verified all values."},"finish_reason":"stop"}]}`, `[DONE]`)
						}
						return
					}
					ids := []string{"first", "parallel"}
					if calls == 2 {
						ids = []string{"next"}
					}
					if protocol == providers.ProtocolGoogleGenerativeAI {
						var parts []*genai.Part
						for _, id := range ids {
							p := &genai.Part{FunctionCall: &genai.FunctionCall{ID: id, Name: "lookup", Args: map[string]any{}}}
							if id != "parallel" {
								p.ThoughtSignature = []byte("signature-" + id)
							}
							parts = append(parts, p)
						}
						testkit.WriteSSEData(w, testkit.MustJSON(&genai.GenerateContentResponse{Candidates: []*genai.Candidate{{Content: &genai.Content{Role: "model", Parts: parts}, FinishReason: genai.FinishReasonStop}}}))
						return
					}
					var tcs, sigs []any
					for i, id := range ids {
						tcs = append(tcs, map[string]any{"index": i, "id": id, "type": "function", "function": map[string]any{"name": "lookup", "arguments": `{}`}})
						if id != "parallel" {
							sigs = append(sigs, map[string]any{"index": i, "extra_content": map[string]any{"google": map[string]any{"thought_signature": "signature-" + id}}})
						}
					}
					testkit.WriteSSEData(w,
						testkit.MustJSON(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": tcs}}}}),
						testkit.MustJSON(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": sigs}}}}),
						`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, `[DONE]`,
					)
				})
				var executions atomic.Int32
				tools := testkit.Must(agenttool.StaticTools(testkit.ReadOnlyTool("lookup", func(context.Context, string) (string, error) {
					executions.Add(1)
					return "42", nil
				})))(t)
				cfg := providers.ModelConfig{Provider: providers.ProviderGoogle, Protocol: protocol, APIKey: "test-key", Model: "gemini-3.1-pro-preview", BaseURL: srv.URL(), HTTPClient: srv.Server.Client()}
				def := agent.Definition{Name: "gemini", Model: Model(cfg), Tools: tools, Permission: permission.FullAccess()}
				store := agentsession.Memory()
				owner := testkit.Must(agent.New(ctx, def, agent.WithSessionStore(store)))(t)
				defer func() { _ = owner.Close(context.Background()) }()
				conv := testkit.Must(owner.Session(ctx, agentsession.Named("signed-tool-turn")))(t)
				run := testkit.Must(conv.Run(ctx, agent.Text("Look up both values, then verify them.")))(t)
				if suspend {
					select {
					case <-paused:
					case <-ctx.Done():
						t.Fatal("did not reach continuation request")
					}
					_ = testkit.Must(conv.SuspendAndClose(ctx, agent.SuspendRequest{RunID: run.ID(), IdempotencyKey: "pause"}))(t)
					_ = owner.Close(ctx)
					def.Model = Model(cfg)
					owner = testkit.Must(agent.New(ctx, def, agent.WithSessionStore(store)))(t)
					conv = testkit.Must(owner.Session(ctx, agentsession.Named("signed-tool-turn")))(t)
					run = testkit.Must(conv.ResumeRun(ctx, agent.ResumeRequest{RunID: run.ID(), IdempotencyKey: "resume"}))(t)
				}
				res, err := run.Wait(ctx)
				if err != nil || res.Status != agentschema.ResultCompleted || executions.Load() != 3 {
					t.Fatalf("result=%+v err=%v executions=%d", res, err, executions.Load())
				}
			})
		}
	}
}
