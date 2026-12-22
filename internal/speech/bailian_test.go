package speech

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"denova/config"
)

var testMP3 = []byte("ID3\x04\x00\x00\x00\x00\x00\x00test-audio")

func bailianSettings(baseURL string) config.SpeechSettings {
	return config.SpeechSettings{
		Provider: config.SpeechProviderBailian,
		BaseURL:  baseURL,
		APIKey:   "test-secret-key",
		Model:    "qwen-audio-3.0-tts-plus",
		Voice:    "longanhuan_v3.6",
	}
}

func TestSynthesizeBailianRequestShapeAndInlineData(t *testing.T) {
	var gotPath, gotAuth, gotContentType string
	var gotBody map[string]json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		data, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(data, &gotBody); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"output": map[string]any{"audio": map[string]any{"data": base64.StdEncoding.EncodeToString(testMP3)}},
		})
	}))
	defer server.Close()

	settings := bailianSettings(server.URL)
	settings.Rate = 1.2
	settings.Volume = 55
	settings.Pitch = 1.1
	settings.Instruction = "cheerful"
	audio, err := Synthesize(context.Background(), settings, "你好。")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(audio, testMP3) {
		t.Fatalf("audio = %q", audio)
	}
	if gotPath != "/api/v1/services/audio/tts/SpeechSynthesizer" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer test-secret-key" || gotContentType != "application/json" {
		t.Fatalf("headers auth=%q content-type=%q", gotAuth, gotContentType)
	}
	if len(gotBody) != 2 || gotBody["model"] == nil || gotBody["input"] == nil {
		t.Fatalf("request top-level = %#v", gotBody)
	}
	var model string
	_ = json.Unmarshal(gotBody["model"], &model)
	if model != "qwen-audio-3.0-tts-plus" {
		t.Fatalf("model = %q", model)
	}
	var input struct {
		Text        string  `json:"text"`
		Voice       string  `json:"voice"`
		Format      string  `json:"format"`
		SampleRate  int     `json:"sample_rate"`
		Rate        float64 `json:"rate"`
		Volume      int     `json:"volume"`
		Pitch       float64 `json:"pitch"`
		Instruction string  `json:"instruction"`
	}
	if err := json.Unmarshal(gotBody["input"], &input); err != nil {
		t.Fatal(err)
	}
	if input.Text != "你好。" || input.Voice != "longanhuan_v3.6" || input.Format != "mp3" || input.SampleRate != 22050 ||
		input.Rate != 1.2 || input.Volume != 55 || input.Pitch != 1.1 || input.Instruction != "cheerful" {
		t.Fatalf("input = %#v", input)
	}
}

