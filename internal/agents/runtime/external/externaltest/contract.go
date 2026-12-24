// Package externaltest provides a shared contract test suite and helpers for
// external CLI runtime adapters and loopback MCP bridges.
package externaltest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"denova/config"
	agentchat "denova/internal/agents/chat"
	agentrun "denova/internal/agents/run"
	"denova/internal/agents/runtime/external"

	agentschema "github.com/alfredxw/denova/agent/schema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const AskAllowJSON = `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"approval","selected_options":[{"id":"allow","label":"Allow"}]}]}`

func AskAnswerJSON(val string) string {
	return `{"schema":"ask.result.v1","id":"ask-1","status":"answered","answers":[{"question_id":"question_0","custom_input":"` + val + `"}]}`
}

func Must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func MustV[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func StdTools(names ...string) []external.Tool {
	if len(names) == 0 {
		names = []string{"ask", "write_note"}
	}
	out := make([]external.Tool, len(names))
	for i, name := range names {
		out[i] = external.Tool{Name: name, Description: name, Schema: json.RawMessage(`{"type":"object"}`)}
	}
	return out
}

func OneShotSteer(ctx context.Context, msg string, onInterrupt func()) (context.Context, *bool) {
	changed := make(chan struct{}, 1)
	changed <- struct{}{}
	sent, delivered := false, false
	return external.WithSteering(ctx, &external.Steering{
		Changed: changed,
		Next: func(context.Context) (external.Guidance, bool, error) {
			if sent {
				return external.Guidance{}, false, nil
			}
			sent = true
			return external.Guidance{Request: agentchat.ChatRequest{CommandID: "g1", Message: msg}, Count: 1}, true, nil
		},
		Delivered: func(external.Guidance) { delivered = true },
		Interrupt: onInterrupt,
	}), &delivered
}

// SubprocessArgs returns the CLI arguments after "--" inside a fake CLI test helper.
func SubprocessArgs() []string {
	for i, a := range os.Args[1:] {
		if a == "--" {
			return os.Args[i+2:]
		}
	}
	return os.Args[1:]
}

// FlagValue returns the value immediately following flag in args.
func FlagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// TestPNG encodes a deterministic w x h PNG image.
func TestPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8((x * 13) % 251), G: uint8((y * 17) % 251), B: uint8(((x + y) * 7) % 251), A: 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func WriteImage(t testing.TB, dir, name string, w, h int) agentschema.Attachment {
	t.Helper()
	data := TestPNG(w, h)
	path := filepath.Join(dir, name)
	Must(t, os.WriteFile(path, data, 0o600))
	sum := sha256.Sum256(data)
	return agentschema.Attachment{ID: "att-" + name, Name: name, Path: "attachments/" + name, RuntimePath: path, MediaType: "image/png", Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
}

type RecordingHost struct {
	mu      sync.Mutex
	Events  []agentrun.Event
	Calls   []external.ToolCall
	OnChunk func(string)
	OnCall  func(context.Context, external.ToolCall) (external.ToolResult, error)
	OnSteer func(context.Context, external.Guidance) (external.PreparedSteer, error)
}

func (h *RecordingHost) Emit(event agentrun.Event) error {
	h.mu.Lock()
	h.Events = append(h.Events, event)
	onChunk := h.OnChunk
	h.mu.Unlock()
	if onChunk != nil && event.Type == "chunk" {
		onChunk(event.DataString("content"))
	}
	return nil
}

func (h *RecordingHost) CallTool(ctx context.Context, call external.ToolCall) (external.ToolResult, error) {
	h.mu.Lock()
	h.Calls = append(h.Calls, call)
	onCall := h.OnCall
	h.mu.Unlock()
	if onCall != nil {
		return onCall(ctx, call)
	}
	return external.ToolResult{Text: "ok:" + call.Name, Success: true}, nil
}

func (h *RecordingHost) PrepareSteer(ctx context.Context, g external.Guidance) (external.PreparedSteer, error) {
	if h.OnSteer != nil {
		return h.OnSteer(ctx, g)
	}
	return external.PreparedSteer{Input: external.Input{Text: g.Request.Message}, Commit: func(context.Context) error { return nil }}, nil
}

func (h *RecordingHost) Chunks() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var sb strings.Builder
	for _, e := range h.Events {
		if e.Type == "chunk" {
			sb.WriteString(e.DataString("content"))
		}
	}
	return sb.String()
}

type bearerRT struct{ token string }

func (rt bearerRT) RoundTrip(req *http.Request) (*http.Response, error) {
	c := req.Clone(req.Context())
	c.Header.Set("Authorization", "Bearer "+rt.token)
	return http.DefaultTransport.RoundTrip(c)
}

func CallMCPTool(ctx context.Context, url, token, toolName string, args map[string]any, meta mcp.Meta) (*mcp.CallToolResult, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "externaltest", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: &http.Client{Transport: bearerRT{token: token}}}, nil)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	return session.CallTool(ctx, &mcp.CallToolParams{Name: toolName, Arguments: args, Meta: meta})
}

