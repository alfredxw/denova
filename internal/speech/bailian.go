package speech

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"

	"denova/config"
	"denova/internal/bailian"
)

const bailianSpeechPath = "/services/audio/tts/SpeechSynthesizer"

// bailianSpeechClient bounds one TTS request and its result download. The JSON
// response limit leaves room for a base64-encoded 32 MB audio payload.
var bailianSpeechClient = bailian.NewClient(bailian.Options{
	Timeout:          requestTimeout,
	MaxResponseBytes: 64 << 20,
	MaxDownloadBytes: maxAudioBytes,
})

type bailianSpeechInput struct {
	Text        string  `json:"text"`
	Voice       string  `json:"voice"`
	Format      string  `json:"format"`
	SampleRate  int     `json:"sample_rate"`
	Rate        float64 `json:"rate,omitempty"`
	Volume      int     `json:"volume,omitempty"`
	Pitch       float64 `json:"pitch,omitempty"`
	Instruction string  `json:"instruction,omitempty"`
}

type bailianSpeechRequest struct {
	Model string             `json:"model"`
	Input bailianSpeechInput `json:"input"`
}

type bailianSpeechResponse struct {
	Output struct {
		Audio struct {
			URL  string `json:"url"`
			Data string `json:"data"`
		} `json:"audio"`
	} `json:"output"`
}

// synthesizeBailian posts every synthesis parameter inside input and accepts
// either inline base64 audio (preferred) or a short-lived result URL that is
// downloaded immediately. API keys and signed URLs never reach error values.
func synthesizeBailian(ctx context.Context, settings config.SpeechSettings, input string) ([]byte, error) {
	if err := validateInput(input); err != nil {
		return nil, err
	}
	if strings.TrimSpace(settings.BaseURL) == "" || strings.TrimSpace(settings.APIKey) == "" ||
		strings.TrimSpace(settings.Model) == "" || strings.TrimSpace(settings.Voice) == "" {
		return nil, Unconfigured
	}
	endpoint, err := config.NativeURL(settings.BaseURL, bailianSpeechPath)
	if err != nil {
		if errors.Is(err, config.ErrBailianUnconfigured) {
			return nil, Unconfigured
		}
		return nil, InvalidURL
	}
	format := strings.ToLower(strings.TrimSpace(settings.Format))
	if format == "" {
		format = config.DefaultSpeechFormat
	}
	if format != config.DefaultSpeechFormat {
		return nil, Format
	}
	sampleRate := settings.SampleRate
	if sampleRate == 0 {
		sampleRate = config.DefaultSpeechSampleRate
	}
	if !config.SupportedSpeechSampleRate(sampleRate) {
		return nil, InvalidInput
	}
	payload := bailianSpeechRequest{
		Model: strings.TrimSpace(settings.Model),
		Input: bailianSpeechInput{
			Text:        input,
			Voice:       strings.TrimSpace(settings.Voice),
			Format:      format,
			SampleRate:  sampleRate,
			Rate:        settings.Rate,
			Volume:      settings.Volume,
			Pitch:       settings.Pitch,
			Instruction: strings.TrimSpace(settings.Instruction),
		},
	}
	var response bailianSpeechResponse
	if err := bailianSpeechClient.DoJSON(ctx, endpoint, settings.APIKey, payload, &response); err != nil {
		return nil, mapBailianError(ctx, err)
	}
	if encoded := strings.TrimSpace(response.Output.Audio.Data); encoded != "" {
		return decodeBailianAudio(encoded, format)
	}
	if resultURL := strings.TrimSpace(response.Output.Audio.URL); resultURL != "" {
		data, err := bailianSpeechClient.Download(ctx, resultURL)
		if err != nil {
			return nil, mapBailianError(ctx, err)
		}
		if err := validateAudio(data, format); err != nil {
			return nil, err
		}
		return data, nil
	}
	return nil, Result
}

// decodeBailianAudio accepts plain base64 (with optional data-URI prefix and
// whitespace) and enforces the decoded size limit before allocating beyond it.
func decodeBailianAudio(encoded, format string) ([]byte, error) {
	encoded = strings.TrimSpace(encoded)
	if strings.HasPrefix(encoded, "data:") {
		if comma := strings.IndexByte(encoded, ','); comma >= 0 {
			encoded = encoded[comma+1:]
		}
	}
	encoded = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		default:
			return r
		}
	}, encoded)
	if encoded == "" {
		return nil, Result
	}
	if len(encoded) > base64.StdEncoding.EncodedLen(maxAudioBytes) {
		return nil, AudioTooLarge
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, Result
		}
	}
	if err := validateAudio(data, format); err != nil {
		return nil, err
	}
	return data, nil
}

func mapBailianError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil {
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return context.Canceled
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return Network
		}
	}
	switch bailian.ErrorKey(err) {
	case bailian.KeyUnconfigured:
		return Unconfigured
	case bailian.KeyInvalidURL:
		return InvalidURL
	case bailian.KeyAuth:
		return Auth
	case bailian.KeyModel:
		return ModelVoice
	case bailian.KeyRateLimit:
		return RateLimit
	case bailian.KeyTimeout, bailian.KeyNetwork:
		return Network
	case bailian.KeyCanceled:
		return context.Canceled
	case bailian.KeyMissingResult, bailian.KeyResultExpired, bailian.KeyDownload:
		return Result
	case bailian.KeyInvalidMedia:
		return Audio
	default:
		return Service
	}
}
