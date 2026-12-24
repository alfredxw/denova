package modelio

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"denova/config"
	"denova/internal/agents/attachment"

	agentmodel "github.com/alfredxw/denova/agent/model"
	"github.com/alfredxw/denova/agent/model/providers"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestClassifyModelErrorAndRetryCancellation(t *testing.T) {
	for _, tc := range []struct {
		status    int
		class     ModelErrorClass
		retryable bool
	}{
		{http.StatusRequestTimeout, ModelErrorTimeout, true},
		{http.StatusConflict, ModelErrorConflict, true},
		{http.StatusTooManyRequests, ModelErrorRateLimited, true},
		{http.StatusBadGateway, ModelErrorUnavailable, true},
		{http.StatusUnauthorized, ModelErrorAuthentication, false},
		{http.StatusBadRequest, ModelErrorInvalidRequest, false},
	} {
		c := ClassifyModelError(fmt.Errorf("call: %w", &providers.APIError{StatusCode: tc.status}))
		if c.Class != tc.class || c.Retryable != tc.retryable || c.StatusCode != tc.status {
			t.Fatalf("status=%d got=%+v", tc.status, c)
		}
	}
	if c := ClassifyModelError(fmt.Errorf("stream: %w", context.Canceled)); c.Class != ModelErrorCancelled || c.Retryable {
		t.Fatalf("cancel=%+v", c)
	}
	if c := ClassifyModelError(errors.New("qpm limit reached")); c.Class != ModelErrorRateLimited || !c.Retryable {
		t.Fatalf("qpm=%+v", c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if IsRetryable(ctx, &providers.APIError{StatusCode: http.StatusTooManyRequests}) {
		t.Fatal("cancelled run must not retry")
	}
}

func TestConfigFromResolvedAndLoggableURL(t *testing.T) {
	maxTokens := 16384
	mapping := &providers.SessionKeyMapping{Location: providers.SessionKeyLocationHeader, Name: "X-Session-Id"}
	mc, err := ConfigFromResolved(config.ResolvedModelSettings{
		BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai/", Model: "gemini-3.5-flash",
		ThinkingLevel: "xhigh", SessionKeyMapping: mapping, MaxTokens: &maxTokens,
	})
	if err != nil || mc.ThinkingLevel != providers.ThinkingLevelXHigh || mc.SessionKeyMapping != mapping || mc.MaxOutputTokens == nil || *mc.MaxOutputTokens != maxTokens {
		t.Fatalf("mc=%+v err=%v", mc, err)
	}
	if mc, err := ConfigFromResolved(config.ResolvedModelSettings{ThinkingLevel: "off"}); err != nil || mc.ThinkingLevel != providers.ThinkingLevelOff {
		t.Fatalf("off mc=%+v err=%v", mc, err)
	}
	if _, err := ConfigFromResolved(config.ResolvedModelSettings{ProtocolOptions: map[string]any{"bad": func() {}}}); err == nil || !strings.Contains(err.Error(), "convert model protocol options") {
		t.Fatalf("err=%v", err)
	}
	if got := loggableModelBaseURL("https://user:pass@api.example.test/v1?api_key=s#f"); got != "https://api.example.test/v1" {
		t.Fatalf("url=%q", got)
	}
	if got := loggableModelBaseURL("not a URL?api_key=s"); got != "<invalid>" {
		t.Fatalf("invalid url=%q", got)
	}
}

func TestValidateInputVisualTokensAndHardLimits(t *testing.T) {
	var encoded bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&encoded, image.NewNRGBA(image.Rect(0, 0, 768, 768))); err != nil {
		t.Fatal(err)
	}
	files, err := attachment.Materialize(t.TempDir(), attachment.SessionScope("images"), "input", []attachment.Upload{{
		Name: "reference.png", MediaType: "image/png", DataURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes()),
	}})
	if err != nil {
		t.Fatal(err)
	}
	model := providers.ModelConfig{Provider: providers.ProviderAnthropic, Model: "claude-sonnet-4-6"}
	msgs := []*agentschema.Message{agentschema.UserMessageWithAttachments("Inspect this reference.", files)}
	for _, kind := range []string{config.AgentKindIDE, config.AgentKindInteractiveStory} {
		if err := ValidateInput(kind, model, msgs, nil, 4<<20, 400000); err != nil {
			t.Fatalf("%s single image: %v", kind, err)
		}
		size, err := model.InputEstimator().Estimate(msgs, nil)
		if err != nil || size.Tokens-agentmodel.EstimateRequestTextTokens(msgs, nil) != 784 {
			t.Fatalf("%s visual budget=%+v err=%v", kind, size, err)
		}
		if err := ValidateInput(kind, model, []*agentschema.Message{msgs[0], msgs[0]}, nil, 4<<20, 400000); err != nil {
			t.Fatalf("%s two images: %v", kind, err)
		}
		var limit *ProviderInputLimitError
		if err := ValidateInput(kind, model, msgs, nil, 4<<20, 500); !errors.As(err, &limit) || limit.Tokens <= limit.MaxTokens || limit.Bytes >= limit.MaxBytes {
			t.Fatalf("%s visual limit err=%v", kind, err)
		}
	}

	disabled, maxBytes := false, 32*1024
	cfg := &config.Config{AgentContexts: config.AgentContextSettings{IDE: config.AgentContextOverride{CompactionEnabled: &disabled, MaxProviderInputBytes: &maxBytes}}}
	var limit *ProviderInputLimitError
	if err := ValidateConfiguredInput(cfg, config.AgentKindIDE, []*agentschema.Message{agentschema.SystemMessage("s"), agentschema.UserMessage(strings.Repeat("历史正文。", maxBytes))}, nil); !errors.As(err, &limit) || limit.AgentKind != config.AgentKindIDE || limit.Bytes <= maxBytes || limit.MaxBytes != maxBytes {
		t.Fatalf("hard limit err=%v", err)
	}
}
