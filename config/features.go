package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"denova/internal/portablepath"
	"golang.org/x/crypto/bcrypt"
)

const (
	DefaultMarketRegistryURL = "https://alfredxw.github.io/denova-index/index.json"
	LocalHTTPHost            = "127.0.0.1"
	LANHTTPHost              = "0.0.0.0"
)

var (
	ErrInvalidMarketRegistryURL     = errors.New("market registry requires an absolute HTTPS URL without credentials or a fragment")
	ErrRemoteAccessUsernameRequired = errors.New("remote access username required")
	ErrRemoteAccessPasswordRequired = errors.New("remote access password required")
)

type MarketSettings struct {
	RegistryURL string `toml:"registry_url,omitempty" json:"registry_url,omitempty"`
	GitHubToken string `toml:"github_token,omitempty" json:"github_token,omitempty"`
}

func (s MarketSettings) Validate() error {
	if v := strings.TrimSpace(s.RegistryURL); v != "" {
		if u, err := url.Parse(v); err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return ErrInvalidMarketRegistryURL
		}
	}
	return nil
}

type LabSettings struct {
	DeveloperMode *bool `toml:"developer_mode,omitempty" json:"developer_mode,omitempty"`
}
type ResolvedLabs struct {
	DeveloperMode bool `toml:"developer_mode" json:"developer_mode"`
}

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

type ExtensionSettings struct {
	DisabledPlugins []string          `toml:"disabled_plugins,omitempty" json:"disabledPlugins"`
	Models          map[string]string `toml:"models,omitempty" json:"models"`
}
type AgentPluginScope struct{ SessionID, StoryID, BranchID string }
type RemoteAccessConfig struct {
	DataDir        string
	AllowLANAccess bool
	Username       string
	PasswordHash   string
}

func HTTPListenHost(allowLAN bool) string {
	if allowLAN {
		return LANHTTPHost
	}
	return LocalHTTPHost
}
func HTTPURL(host string, port int) string {
	if port <= 0 {
		port = 7789
	}
	return "http://" + host + ":" + strconv.Itoa(port)
}
func LocalHTTPURL(port int) string { return HTTPURL("localhost", port) }
func LANHTTPURL(port int) string   { return HTTPURL(LANAddress(), port) }

var lanAddressCache struct {
	mu        sync.Mutex
	address   string
	expiresAt time.Time
}

type lanAddressCandidate struct {
	name         string
	ip           net.IP
	pointToPoint bool
}

func LANAddress() string {
	now := time.Now()
	lanAddressCache.mu.Lock()
	defer lanAddressCache.mu.Unlock()
	if lanAddressCache.address != "" && now.Before(lanAddressCache.expiresAt) {
		return lanAddressCache.address
	}
	addr := LANHTTPHost
	if candidates, err := lanInterfaceCandidates(); err == nil {
		addr = selectLANAddressCandidates(defaultRouteIPv4(), candidates)
	}
	lanAddressCache.address, lanAddressCache.expiresAt = addr, now.Add(5*time.Second)
	return addr
}

func defaultRouteIPv4() net.IP {
	for _, probe := range []string{"1.1.1.1:80", "8.8.8.8:80"} {
		conn, err := net.Dial("udp4", probe)
		if err != nil {
			continue
		}
		local, _ := conn.LocalAddr().(*net.UDPAddr)
		_ = conn.Close()
		if local != nil {
			if ip := local.IP.To4(); ip != nil {
				return ip
			}
		}
	}
	return nil
}

func selectLANAddress(addrs []net.Addr) string {
	candidates := make([]lanAddressCandidate, 0, len(addrs))
	for _, a := range addrs {
		if ipNet, ok := a.(*net.IPNet); ok {
			candidates = append(candidates, lanAddressCandidate{ip: ipNet.IP})
		}
	}
	return selectLANAddressCandidates(nil, candidates)
}

func selectLANAddressCandidates(preferred net.IP, candidates []lanAddressCandidate) string {
	pref4, prefUsable := usableLANIPv4(preferred)
	bestRank := 999
	bestIP := ""
	for _, c := range candidates {
		ip, ok := usableLANIPv4(c.ip)
		if !ok {
			continue
		}
		virtual := c.pointToPoint || isVirtualInterfaceName(c.name)
		rank := lanCandidateRank(ip, virtual, prefUsable && ip.Equal(pref4))
		if rank < bestRank {
			bestRank, bestIP = rank, ip.String()
		}
	}
	if bestIP != "" {
		return bestIP
	}
	if prefUsable {
		return pref4.String()
	}
	return LANHTTPHost
}

func usableLANIPv4(raw net.IP) (net.IP, bool) {
	ip := raw.To4()
	if ip == nil || !ip.IsGlobalUnicast() || (ip[0] == 198 && (ip[1] == 18 || ip[1] == 19)) {
		return nil, false
	}
	return ip, true
}

