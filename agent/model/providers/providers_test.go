package providers

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/alfredxw/denova/agent/internal/testkit"
	agentschema "github.com/alfredxw/denova/agent/schema"
)

func TestContinuationIdentityLimitsAndThinking(t *testing.T) {
	// Continuation round-trip, routing isolation, and malformed payload guard.
	cfg := ModelConfig{Provider: ProviderOpenAI, Protocol: ProtocolOpenAIResponses, Model: "gpt-5", BaseURL: "https://api.openai.com/v1"}
	want := []any{map[string]any{"type": "reasoning", "encrypted_content": "encrypted"}}
	cont := testkit.Must(NewContinuation(cfg, want))(t)
	selected := ContinuationExtra(map[string]any{"openai-request-id": "telemetry", ExtraKeyContinuation: cont})
	var got []any
	if matched, err := DecodeContinuation(selected, cfg, &got); err != nil || !matched || len(selected) != 1 || !reflect.DeepEqual(got, want) {
		t.Fatalf("continuation decode failed: matched=%v err=%v got=%#v", matched, err, got)
	}
	diffModel := cfg
	diffModel.Model = "gpt-5-mini"
	if matched, err := DecodeContinuation(selected, diffModel, &got); err != nil || matched {
		t.Fatalf("cross-model matched=%v err=%v", matched, err)
	}
	cont.Version++
	selected[ExtraKeyContinuation] = cont
	if matched, err := DecodeContinuation(selected, diffModel, &got); err != nil || matched {
		t.Fatalf("cross-model future version matched=%v err=%v", matched, err)
	}
	bareCfg := ModelConfig{Provider: ProviderOpenAI, Protocol: ProtocolOpenAIResponses, Model: "gpt-5"}
	badExtra := map[string]any{ExtraKeyContinuation: map[string]any{"version": continuationVersion, "provider": string(bareCfg.Provider), "protocol": string(bareCfg.Protocol), "model": bareCfg.Model, "payload": "not-list"}}
	if matched, err := DecodeContinuation(badExtra, bareCfg, &got); !matched || err == nil {
		t.Fatalf("malformed matching payload did not fail: matched=%v err=%v", matched, err)
	}

	// ModelIdentity excludes credentials and reflects behavior changes.
	id1, err := ModelIdentity(ModelConfig{Provider: ProviderOpenAI, Protocol: ProtocolOpenAIResponses, Model: "gpt-test", BaseURL: "https://alice:secret@example.com/v1?token=1#a", APIKey: "first-key", Headers: map[string]string{"Authorization": "Bearer first", "X-API-Key": "first", "OpenAI-Beta": "responses=v1"}})
	id2, err2 := ModelIdentity(ModelConfig{Provider: ProviderOpenAI, Protocol: ProtocolOpenAIResponses, Model: "gpt-test", BaseURL: "https://bob:other@example.com/v1?token=2#b", APIKey: "second-key", Headers: map[string]string{"Authorization": "Bearer second", "X-API-Key": "second", "OpenAI-Beta": "responses=v1"}})
	id3, _ := ModelIdentity(ModelConfig{Provider: ProviderOpenAI, Protocol: ProtocolOpenAIResponses, Model: "gpt-test", BaseURL: "https://example.com/v1", Headers: map[string]string{"OpenAI-Beta": "responses=v2"}})
	if err != nil || err2 != nil || id1 != id2 || id1 == id3 || strings.Contains(id1.ConfigHash, "secret") || strings.Contains(id1.ConfigHash, "first-key") {
		t.Fatalf("identity mismatch: id1=%+v id2=%+v id3=%+v", id1, id2, id3)
	}

	// Thinking levels and minimal normalization.
	if !slices.Equal(ThinkingLevels(), []ThinkingLevel{ThinkingLevelDefault, ThinkingLevelOff, ThinkingLevelLow, ThinkingLevelMedium, ThinkingLevelHigh, ThinkingLevelXHigh, ThinkingLevelMax}) {
		t.Fatalf("thinking levels = %v", ThinkingLevels())
	}
	if NormalizeThinkingLevel("minimal") != ThinkingLevelLow {
		t.Fatal("minimal did not normalize to low")
	}
	if lvl, err := ParseThinkingLevel("minimal"); err != nil || lvl != ThinkingLevelLow {
		t.Fatalf("ParseThinkingLevel(minimal) = %q, %v", lvl, err)
	}

	// Model limits lookup.
	for _, m := range []string{"deepseek-v4-flash", "deepseek-v4-pro", "deepseek-chat", "deepseek-reasoner"} {
		if l, ok := LookupModelLimits(ProviderDeepSeek, m); !ok || l.ContextWindowTokens != 1_048_576 || l.MaxOutputTokens != 393_216 {
			t.Fatalf("deepseek limits %s = %+v,%v", m, l, ok)
		}
	}
	for _, p := range []ProviderID{ProviderMiniMax, ProviderMiniMaxCN} {
		for _, m := range []string{"MiniMax-M2", "MiniMax-M2.7", "MiniMax-M2.7-highspeed"} {
			if l, ok := LookupModelLimits(p, m); !ok || l.ContextWindowTokens != 204_800 || l.MaxOutputTokens != 131_072 {
				t.Fatalf("minimax limits %s/%s = %+v,%v", p, m, l, ok)
			}
		}
	}
	for _, m := range []string{"claude-fable-5", "claude-opus-5", "claude-sonnet-5", "claude-opus-4-8", "claude-sonnet-4-6"} {
		if l, ok := LookupModelLimits(ProviderAnthropic, m); !ok || l.ContextWindowTokens != 1_000_000 || l.MaxOutputTokens != 128_000 {
			t.Fatalf("claude 128k %s = %+v,%v", m, l, ok)
		}
	}
	for _, m := range []string{"claude-haiku-4-5", "claude-sonnet-4-5", "claude-opus-4-5"} {
		if l, ok := LookupModelLimits(ProviderAnthropic, m); !ok || l.ContextWindowTokens != 200_000 || l.MaxOutputTokens != 64_000 {
			t.Fatalf("claude 64k %s = %+v,%v", m, l, ok)
		}
	}
	for _, tc := range []struct {
		p ProviderID
		m string
	}{
		{ProviderDeepSeek, "future-model"}, {ProviderOpenAICompatible, "deepseek-v40"}, {ProviderOpenAI, "gpt-50"}, {ProviderMiniMax, "MiniMax-Text-01"},
	} {
		if l, ok := LookupModelLimits(tc.p, tc.m); ok {
			t.Fatalf("unexpected limits for %s/%s: %+v", tc.p, tc.m, l)
		}
	}
}

