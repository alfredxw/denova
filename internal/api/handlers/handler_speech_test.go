package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"

	"denova/internal/speech"
)

func TestSpeechErrorStatusSeparatesConfigurationFromUpstream(t *testing.T) {
	for _, target := range []speech.Error{speech.Unconfigured, speech.InvalidURL, speech.InvalidInput, speech.Provider, speech.Format} {
		if got := speechErrorStatus(target); got != 400 {
			t.Fatalf("speechErrorStatus(%v) = %d, want 400", target, got)
		}
	}
	for _, target := range []speech.Error{speech.Network, speech.Auth, speech.RateLimit, speech.Service, speech.Audio, speech.Result} {
		if got := speechErrorStatus(target); got != 502 {
			t.Fatalf("speechErrorStatus(%v) = %d, want 502", target, got)
		}
	}
	if got := speechErrorStatus(errors.New("unknown")); got != 502 {
		t.Fatalf("speechErrorStatus(unknown) = %d, want 502", got)
	}
}

func TestHandleSpeechRejectsUnsupportedPreviewProvider(t *testing.T) {
	request := app.NewContext(0)
	request.Request.Header.Set("X-Denova-Locale", "en-US")
	request.Request.SetBodyString(`{"id":"speech-request-invalid-provider","input":"text","preview":{"provider":"other","endpoint":"http://127.0.0.1/speech","model":"m","voice":"v"}}`)
	(&Handlers{}).HandleSpeech(context.Background(), request)
	if request.Response.StatusCode() != 400 {
		t.Fatalf("status = %d", request.Response.StatusCode())
	}
	var response struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(request.Response.Body(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Code != string(speech.Provider) || !strings.Contains(response.Error, "provider") {
		t.Fatalf("response = %#v", response)
	}
}

func TestHandleSpeechValidatesPreviewProviderSettings(t *testing.T) {
	cases := []struct {
		name    string
		preview string
		code    speech.Error
	}{
		{"bailian missing base url", `{"provider":"bailian","api_key":"k","model":"qwen-audio-3.0-tts-plus","voice":"longanhuan_v3.6"}`, speech.Unconfigured},
		{"bailian invalid url", `{"provider":"bailian","base_url":"file:///private","api_key":"k","model":"qwen-audio-3.0-tts-plus","voice":"longanhuan_v3.6"}`, speech.InvalidURL},
		{"bailian missing api key", `{"provider":"bailian","base_url":"https://token-plan.cn-beijing.maas.aliyuncs.com","model":"qwen-audio-3.0-tts-plus","voice":"longanhuan_v3.6"}`, speech.Unconfigured},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := app.NewContext(0)
			request.Request.Header.Set("X-Denova-Locale", "en-US")
			request.Request.SetBodyString(`{"id":"speech-request-preview-settings","input":"text","preview":` + tc.preview + `}`)
			(&Handlers{}).HandleSpeech(context.Background(), request)
			if request.Response.StatusCode() != 400 {
				t.Fatalf("status = %d", request.Response.StatusCode())
			}
			var response struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			if err := json.Unmarshal(request.Response.Body(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Code != string(tc.code) || response.Error == "" || response.Error == response.Code {
				t.Fatalf("response = %#v, want code %q", response, tc.code)
			}
		})
	}
}
