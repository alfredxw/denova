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
		if l, ok := LookupModelLimits(ProviderDeepSeek, m); !ok || l.MaxOutputTokens != 384*1024 {
			t.Fatalf("deepseek limits %s = %+v,%v", m, l, ok)
		}
	}
	for _, p := range []ProviderID{ProviderMiniMax, ProviderMiniMaxCN} {
		for _, m := range []string{"MiniMax-M2", "MiniMax-M2.7", "MiniMax-M2.7-highspeed"} {
			if l, ok := LookupModelLimits(p, m); !ok || l.MaxOutputTokens != 128*1024 {
				t.Fatalf("minimax limits %s/%s = %+v,%v", p, m, l, ok)
			}
		}
	}
	for _, m := range []string{"claude-fable-5", "claude-opus-5", "claude-sonnet-5", "claude-opus-4-8", "claude-sonnet-4-6"} {
		if l, ok := LookupModelLimits(ProviderAnthropic, m); !ok || l.MaxOutputTokens != 128*1024 {
			t.Fatalf("claude 128k %s = %+v,%v", m, l, ok)
		}
	}
	for _, tc := range []struct {
		p ProviderID
		m string
	}{
		{ProviderAnthropic, "claude-haiku-4-5"}, {ProviderAnthropic, "claude-sonnet-4-5"}, {ProviderAnthropic, "claude-opus-4-5"},
		{ProviderDeepSeek, "future-model"}, {ProviderOpenAICompatible, "deepseek-v4-pro"}, {ProviderOpenAI, "gpt-5"}, {ProviderMiniMax, "MiniMax-Text-01"},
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