func TestStreamAPIErrorClassification(t *testing.T) {
	cause := errors.New("received error while streaming: upstream broke")
	for _, tc := range []struct {
		payload, code, kind, msg string
		status                   int
		retry                    bool
	}{
		{`{"error":{"code":"internal_server_error","message":"local error: tls: bad record MAC","param":null,"type":"server_error"}}`, "internal_server_error", "server_error", "local error: tls: bad record MAC", 0, true},
		{`{"error":{"code":"invalid_request_error","message":"bad tool schema","type":"invalid_request_error"}}`, "invalid_request_error", "invalid_request_error", "bad tool schema", 0, false},
		{`{"error":{"code":503,"message":"unavailable"}}`, "", "", "unavailable", 503, true},
		{`{"error":{"message":"upstream closed"}}`, "", streamErrorKind, "upstream closed", 0, true},
		{`upstream closed`, "", streamErrorKind, cause.Error(), 0, true},
	} {
		got := NewStreamAPIError(cause, []byte(tc.payload))
		if got.Code != tc.code || got.Kind != tc.kind || got.StatusCode != tc.status || got.Message != tc.msg || got.Retryable() != tc.retry || !errors.Is(got, cause) {
			t.Fatalf("payload=%s got=%+v retry=%v", tc.payload, got, got.Retryable())
		}
	}
}