type Contract struct {
	NewClient                           func(t *testing.T) external.Connection
	Selection                           config.RuntimeSelection
	SkipCheck, SkipMissing              bool
	ToolName, ExpectChunk, ResumeExpect string
}

func RunAdapterContract(t *testing.T, c Contract) {
	t.Helper()
	toolName := c.ToolName
	if toolName == "" {
		toolName = "write_note"
	}
	sampleTools := []external.Tool{
		{Name: "ask", Description: "Ask user", Schema: json.RawMessage(`{"type":"object"}`)},
		{Name: toolName, Description: "Write note", Schema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`)},
	}
	t.Run("CheckModelsAndClose", func(t *testing.T) {
		client := c.NewClient(t)
		if !c.SkipCheck {
			if st, err := client.Check(t.Context()); err != nil || st.Status != "ready" {
				t.Fatalf("Check() = %+v, %v", st, err)
			}
			if m, err := client.Models(t.Context()); err != nil || len(m.Items) == 0 || m.DefaultID == "" {
				t.Fatalf("Models() = %+v, %v", m, err)
			}
		}
		Must(t, client.Close())
		if st := client.Status(); st.Status != "unavailable" || st.ReasonKey != "agentRuntime.connectionLost" {
			t.Fatalf("Status after Close = %+v", st)
		}
	})
	t.Run("StreamToolResumeAndMedia", func(t *testing.T) {
		client := c.NewClient(t)
		defer client.Close()
		dir := t.TempDir()
		host := &RecordingHost{}
		res, err := client.Run(t.Context(), external.Input{
			Selection: c.Selection, Instructions: "Use host tools.", Directory: dir, Text: "Run tool and answer",
			Attachments: []agentschema.Attachment{WriteImage(t, dir, "req.png", 12, 12)},
			History:     []external.Message{{Role: "user", Text: "earlier", Attachments: []agentschema.Attachment{WriteImage(t, dir, "hist.png", 10, 10)}}},
			Tools:       sampleTools,
		}, host)
		if err != nil || !res.Settled || res.SessionID == "" || res.Text == "" {
			t.Fatalf("Run() = %+v, %v", res, err)
		}
		if c.ExpectChunk != "" && !strings.Contains(host.Chunks(), c.ExpectChunk) {
			t.Fatalf("chunks = %q, want %q", host.Chunks(), c.ExpectChunk)
		}
		if len(host.Calls) == 0 || host.Calls[0].Name != toolName {
			t.Fatalf("host.Calls = %+v; want %s", host.Calls, toolName)
		}
		res2, err := client.Run(t.Context(), external.Input{
			Selection: c.Selection, Instructions: "Use host tools.", Directory: dir,
			SessionID: res.SessionID, CumulativeUsage: res.CumulativeUsage, Text: "Continue", Tools: sampleTools,
		}, &RecordingHost{})
		if err != nil || !res2.Settled || res2.SessionID != res.SessionID {
			t.Fatalf("resumed Run() = %+v, %v", res2, err)
		}
		if c.ResumeExpect != "" && !strings.Contains(res2.Text, c.ResumeExpect) {
			t.Fatalf("resumed text = %q; want %q", res2.Text, c.ResumeExpect)
		}
		if !c.SkipMissing {
			if _, err := client.Run(t.Context(), external.Input{Selection: c.Selection, Directory: dir, SessionID: "missing-session", Text: "Resume", Tools: sampleTools}, &RecordingHost{}); !errors.Is(err, external.ErrSessionUnavailable) {
				t.Fatalf("missing session err = %v; want ErrSessionUnavailable", err)
			}
		}
	})
	t.Run("RejectsInvalidSelection", func(t *testing.T) {
		client := c.NewClient(t)
		defer client.Close()
		if _, err := client.Run(t.Context(), external.Input{Selection: config.RuntimeSelection{Kind: config.RuntimeNative}}, &RecordingHost{}); err == nil {
			t.Fatal("expected error for wrong runtime kind")
		}
		if _, err := client.Run(t.Context(), external.Input{Selection: c.Selection}, nil); err == nil {
			t.Fatal("expected error for nil host")
		}
	})
}