func lanCandidateRank(ip net.IP, virtual, isPreferred bool) int {
	if !virtual && ip.IsPrivate() {
		if isPreferred {
			return 0
		}
		switch {
		case ip[0] == 192 && ip[1] == 168:
			return 1
		case ip[0] == 10:
			return 2
		default:
			return 3
		}
	}
	if !virtual {
		if isPreferred {
			return 4
		}
		return 5
	}
	if isPreferred && ip.IsPrivate() {
		return 6
	}
	if ip.IsPrivate() {
		return 7
	}
	return 8
}

func isVirtualInterfaceName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "" {
		return false
	}
	for _, prefix := range []string{
		"docker", "br-", "veth", "virbr", "vmnet", "vboxnet", "utun", "tun", "tap",
		"wg", "tailscale", "zt", "cni", "flannel", "calico", "podman", "bridge",
		"awdl", "llw", "anpi", "vethernet",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for _, sub := range []string{
		"wsl", "hyper-v", "virtualbox", "vmware", "parallels", "docker", "tailscale", "wireguard", "vpn", "loopback",
	} {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

func HashRemoteAccessPassword(password string) (string, error) {
	if password = strings.TrimSpace(password); password == "" {
		return "", ErrRemoteAccessPasswordRequired
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash remote access password: %w", err)
	}
	return string(hash), nil
}
func CheckRemoteAccessPassword(hash, password string) bool {
	return hash != "" && password != "" && bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

type WebAccessSettings struct {
	SearchProvider               string                 `toml:"search_provider,omitempty" json:"search_provider,omitempty"`
	SearchFallback               string                 `toml:"search_fallback,omitempty" json:"search_fallback,omitempty"`
	DeepSeek                     *SearchServiceSettings `toml:"deepseek,omitempty" json:"deepseek,omitempty"`
	Perplexity                   *SearchServiceSettings `toml:"perplexity,omitempty" json:"perplexity,omitempty"`
	Tavily                       *SearchServiceSettings `toml:"tavily,omitempty" json:"tavily,omitempty"`
	SearXNGBaseURL               string                 `toml:"searxng_base_url,omitempty" json:"searxng_base_url,omitempty"`
	SearchMaxResults             *int                   `toml:"search_max_results,omitempty" json:"search_max_results,omitempty"`
	SearchProviderTimeoutSeconds *int                   `toml:"search_provider_timeout_seconds,omitempty" json:"search_provider_timeout_seconds,omitempty"`
	FetchMaxResponseKB           *int                   `toml:"fetch_max_response_kb,omitempty" json:"fetch_max_response_kb,omitempty"`
	FetchMaxContentChars         *int                   `toml:"fetch_max_content_chars,omitempty" json:"fetch_max_content_chars,omitempty"`
}
type WebAccessConfig struct {
	SearchProvider               string                 `toml:"search_provider,omitempty" json:"search_provider,omitempty"`
	SearchFallback               string                 `toml:"search_fallback,omitempty" json:"search_fallback,omitempty"`
	DeepSeek                     *SearchServiceSettings `toml:"deepseek,omitempty" json:"deepseek,omitempty"`
	Perplexity                   *SearchServiceSettings `toml:"perplexity,omitempty" json:"perplexity,omitempty"`
	Tavily                       *SearchServiceSettings `toml:"tavily,omitempty" json:"tavily,omitempty"`
	SearXNGBaseURL               string                 `toml:"searxng_base_url" json:"searxng_base_url"`
	SearchMaxResults             int                    `toml:"search_max_results" json:"search_max_results"`
	SearchProviderTimeoutSeconds int                    `toml:"search_provider_timeout_seconds" json:"search_provider_timeout_seconds"`
	FetchMaxResponseKB           int                    `toml:"fetch_max_response_kb" json:"fetch_max_response_kb"`
	FetchMaxContentChars         int                    `toml:"fetch_max_content_chars" json:"fetch_max_content_chars"`
}
type SearchServiceSettings struct {
	APIKey string `toml:"api_key,omitempty" json:"api_key,omitempty"`
	Mode   string `toml:"mode,omitempty" json:"mode,omitempty"`
}

var webAccessBounds = [4][3]int{{10, 1, 20}, {10, 0, 0}, {8 << 10, 1, 64 << 10}, {256 << 10, 1, 256 << 10}}

func (s *WebAccessSettings) intPtrs() [4]**int {
	return [4]**int{&s.SearchMaxResults, &s.SearchProviderTimeoutSeconds, &s.FetchMaxResponseKB, &s.FetchMaxContentChars}
}

func (s WebAccessSettings) Validate() error {
	switch {
	case !slices.Contains([]string{"", "builtin", "searxng", "deepseek", "perplexity", "tavily"}, s.SearchProvider):
		return fmt.Errorf("unsupported search provider %q", s.SearchProvider)
	case !slices.Contains([]string{"", "none", "builtin"}, s.SearchFallback):
		return fmt.Errorf("unsupported search fallback %q", s.SearchFallback)
	}
	for _, svc := range [3]struct {
		name  string
		cfg   *SearchServiceSettings
		modes []string
	}{{"deepseek", s.DeepSeek, []string{""}}, {"perplexity", s.Perplexity, []string{"", "web", "fast"}}, {"tavily", s.Tavily, []string{"", "basic", "advanced"}}} {
		if svc.cfg != nil && !slices.Contains(svc.modes, svc.cfg.Mode) {
			return fmt.Errorf("unsupported %s search mode %q", svc.name, svc.cfg.Mode)
		}
	}
	return nil
}

func DefaultWebAccessConfig() WebAccessConfig {
	return WebAccessConfig{SearchMaxResults: 10, SearchProviderTimeoutSeconds: 10, FetchMaxResponseKB: 8 << 10, FetchMaxContentChars: 256 << 10}
}
func mergeWebAccessSettings(parent, child WebAccessSettings) WebAccessSettings {
	out := mergePtrStruct(parent, child)
	out.SearchProvider, out.SearchFallback = firstNonEmpty(child.SearchProvider, out.SearchProvider), firstNonEmpty(child.SearchFallback, out.SearchFallback)
	if strings.TrimSpace(child.SearXNGBaseURL) != "" {
		out.SearXNGBaseURL = child.SearXNGBaseURL
	}
	return out
}
func ResolveWebAccessSettings(s WebAccessSettings) WebAccessConfig {
	s = sanitizeWebAccessSettings(s)
	out := copyStruct[WebAccessConfig](s)
	for i, dst := range [4]*int{&out.SearchMaxResults, &out.SearchProviderTimeoutSeconds, &out.FetchMaxResponseKB, &out.FetchMaxContentChars} {
		*dst = resolveInt(*s.intPtrs()[i], webAccessBounds[i][0], webAccessBounds[i][1], webAccessBounds[i][2])
	}
	return out
}
func ResolveWebAccessConfig(rt WebAccessConfig) WebAccessConfig {
	return ResolveWebAccessSettings(settingsFromWebAccessConfig(rt))
}
func settingsFromWebAccessConfig(rt WebAccessConfig) WebAccessSettings {
	s := copyStruct[WebAccessSettings](rt)
	for i, v := range [4]int{rt.SearchMaxResults, rt.SearchProviderTimeoutSeconds, rt.FetchMaxResponseKB, rt.FetchMaxContentChars} {
		if v >= webAccessBounds[i][1] {
			*s.intPtrs()[i] = new(v)
		}
	}
	return sanitizeWebAccessSettings(s)
}
func sanitizeWebAccessSettings(s WebAccessSettings) WebAccessSettings {
	trimStrings(&s.SearchProvider, &s.SearchFallback)
	for _, svc := range [3]**SearchServiceSettings{&s.DeepSeek, &s.Perplexity, &s.Tavily} {
		if *svc != nil {
			cp := **svc
			trimStrings(&cp.APIKey, &cp.Mode)
			*svc = &cp
		}
	}
	switch v := strings.TrimRight(strings.TrimSpace(s.SearXNGBaseURL), "/"); {
	case v == "" || strings.Contains(v, "://"):
		s.SearXNGBaseURL = v
	case strings.HasPrefix(v, "//"):
		s.SearXNGBaseURL = "https:" + v
	default:
		s.SearXNGBaseURL = "https://" + v
	}
	for i, p := range s.intPtrs() {
		*p = clampIntPtr(*p, webAccessBounds[i][1], webAccessBounds[i][2])
	}
	return s
}

type GameCreationDefaults struct {
	NarrativeStyleID   *string                `json:"narrative_style_id,omitempty" toml:"narrative_style_id,omitempty"`
	ImagePresetID      *string                `json:"image_preset_id,omitempty" toml:"image_preset_id,omitempty"`
	PlanningTemplateID *string                `json:"planning_template_id,omitempty" toml:"planning_template_id,omitempty"`
	ActorStateID       *string                `json:"actor_state_id,omitempty" toml:"actor_state_id,omitempty"`
	RuleSystemID       *string                `json:"rule_system_id,omitempty" toml:"rule_system_id,omitempty"`
	EventPackageIDs    *[]string              `json:"event_package_ids,omitempty" toml:"event_package_ids,omitempty"`
	DefaultBackground  *GameDefaultBackground `json:"default_background,omitempty" toml:"default_background,omitempty"`
}
type GameDefaultBackground struct {
	Mode    string `json:"mode" toml:"mode"`
	ItemID  string `json:"item_id,omitempty" toml:"item_id,omitempty"`
	AssetID string `json:"asset_id,omitempty" toml:"asset_id,omitempty"`
}

func (d *GameCreationDefaults) Validate() error {
	if d == nil {
		return nil
	}
	for _, id := range [5]*string{d.NarrativeStyleID, d.ImagePresetID, d.PlanningTemplateID, d.ActorStateID, d.RuleSystemID} {
		if id != nil && *id != "" && portablepath.ValidateComponent(*id) != nil {
			return errors.New("invalid game default resource ID")
		}
	}
	if d.PlanningTemplateID != nil && *d.PlanningTemplateID == "" {
		return errors.New("game planning default requires a resource ID")
	}
	if d.EventPackageIDs != nil {
		if len(*d.EventPackageIDs) > 256 {
			return errors.New("too many default event packages")
		}
		for i, id := range *d.EventPackageIDs {
			if portablepath.ValidateComponent(id) != nil || slices.Contains((*d.EventPackageIDs)[:i], id) {
				return errors.New("invalid or duplicate default event package ID")
			}
		}
	}
	if bg := d.DefaultBackground; bg != nil {
		switch {
		case bg.Mode == "none" && (bg.ItemID != "" || bg.AssetID != ""):
			return errors.New("empty default background cannot reference an image")
		case bg.Mode == "image" && (portablepath.ValidateComponent(bg.ItemID) != nil || portablepath.ValidateComponent(bg.AssetID) != nil):
			return errors.New("default background requires a Lore item and image")
		case bg.Mode != "none" && bg.Mode != "image":
			return errors.New("invalid default background mode")
		}
	}
	return nil
}

func (d *GameCreationDefaults) Select(fields []string) (*GameCreationDefaults, error) {
	selected := &GameCreationDefaults{}
	if len(fields) == 0 {
		return selected, nil
	}
	if d == nil {
		return nil, errors.New("package has no available game defaults")
	}
	dv, sv := reflect.ValueOf(d).Elem(), reflect.ValueOf(selected).Elem()
	for _, field := range fields {
		found := false
		for i := range dv.NumField() {
			if tag, _, _ := strings.Cut(dv.Type().Field(i).Tag.Get("json"), ","); tag == field && !dv.Field(i).IsNil() {
				sv.Field(i).Set(dv.Field(i))
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("game default %q is unavailable", field)
		}
	}
	return selected, nil
}

type GameCreationPreferences struct {
	Resources                GameCreationDefaults     `json:"resources" toml:"resources"`
	Protagonist              *GameCreationProtagonist `json:"protagonist,omitempty" toml:"protagonist,omitempty"`
	DisabledModules          []string                 `json:"disabled_modules" toml:"disabled_modules"`
	CustomAgentID            string                   `json:"custom_agent_id" toml:"custom_agent_id"`
	PlanningEnabled          bool                     `json:"planning_enabled" toml:"planning_enabled"`
	ReplyTargetChars         int                      `json:"reply_target_chars" toml:"reply_target_chars"`
	ChoiceCount              int                      `json:"choice_count" toml:"choice_count"`
	ImageMode                string                   `json:"image_mode" toml:"image_mode"`
	ImageIntervalTurns       int                      `json:"image_interval_turns" toml:"image_interval_turns"`
	ImagePresetID            string                   `json:"image_preset_id" toml:"image_preset_id"`
	DifficultyShift          int                      `json:"difficulty_shift" toml:"difficulty_shift"`
	RollModifier             int                      `json:"roll_modifier" toml:"roll_modifier"`
	RuleStateConsumptionMode string                   `json:"rule_state_consumption_mode" toml:"rule_state_consumption_mode"`
	RuleVisibilityMode       string                   `json:"rule_visibility_mode" toml:"rule_visibility_mode"`
	StateSchemaMode          string                   `json:"state_schema_mode" toml:"state_schema_mode"`
	Background               bool                     `json:"background" toml:"background"`
	Characters               bool                     `json:"characters" toml:"characters"`
	BackgroundFocus          *GameCreationImageFocus  `json:"background_focus,omitempty" toml:"background_focus,omitempty"`
}
type GameCreationProtagonist struct {
	Mode             string `json:"mode" toml:"mode"`
	Name             string `json:"name,omitempty" toml:"name,omitempty"`
	Profile          string `json:"profile,omitempty" toml:"profile,omitempty"`
	SourceLoreItemID string `json:"source_lore_item_id,omitempty" toml:"source_lore_item_id,omitempty"`
}
type GameCreationImageFocus struct {
	X float64 `json:"x" toml:"x"`
	Y float64 `json:"y" toml:"y"`
}