func TestImageTokensAndPrepareImage(t *testing.T) {
	for _, tc := range []struct {
		model        string
		w, h, tokens int
	}{
		{"claude-sonnet-4-6", 768, 768, 784}, {"claude-sonnet-4-6", 1000, 1000, 1296}, {"claude-sonnet-4-6", 2000, 1500, 1564},
		{"claude-sonnet-4-6", 3840, 2160, 1560}, {"claude-opus-4-7", 3840, 2160, 4784}, {"claude-opus-5", 2000, 1500, 3888},
		{"proxy/claude-opus-4-7", 3840, 2160, 4784}, {"gpt-4o", 768, 768, 765}, {"gpt-4o", 31, 47, 255},
		{"gpt-4o-2024-08-06", 2048, 4096, 1105}, {"gpt-4o-mini", 768, 768, 25501}, {"gpt-5.1", 768, 768, 630},
		{"gpt-5.4", 1024, 1024, 1229}, {"gpt-5.4-mini", 2048, 2048, 3000}, {"gpt-5.5", 2048, 2048, 4916},
		{"gpt-5.6-terra", 3840, 2160, 9792}, {"gpt-6-astra", 3840, 2160, 9792}, {"gpt-4.1-mini", 1024, 1024, 1659},
	} {
		est := (ModelConfig{Provider: ProviderOpenAICompatible, Model: tc.model}).InputEstimator()
		if est.ImageTokens == nil || est.ImageTokens(tc.w, tc.h) != tc.tokens || est.ImageTokens(tc.h, tc.w) != tc.tokens {
			t.Fatalf("%s %dx%d: got %d want %d", tc.model, tc.w, tc.h, est.ImageTokens(tc.w, tc.h), tc.tokens)
		}
	}

	makeAtt := func(data []byte, mediaType string) agentschema.Attachment {
		p := filepath.Join(t.TempDir(), "original")
		_ = os.WriteFile(p, data, 0o600)
		return agentschema.Attachment{Name: "reference", RuntimePath: p, MediaType: mediaType, Size: 1, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	}

	// Visual policy resize vs passthrough, preserving original file.
	var bigPNG bytes.Buffer
	pic := image.NewNRGBA(image.Rect(0, 0, 2000, 1500))
	pic.Set(0, 0, color.NRGBA{R: 200, A: 255})
	_ = (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&bigPNG, pic)
	att := makeAtt(bigPNG.Bytes(), "image/png")
	for _, name := range []string{"claude-sonnet-4-6", "gpt-5.4", "gpt-6-astra", "unknown-model"} {
		cfg := ModelConfig{Model: name, BaseURL: "https://custom.example/v1"}
		prep := testkit.Must(cfg.PrepareImage(att, 2))(t)
		data, _ := base64.StdEncoding.DecodeString(prep.Base64)
		dims, _, err := image.DecodeConfig(bytes.NewReader(data))
		testkit.MustOK(t, err)
		if name == "unknown-model" || name == "gpt-6-astra" {
			if !bytes.Equal(bigPNG.Bytes(), data) {
				t.Fatalf("%s: unnecessary conversion", name)
			}
		} else if dims.Width >= 2000 || dims.Height >= 1500 || cfg.InputEstimator().ImageTokens(dims.Width, dims.Height) > cfg.InputEstimator().ImageTokens(2000, 1500) {
			t.Fatalf("%s: bad resize %+v", name, dims)
		}
	}

	// EXIF orientation 6 preserved when resizing JPEG.
	var jpg bytes.Buffer
	_ = jpeg.Encode(&jpg, image.NewGray(image.Rect(0, 0, 2000, 1000)), nil)
	exif := []byte{'E', 'x', 'i', 'f', 0, 0, 'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, 6, 0, 0, 0, 0, 0, 0, 0}
	oriented := append(append(append([]byte{}, jpg.Bytes()[:2]...), 0xff, 0xe1, 0, byte(len(exif)+2)), exif...)
	oriented = append(oriented, jpg.Bytes()[2:]...)
	prepJPG := testkit.Must((ModelConfig{Model: "claude-sonnet-4-6"}).PrepareImage(makeAtt(oriented, "image/jpeg"), 1))(t)
	jpgBytes, _ := base64.StdEncoding.DecodeString(prepJPG.Base64)
	if d, _, err := image.DecodeConfig(bytes.NewReader(jpgBytes)); err != nil || d.Height <= d.Width || d.Height >= 2000 {
		t.Fatalf("JPEG orientation lost: %+v %v", d, err)
	}

	// Reject changed digest, >64MP decompression bomb, excess image count, and oversized official bytes (gateway bypasses official limits).
	var tiny bytes.Buffer
	_ = png.Encode(&tiny, image.NewGray(image.Rect(0, 0, 1, 1)))
	claude := ModelConfig{Model: "claude-sonnet-4-6", Protocol: ProtocolAnthropicMessages}
	badHash := makeAtt(tiny.Bytes(), "image/png")
	badHash.SHA256 = "changed"
	if _, err := claude.PrepareImage(badHash, 1); err == nil {
		t.Fatal("changed digest accepted")
	}
	bomb := append([]byte{}, tiny.Bytes()...)
	binary.BigEndian.PutUint32(bomb[16:20], 8001)
	binary.BigEndian.PutUint32(bomb[20:24], 8001)
	binary.BigEndian.PutUint32(bomb[29:33], crc32.ChecksumIEEE(bomb[12:29]))
	if _, err := claude.PrepareImage(makeAtt(bomb, "image/png"), 1); err == nil {
		t.Fatal("oversized dimensions decoded")
	}
	okAtt := makeAtt(tiny.Bytes(), "image/png")
	if _, err := claude.PrepareImage(okAtt, 601); err == nil {
		t.Fatal("excess image count accepted")
	}
	hugeAtt := makeAtt(append(tiny.Bytes(), make([]byte, 8<<20)...), "image/png")
	var apiErr *APIError
	if _, err := claude.PrepareImage(hugeAtt, 1); !errors.As(err, &apiErr) || apiErr.ModelErrorReason() != agentschema.ModelImageInputRejectedReason {
		t.Fatalf("expected ModelImageInputRejectedReason, got %v", err)
	}
	claude.BaseURL = "https://custom.example/v1"
	if _, err := claude.PrepareImage(okAtt, 601); err != nil {
		t.Fatalf("gateway blocked count: %v", err)
	}
	if _, err := claude.PrepareImage(hugeAtt, 1); err != nil {
		t.Fatalf("gateway blocked bytes: %v", err)
	}

	// GIF first frame preserves logical canvas.
	pal := color.Palette{color.Transparent, color.RGBA{R: 255, A: 255}, color.RGBA{B: 255, A: 255}}
	f1 := image.NewPaletted(image.Rect(1, 0, 2, 1), pal)
	f1.SetColorIndex(1, 0, 1)
	f2 := image.NewPaletted(image.Rect(0, 0, 3, 2), pal)
	f2.SetColorIndex(1, 0, 2)
	var gifBuf bytes.Buffer
	_ = gif.EncodeAll(&gifBuf, &gif.GIF{Image: []*image.Paletted{f1, f2}, Delay: []int{1, 1}, Config: image.Config{ColorModel: pal, Width: 3, Height: 2}})
	prepGIF := testkit.Must((ModelConfig{}).PrepareImage(makeAtt(gifBuf.Bytes(), "image/gif"), 1))(t)
	gifRaw, _ := base64.StdEncoding.DecodeString(prepGIF.Base64)
	img, _, err := image.Decode(bytes.NewReader(gifRaw))
	if err != nil || img.Bounds() != image.Rect(0, 0, 3, 2) {
		t.Fatalf("wrong GIF canvas: %v", err)
	}
	if r, g, b, a := img.At(1, 0).RGBA(); r != 65535 || g != 0 || b != 0 || a != 65535 {
		t.Fatal("first GIF frame lost")
	}
	if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
		t.Fatal("GIF canvas stretched")
	}
}

func TestLookupModelLimitsMatchesCatalogEntriesByModelID(t *testing.T) {
	for _, test := range []struct {
		provider ProviderID
		model    string
		context  int
		maxOut   int
	}{
		{ProviderDeepSeek, "deepseek-v4-flash", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-v4-pro", 1_048_576, 393_216},
		{ProviderOpenAICompatible, "deepseek-v4-pro", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-flash", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-chat", 1_048_576, 393_216},
		{ProviderDeepSeek, "deepseek-reasoner", 1_048_576, 393_216},
		{ProviderOpenAI, "gpt-6.3-astra", 1_050_000, 128_000},
		{ProviderOpenAI, "GPT-5.6-Sol", 1_050_000, 128_000},
		{ProviderOpenAICompatible, "gpt-5.4", 1_050_000, 128_000},
		{ProviderOpenAICompatible, "gpt-5", 400_000, 128_000},
		{ProviderOpenAI, "gpt-4.1", 1_047_576, 32_768},
		{ProviderOpenAI, "gpt-4o-mini", 128_000, 16_384},
		{ProviderAnthropic, "claude-fable-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-opus-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-sonnet-5-20270101", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-haiku-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-mythos-5", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-opus-4-8", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-sonnet-4-6", 1_000_000, 128_000},
		{ProviderAnthropic, "claude-haiku-4-5", 200_000, 64_000},
		{ProviderAnthropic, "claude-sonnet-4-5", 200_000, 64_000},
		{ProviderAnthropic, "claude-opus-4-5", 200_000, 64_000},
		{ProviderGoogle, "gemini-4-carbon", 1_048_576, 1_048_576},
		{ProviderGoogle, "gemini-3.8-flash", 1_048_576, 65_536},
		{ProviderGoogle, "gemini-3.6-flash", 1_000_000, 65_536},
		{ProviderGoogle, "gemini-3.1-pro-preview", 1_048_576, 65_536},
		{ProviderGoogle, "gemini-2.5-pro", 1_048_576, 65_536},
		{ProviderOpenAICompatible, "qwen4-max", 1_000_000, 262_144},
		{ProviderOpenAICompatible, "qwen4-35b-a3b", 1_000_000, 262_144},
		{ProviderOpenAICompatible, "qwen3.8-max", 1_000_000, 131_072},
		{ProviderOpenAICompatible, "qwen3.7-plus", 1_000_000, 131_072},
		{ProviderOpenAICompatible, "kimi-k3.1-pro", 1_048_576, 1_048_576},
		{ProviderOpenAICompatible, "kimi-k3", 1_048_576, 1_048_576},
		{ProviderOpenAICompatible, "kimi-k2.5", 262_144, 32_768},
		{ProviderOpenAICompatible, "glm-5.4", 1_000_000, 131_072},
		{ProviderOpenAICompatible, "glm-5-turbo", 202_752, 131_072},
		{ProviderMiniMax, "MiniMax-M2.7-highspeed", 204_800, 131_072},
		{ProviderMiniMaxCN, "minimax-m4", 1_000_000, 262_144},
	} {
		t.Run(test.model, func(t *testing.T) {
			limits, ok := LookupModelLimits(test.provider, test.model)
			if !ok {
				t.Fatalf("limits for %s/%s were not found", test.provider, test.model)
			}
			if limits.ContextWindowTokens != test.context || limits.MaxOutputTokens != test.maxOut {
				t.Fatalf("limits for %s/%s = %+v, want context=%d max=%d", test.provider, test.model, limits, test.context, test.maxOut)
			}
		})
	}
}

func TestLookupModelLimitsPrefersLongestPrefix(t *testing.T) {
	for _, test := range []struct {
		model   string
		context int
		maxOut  int
	}{
		// gpt-5.4-mini must not inherit gpt-5.4's 1.05M context window.
		{model: "gpt-5.4-mini-2026", context: 400_000, maxOut: 128_000},
		// gpt-5-pro must not inherit gpt-5's 128K max output.
		{model: "gpt-5-pro", context: 400_000, maxOut: 272_000},
		// gpt-5.6 overrides the gpt-5 family prefix via the '.' separator.
		{model: "gpt-5.6", context: 1_050_000, maxOut: 128_000},
		// gemini-3.8-flash has 1M context while gemini-2.5 does not apply.
		{model: "gemini-3.8-flash-preview", context: 1_048_576, maxOut: 65_536},
		// gemini-3.6-flash must beat gemini-3's context window.
		{model: "gemini-3.6-flash", context: 1_000_000, maxOut: 65_536},
		// minimax-m2 family matching uses the '.' separator.
		{model: "MiniMax-M2.1", context: 204_800, maxOut: 131_072},
		// kimi-k3.1 must beat kimi-k3.
		{model: "kimi-k3.1", context: 1_048_576, maxOut: 1_048_576},
	} {
		t.Run(test.model, func(t *testing.T) {
			limits, ok := LookupModelLimits(ProviderOpenAICompatible, test.model)
			if !ok || limits.ContextWindowTokens != test.context || limits.MaxOutputTokens != test.maxOut {
				t.Fatalf("limits for %q = %+v, %t; want context=%d max=%d", test.model, limits, ok, test.context, test.maxOut)
			}
		})
	}
}

func TestKnownModelLimitsCatalogShapeAndOrder(t *testing.T) {
	catalog := KnownModelLimits()
	if len(catalog) == 0 {
		t.Fatal("official model limits catalog must not be empty")
	}
	seen := make(map[string]struct{}, len(catalog))
	for _, entry := range catalog {
		if entry.ID == "" || strings.TrimSpace(entry.ID) != entry.ID || strings.ToLower(entry.ID) != entry.ID {
			t.Fatalf("catalog entry id %q must be a trimmed lowercase prefix", entry.ID)
		}
		if entry.DisplayName == "" {
			t.Fatalf("catalog entry %q requires a display name", entry.ID)
		}
		if entry.ContextWindowTokens <= 0 || entry.MaxOutputTokens <= 0 {
			t.Fatalf("catalog entry %q requires positive limits: %+v", entry.ID, entry)
		}
		if _, duplicate := seen[entry.ID]; duplicate {
			t.Fatalf("duplicate catalog entry %q", entry.ID)
		}
		seen[entry.ID] = struct{}{}
		limits, ok := LookupModelLimits(ProviderOpenAICompatible, entry.ID)
		if !ok || limits.ContextWindowTokens != entry.ContextWindowTokens || limits.MaxOutputTokens != entry.MaxOutputTokens {
			t.Fatalf("lookup for catalog entry %q = %+v, %t; want %+v", entry.ID, limits, ok, entry)
		}
	}
	for index, earlier := range catalog {
		for _, later := range catalog[index+1:] {
			if matchesModelID(strings.ToLower(later.ID), strings.ToLower(earlier.ID)) {
				t.Fatalf("catalog order puts family prefix %q before more specific %q", earlier.ID, later.ID)
			}
		}
	}
	indexByID := make(map[string]int, len(catalog))
	for index, entry := range catalog {
		indexByID[entry.ID] = index
	}
	for _, pair := range [][2]string{
		{"gpt-6", "gpt-5.6"},
		{"gpt-5.4-mini", "gpt-5.4"},
		{"gpt-5-pro", "gpt-5"},
		{"claude-fable-5", "claude-opus-4-8"},
		{"gemini-4", "gemini-3.8-flash"},
		{"gemini-3.8-flash", "gemini-3.6-flash"},
		{"gemini-3.1-pro", "gemini-3"},
		{"qwen4-max", "qwen3.8-max"},
		{"kimi-k3.1", "kimi-k2.5"},
		{"glm-5.4", "glm-5.1"},
		{"minimax-m4", "minimax-m2"},
	} {
		if indexByID[pair[0]] >= indexByID[pair[1]] {
			t.Fatalf("catalog must order current/specific %q before %q", pair[0], pair[1])
		}
	}
	if catalog[0].ID != "deepseek-v4" {
		t.Fatalf("first catalog entry = %q, want current DeepSeek V4 family", catalog[0].ID)
	}

	// Results are detached from the package catalog.
	catalog[0].ContextWindowTokens = 1
	again := KnownModelLimits()
	if again[0].ContextWindowTokens == 1 {
		t.Fatal("KnownModelLimits must return a detached copy")
	}
}

func TestLookupModelLimitsLeavesUnknownAndCustomModelsUnconfigured(t *testing.T) {
	for _, test := range []struct {
		provider ProviderID
		model    string
	}{
		{provider: ProviderDeepSeek, model: "future-model"},
		{provider: ProviderOpenAICompatible, model: "deepseek-v40"},
		{provider: ProviderOpenAI, model: "gpt-50"},
		{provider: ProviderMiniMax, model: "MiniMax-Text-01"},
		{provider: ProviderOpenAICompatible, model: "custom-model"},
		{provider: ProviderAnthropic, model: ""},
	} {
		if limits, ok := LookupModelLimits(test.provider, test.model); ok {
			t.Fatalf("unexpected limits for %s/%s: %+v", test.provider, test.model, limits)
		}
	}
}
