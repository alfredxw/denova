package config

import "strings"

const (
	// SpeechProviderOpenAI is the legacy OpenAI-compatible TTS protocol. An
	// empty provider keeps the same legacy behavior for old configuration files.
	SpeechProviderOpenAI = "openai"
	// SpeechProviderBailian is the DashScope-native speech synthesis protocol.
	SpeechProviderBailian = "bailian"

	// DefaultSpeechBailianBaseURL is the Token Plan Base URL suggested for the
	// Bailian speech provider when a user has not entered their own Base URL.
	DefaultSpeechBailianBaseURL = DefaultBailianBaseURL
	// DefaultSpeechFormat is the default Bailian audio output format.
	DefaultSpeechFormat = "mp3"
	// DefaultSpeechSampleRate is the default Bailian TTS sample rate.
	DefaultSpeechSampleRate = 22050

	// MinSpeechRate and MaxSpeechRate bound the Bailian speech rate multiplier.
	MinSpeechRate = 0.5
	MaxSpeechRate = 2.0
	// MinSpeechVolume and MaxSpeechVolume bound the Bailian speech volume.
	MinSpeechVolume = 0
	MaxSpeechVolume = 100
	// MinSpeechPitch and MaxSpeechPitch bound the Bailian speech pitch.
	MinSpeechPitch = 0.5
	MaxSpeechPitch = 2.0
)

// SpeechSettings is the independent user-scoped speech endpoint. It is never
// included in Agent model settings or story context.
type SpeechSettings struct {
	Provider    string  `toml:"provider,omitempty" json:"provider,omitempty"`
	Endpoint    string  `toml:"endpoint" json:"endpoint"`
	BaseURL     string  `toml:"base_url,omitempty" json:"base_url,omitempty"`
	APIKey      string  `toml:"api_key" json:"api_key"`
	Model       string  `toml:"model" json:"model"`
	Voice       string  `toml:"voice" json:"voice"`
	Format      string  `toml:"format,omitempty" json:"format,omitempty"`
	SampleRate  int     `toml:"sample_rate,omitempty" json:"sample_rate,omitempty"`
	Rate        float64 `toml:"rate,omitempty" json:"rate,omitempty"`
	Volume      int     `toml:"volume,omitempty" json:"volume,omitempty"`
	Pitch       float64 `toml:"pitch,omitempty" json:"pitch,omitempty"`
	Instruction string  `toml:"instruction,omitempty" json:"instruction,omitempty"`
}

// NormalizeSpeechProvider canonicalizes a speech provider and reports whether
// it is one of the supported values. Empty and "openai" both mean legacy.
func NormalizeSpeechProvider(provider string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "":
		return "", true
	case SpeechProviderOpenAI:
		return SpeechProviderOpenAI, true
	case SpeechProviderBailian:
		return SpeechProviderBailian, true
	default:
		return "", false
	}
}

// ValidSpeechProvider reports whether provider is a supported speech provider.
func ValidSpeechProvider(provider string) bool {
	_, ok := NormalizeSpeechProvider(provider)
	return ok
}

// SupportedSpeechSampleRate reports whether a Bailian TTS sample rate is one of
// the documented values.
func SupportedSpeechSampleRate(rate int) bool {
	switch rate {
	case 8000, 16000, 22050, 24000, 44100, 48000:
		return true
	default:
		return false
	}
}

// NormalizeSpeechSettings sanitizes persisted or preview speech settings. Old
// configuration without a provider stays on the legacy OpenAI-compatible
// protocol; an unknown persisted provider is reset to legacy rather than
// breaking the request path. Bailian defaults are only applied in Bailian mode
// so saved legacy settings are not polluted with unused fields.
func NormalizeSpeechSettings(settings SpeechSettings) SpeechSettings {
	settings.Provider = strings.ToLower(strings.TrimSpace(settings.Provider))
	switch settings.Provider {
	case "", SpeechProviderOpenAI, SpeechProviderBailian:
	default:
		settings.Provider = ""
	}
	settings.Endpoint = strings.TrimSpace(settings.Endpoint)
	settings.BaseURL = strings.TrimSpace(settings.BaseURL)
	settings.APIKey = strings.TrimSpace(settings.APIKey)
	settings.Model = strings.TrimSpace(settings.Model)
	settings.Voice = strings.TrimSpace(settings.Voice)
	settings.Format = strings.ToLower(strings.TrimSpace(settings.Format))
	settings.Instruction = strings.TrimSpace(settings.Instruction)
	if settings.Rate != 0 {
		settings.Rate = clampFloat(settings.Rate, MinSpeechRate, MaxSpeechRate)
	}
	settings.Volume = clampInt(settings.Volume, MinSpeechVolume, MaxSpeechVolume)
	if settings.Pitch != 0 {
		settings.Pitch = clampFloat(settings.Pitch, MinSpeechPitch, MaxSpeechPitch)
	}
	if settings.Provider == SpeechProviderBailian {
		if settings.Format == "" {
			settings.Format = DefaultSpeechFormat
		}
		if !SupportedSpeechSampleRate(settings.SampleRate) {
			settings.SampleRate = DefaultSpeechSampleRate
		}
	}
	return settings
}

func clampFloat(value, minimum, maximum float64) float64 {
	if value < minimum {
		return minimum
	}
	if value > maximum {
		return maximum
	}
	return value
}

func clampInt(value, minimum, maximum int) int {
	if value < minimum {
		return minimum
	}
	if value > maximum {
		return maximum
	}
	return value
}