func TestSynthesizeBailianOmitsUnsetOptionalControls(t *testing.T) {
	var gotInput map[string]json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input map[string]json.RawMessage `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotInput = body.Input
		_, _ = io.WriteString(w, `{"output":{"audio":{"data":"`+base64.StdEncoding.EncodeToString(testMP3)+`"}}}`)
	}))
	defer server.Close()
	if _, err := Synthesize(context.Background(), bailianSettings(server.URL), "text"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"rate", "volume", "pitch", "instruction"} {
		if _, ok := gotInput[key]; ok {
			t.Fatalf("unset control %q was sent: %#v", key, gotInput)
		}
	}
	for _, key := range []string{"text", "voice", "format", "sample_rate"} {
		if _, ok := gotInput[key]; !ok {
			t.Fatalf("required input field %q missing: %#v", key, gotInput)
		}
	}
}

func TestSynthesizeBailianDownloadsResultURLWithoutCredentials(t *testing.T) {
	var downloadPath, downloadAuth string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/audio/tts/SpeechSynthesizer":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"audio": map[string]any{"url": server.URL + "/audio/result.mp3?Signature=query-secret"}},
			})
		case "/audio/result.mp3":
			downloadPath = r.URL.Path
			downloadAuth = r.Header.Get("Authorization")
			_, _ = w.Write(testMP3)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	audio, err := Synthesize(context.Background(), bailianSettings(server.URL), "text")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(audio, testMP3) {
		t.Fatalf("audio = %q", audio)
	}
	if downloadPath != "/audio/result.mp3" || downloadAuth != "" {
		t.Fatalf("download path=%q auth=%q", downloadPath, downloadAuth)
	}
}

func TestSynthesizeBailianErrorMappingAndSafety(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   Error
	}{
		{"unauthorized", 401, `{"message":"secret-body"}`, Auth},
		{"rate limit", 429, `{"message":"secret-body"}`, RateLimit},
		{"bad request", 400, `{"message":"secret-body"}`, ModelVoice},
		{"service", 500, `{"message":"secret-body"}`, Service},
		{"malformed json", 200, `{"output":`, Service},
		{"missing audio", 200, `{"output":{}}`, Result},
		{"missing format", 200, `{"output":{"audio":{"data":"not base64!!"}}}`, Result},
		{"non audio", 200, `{"output":{"audio":{"data":"` + base64.StdEncoding.EncodeToString([]byte("hello")) + `"}}}`, Audio},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			_, err := Synthesize(context.Background(), bailianSettings(server.URL), "text")
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			for _, secret := range []string{"test-secret-key", "secret-body", server.URL, "Signature"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %q", secret, err.Error())
				}
			}
		})
	}
}

func TestSynthesizeBailianRejectsExpiredURLAndOversizedDownload(t *testing.T) {
	t.Run("expired", func(t *testing.T) {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/services/audio/tts/SpeechSynthesizer" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"output": map[string]any{"audio": map[string]any{"url": server.URL + "/expired.mp3?Signature=query-secret"}},
				})
				return
			}
			w.WriteHeader(http.StatusGone)
			_, _ = io.WriteString(w, "secret-expired-body")
		}))
		defer server.Close()
		_, err := Synthesize(context.Background(), bailianSettings(server.URL), "text")
		if !errors.Is(err, Result) {
			t.Fatalf("err = %v, want %v", err, Result)
		}
		if strings.Contains(err.Error(), "query-secret") || strings.Contains(err.Error(), "secret-expired-body") {
			t.Fatalf("error leaked details: %q", err.Error())
		}
	})
	t.Run("oversized download", func(t *testing.T) {
		var server *httptest.Server
		server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/services/audio/tts/SpeechSynthesizer" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"output": map[string]any{"audio": map[string]any{"url": server.URL + "/large.mp3"}},
				})
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(maxAudioBytes+1))
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		_, err := Synthesize(context.Background(), bailianSettings(server.URL), "text")
		if !errors.Is(err, Result) {
			t.Fatalf("err = %v, want %v", err, Result)
		}
	})
}

func TestSynthesizeBailianValidation(t *testing.T) {
	if _, err := Synthesize(context.Background(), config.SpeechSettings{Provider: "other"}, "text"); !errors.Is(err, Provider) {
		t.Fatalf("invalid provider err = %v", err)
	}
	if _, err := Synthesize(context.Background(), bailianSettings(""), "text"); !errors.Is(err, Unconfigured) {
		t.Fatalf("missing base URL err = %v", err)
	}
	badURL := bailianSettings("https://user:top-secret@example.com")
	if _, err := Synthesize(context.Background(), badURL, "text"); !errors.Is(err, InvalidURL) || strings.Contains(err.Error(), "top-secret") {
		t.Fatalf("bad base URL err = %v", err)
	}
	badFormat := bailianSettings("http://127.0.0.1:1")
	badFormat.Format = "flac"
	if _, err := Synthesize(context.Background(), badFormat, "text"); !errors.Is(err, Format) {
		t.Fatalf("invalid format err = %v", err)
	}
	if _, err := Synthesize(context.Background(), bailianSettings("http://127.0.0.1:1"), "   "); !errors.Is(err, InvalidInput) {
		t.Fatalf("empty input err = %v", err)
	}
	if _, err := Synthesize(context.Background(), bailianSettings("http://127.0.0.1:1"), strings.Repeat("界", 4097)); !errors.Is(err, InvalidInput) {
		t.Fatalf("oversized input err = %v", err)
	}
}

func TestSynthesizeBailianTimeoutAndCancellation(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(time.Second):
			}
		}))
		defer server.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		_, err := Synthesize(ctx, bailianSettings(server.URL), "text")
		if !errors.Is(err, Network) {
			t.Fatalf("timeout err = %v, want %v", err, Network)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		started := make(chan struct{})
		cancelled := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Drain the request body so the server detects the client closing
			// the connection after cancellation; otherwise httptest.Server.Close
			// can block on this handler.
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			select {
			case <-r.Context().Done():
				close(cancelled)
			case <-time.After(time.Second):
			}
		}))
		defer server.Close()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := Synthesize(ctx, bailianSettings(server.URL), "text")
			done <- err
		}()
		<-started
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel err = %v", err)
		}
		select {
		case <-cancelled:
		case <-time.After(time.Second):
			t.Fatal("provider request was not cancelled")
		}
	})
}

func TestSynthesizeBailianDataURIPrefixAndWhitespace(t *testing.T) {
	encoded := "data:audio/mpeg;base64," + base64.StdEncoding.EncodeToString(testMP3)
	got, err := decodeBailianAudio(encoded, "mp3")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, testMP3) {
		t.Fatalf("audio = %q", got)
	}
}
