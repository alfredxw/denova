// Package speech synthesizes plain text through a user-configured endpoint.
// Playback, text selection, and story lifecycle remain application concerns.
package speech

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"denova/config"
)

// Error contains only a safe localization key. Upstream bodies and URLs may
// contain credentials and must never be returned or logged.
type Error string

func (e Error) Error() string { return string(e) }

const (
	Unconfigured  Error = "speech.error.unconfigured"
	InvalidURL    Error = "speech.error.url"
	InvalidInput  Error = "speech.error.input"
	Network       Error = "speech.error.network"
	Auth          Error = "speech.error.auth"
	ModelVoice    Error = "speech.error.modelVoice"
	RateLimit     Error = "speech.error.rateLimit"
	Service       Error = "speech.error.service"
	Audio         Error = "speech.error.audio"
	AudioTooLarge Error = "speech.error.audioTooLarge"
	Provider      Error = "speech.error.provider"
	Format        Error = "speech.error.format"
	Result        Error = "speech.error.result"
)

const (
	requestTimeout  = 90 * time.Second
	maxAudioBytes   = 32 << 20
	maxInputRunes   = 4096
	legacyAudioType = "mp3"
)

// Synthesize returns audio bytes. The caller owns cancellation; this HTTP
// timeout bounds an infrastructure request, independently of any story or Agent
// run. Empty or "openai" selects the legacy OpenAI-compatible request shape;
// "bailian" selects the DashScope-native SpeechSynthesizer protocol.
func Synthesize(ctx context.Context, settings config.SpeechSettings, input string) ([]byte, error) {
	provider, ok := config.NormalizeSpeechProvider(settings.Provider)
	if !ok {
		return nil, Provider
	}
	settings = config.NormalizeSpeechSettings(settings)
	if provider == config.SpeechProviderBailian {
		return synthesizeBailian(ctx, settings, input)
	}
	return synthesizeOpenAI(ctx, settings, input)
}

func validateInput(input string) error {
	if strings.TrimSpace(input) == "" || utf8.RuneCountInString(input) > maxInputRunes {
		return InvalidInput
	}
	return nil
}

func isMP3(data []byte) bool {
	return len(data) >= 3 && (string(data[:3]) == "ID3" || (data[0] == 0xff && data[1]&0xe0 == 0xe0))
}

func validateAudio(data []byte, format string) error {
	if format == "" {
		format = config.DefaultSpeechFormat
	}
	if format != config.DefaultSpeechFormat {
		return Format
	}
	if len(data) == 0 {
		return Audio
	}
	if len(data) > maxAudioBytes {
		return AudioTooLarge
	}
	if !isMP3(data) {
		return Audio
	}
	return nil
}

// ErrorKey returns the localized error key for err. Unknown errors map to the
// safe network/service key and never expose upstream details.
func ErrorKey(err error) string {
	var speechErr Error
	if errors.As(err, &speechErr) {
		return string(speechErr)
	}
	return string(Network)
}
