package config

import (
	"encoding/json"
	"errors"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
)

func TestSpeechSettingsPersistClearAndStayUserScoped(t *testing.T) {
	settings := Settings{OpenAIModel: "text-model", Speech: &SpeechSettings{Endpoint: "http://localhost:8000/v1/audio/speech", APIKey: "secret", Model: "custom", Voice: "voice"}}
	data, err := toml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	var restored Settings
	if err := toml.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.Speech == nil || *restored.Speech != *settings.Speech {
		t.Fatalf("speech not restored: %#v", restored.Speech)
	}
	cleared, err := ApplySettingsMergePatch(restored, json.RawMessage(`{"speech":{"endpoint":"","api_key":"","model":"","voice":""}}`))
	if err != nil {
		t.Fatal(err)
	}
	effective := Merge(settings, cleared)
	if effective.Speech == nil || *effective.Speech != (SpeechSettings{}) || effective.OpenAIModel != "text-model" {
		t.Fatal("clearing speech affected inherited speech or language model settings")
	}
	if err := ValidateWorkspaceSettingsPatch(json.RawMessage(`{"speech":{"api_key":"workspace"}}`)); err == nil {
		t.Fatal("workspace accepted speech credentials")
	}
}

func TestLegacySpeechTOMLKeepsOpenAICompatibleDefaults(t *testing.T) {
	legacy := []byte(`
[speech]
endpoint = " http://localhost:8000/v1/audio/speech "
api_key = " secret "
model = " custom "
voice = " voice "
`)
	got, _, err := decodeSettingsFileWithMigration("config.toml", legacy)
	if err != nil {
		t.Fatal(err)
	}
	if got.Speech == nil || got.Speech.Provider != "" {
		t.Fatalf("legacy speech provider changed: %#v", got.Speech)
	}
	if got.Speech.Endpoint != "http://localhost:8000/v1/audio/speech" || got.Speech.APIKey != "secret" || got.Speech.Model != "custom" || got.Speech.Voice != "voice" {
		t.Fatalf("legacy speech fields were not normalized safely: %#v", got.Speech)
	}
	if got.Speech.Format != "" || got.Speech.SampleRate != 0 {
		t.Fatalf("legacy speech was polluted with Bailian defaults: %#v", got.Speech)
	}
}

func TestBailianSpeechSettingsPersistAndNormalize(t *testing.T) {
	settings := Settings{Speech: &SpeechSettings{
		Provider:    " bailian ",
		BaseURL:     " https://token-plan.cn-beijing.maas.aliyuncs.com ",
		APIKey:      " sk-test ",
		Model:       " qwen-audio-3.0-tts-plus ",
		Voice:       " longanhuan_v3.6 ",
		Format:      " MP3 ",
		SampleRate:  22050,
		Rate:        2.5,
		Volume:      150,
		Pitch:       0.2,
		Instruction: " 轻快 ",
	}}
	data, err := toml.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := decodeSettingsFileWithMigration("config.toml", data)
	if err != nil {
		t.Fatal(err)
	}
	speech := got.Speech
	if speech == nil || speech.Provider != SpeechProviderBailian || speech.Format != "mp3" || speech.SampleRate != 22050 {
		t.Fatalf("bailian speech not normalized: %#v", speech)
	}
	if speech.BaseURL != DefaultBailianBaseURL || speech.Model != "qwen-audio-3.0-tts-plus" || speech.Voice != "longanhuan_v3.6" || speech.Instruction != "轻快" {
		t.Fatalf("bailian speech fields = %#v", speech)
	}
	if speech.Rate != MaxSpeechRate || speech.Volume != MaxSpeechVolume || speech.Pitch != MinSpeechPitch {
		t.Fatalf("bailian controls not clamped: %#v", speech)
	}
}

func TestNormalizeSpeechSettingsDefaultsAndInvalidProvider(t *testing.T) {
	got := NormalizeSpeechSettings(SpeechSettings{Provider: "bailian"})
	if got.Format != DefaultSpeechFormat || got.SampleRate != DefaultSpeechSampleRate {
		t.Fatalf("bailian defaults missing: %#v", got)
	}
	got = NormalizeSpeechSettings(SpeechSettings{Provider: "unknown", Endpoint: "  http://localhost/speech "})
	if got.Provider != "" || got.Endpoint != "http://localhost/speech" {
		t.Fatalf("invalid provider was not reset to legacy: %#v", got)
	}
	if got.Format != "" || got.SampleRate != 0 {
		t.Fatalf("legacy normalization injected bailian defaults: %#v", got)
	}
	if !ValidSpeechProvider("") || !ValidSpeechProvider("openai") || !ValidSpeechProvider("BAILIAN") || ValidSpeechProvider("other") {
		t.Fatal("provider validation mismatch")
	}
}

func TestSpeechProviderMergePatchValidatesProvider(t *testing.T) {
	original := Settings{Speech: &SpeechSettings{Provider: SpeechProviderBailian, BaseURL: DefaultBailianBaseURL, Model: "qwen-audio-3.0-tts-plus", Voice: "voice"}}
	next, err := ApplySettingsMergePatch(original, json.RawMessage(`{"speech":{"provider":"bailian","base_url":"https://ws.cn-beijing.maas.aliyuncs.com","format":"mp3"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if next.Speech == nil || next.Speech.Provider != SpeechProviderBailian || next.Speech.BaseURL != "https://ws.cn-beijing.maas.aliyuncs.com" || next.Speech.Model != "qwen-audio-3.0-tts-plus" {
		t.Fatalf("bailian speech patch = %#v", next.Speech)
	}
	if _, err := ApplySettingsMergePatch(original, json.RawMessage(`{"speech":{"provider":"other"}}`)); !errors.Is(err, ErrInvalidSettingsPatch) {
		t.Fatalf("invalid provider was accepted: %v", err)
	}
}
