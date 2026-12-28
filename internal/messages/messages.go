package messages

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MessageTypeChangelog        = "changelog"
	MessageTypeUpdate           = "update"
	MessageTypeAutomation       = "automation"
	MessageTypeAutomationAction = "automation_action"

	stateFileName         = "state.json"
	maxChangelogMessages  = 12
	maxMessageBodyRunes   = 20000
	maxMessageSummaryRune = 160
)

var (
	stateMu                   sync.Mutex
	changelogVersionHeadingRe = regexp.MustCompile(`^\[?([^\]]+)\]?(?:\s*-\s*(\d{4}-\d{2}-\d{2}))?$`)
	changelogHeadings         = [][2]string{
		{"新增", "Added"}, {"变更", "Changed"}, {"修复", "Fixed"},
		{"移除", "Removed"}, {"弃用", "Deprecated"}, {"安全", "Security"},
	}
	changelogLanguageLabels = map[string]string{
		"zh-cn": "zh", "chinese": "zh", "简体中文": "zh", "中文": "zh", "zh": "zh",
		"english": "en", "en-us": "en", "英文": "en", "en": "en",
	}
)

// Message describes one user-visible product notice. Message content is
// derived from bounded sources; per-user state only stores read metadata.
type Message struct {
	ID              string     `json:"id"`
	Type            string     `json:"type"`
	Title           string     `json:"title"`
	Summary         string     `json:"summary,omitempty"`
	Body            string     `json:"body"`
	PublishedAt     string     `json:"published_at,omitempty"`
	ReadAt          *time.Time `json:"read_at,omitempty"`
	TaskID          string     `json:"task_id,omitempty"`
	RunID           string     `json:"run_id,omitempty"`
	InboxID         string     `json:"inbox_id,omitempty"`
	ProjectID       string     `json:"project_id,omitempty"`
	Workspace       string     `json:"workspace,omitempty"`
	Status          string     `json:"status,omitempty"`
	ActionRequired  bool       `json:"action_required,omitempty"`
	Version         string     `json:"version,omitempty"`
	PreviousVersion string     `json:"previous_version,omitempty"`
}

type ListResult struct {
	Items       []Message `json:"items"`
	UnreadCount int       `json:"unread_count"`
}

// ReleaseNotes is a localized, published changelog entry for reading. Brief and
// Body do not overlap; older entries without a Brief show their complete body.
type ReleaseNotes struct {
	Version     string `json:"version"`
	PublishedAt string `json:"published_at,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Brief       string `json:"brief"`
	Body        string `json:"body,omitempty"`
}

// Service owns changelog parsing and read-state persistence. Cross-source
// merging lives in the app layer.
type Service struct{ novaDir string }

type stateFile struct {
	Read map[string]string `json:"read,omitempty"`
}

func NewService(novaDir string) *Service { return &Service{novaDir: novaDir} }

type cachedChangelogEntry struct {
	path        string
	size        int64
	modTimeNano int64
	locale      string
	messages    []Message
}

var (
	changelogCacheMu sync.RWMutex
	changelogCache   = map[string]cachedChangelogEntry{}
)

// ChangelogForLocale returns parsed changelog messages for the locale without
// applying read state.
func (s *Service) ChangelogForLocale(locale string) ([]Message, error) {
	path := s.resolveChangelogPath()
	if path == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read changelog failed: %w", err)
	}
	cacheKey := path + "\x00" + locale
	changelogCacheMu.RLock()
	if cached, ok := changelogCache[cacheKey]; ok && cached.size == info.Size() && cached.modTimeNano == info.ModTime().UnixNano() {
		out := slices.Clone(cached.messages)
		changelogCacheMu.RUnlock()
		return out, nil
	}
	changelogCacheMu.RUnlock()

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read changelog failed: %w", err)
	}
	parsed := parseChangelog(string(data), locale, maxChangelogMessages)
	changelogCacheMu.Lock()
	if len(changelogCache) >= 16 {
		clear(changelogCache)
	}
	changelogCache[cacheKey] = cachedChangelogEntry{
		path: path, size: info.Size(), modTimeNano: info.ModTime().UnixNano(),
		locale: locale, messages: slices.Clone(parsed),
	}
	changelogCacheMu.Unlock()
	return parsed, nil
}

// ReadState returns the persisted read state (message id -> read time).
func (s *Service) ReadState() (map[string]time.Time, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	return s.readState()
}

// MarkRead marks a single message id as read and persists the state.
func (s *Service) MarkRead(id string) (time.Time, error) {
	if id = strings.TrimSpace(id); id == "" {
		return time.Time{}, fmt.Errorf("message id is required")
	}
	var readAt time.Time
	err := s.mutateState(func(state map[string]time.Time) bool {
		if t, ok := state[id]; ok {
			readAt = t
			return false
		}
		readAt = time.Now().UTC()
		state[id] = readAt
		return true
	})
	return readAt, err
}

// MarkAllRead marks all given message ids as read and persists the state.
func (s *Service) MarkAllRead(ids []string) error {
	return s.mutateState(func(state map[string]time.Time) bool {
		now := time.Now().UTC()
		for _, id := range ids {
			if id = strings.TrimSpace(id); id != "" {
				if _, ok := state[id]; !ok {
					state[id] = now
				}
			}
		}
		return true
	})
}

func (s *Service) mutateState(fn func(map[string]time.Time) bool) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	state, err := s.readState()
	if err != nil {
		return err
	}
	if !fn(state) {
		return nil
	}
	return s.writeState(state)
}

// ReadChangelog resolves the same installed source as the notification feed.
func (s *Service) ReadChangelog() (string, error) {
	path := s.resolveChangelogPath()
	if path == "" {
		return "", nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read changelog failed: %w", err)
	}
	return string(data), nil
}

func (s *Service) resolveChangelogPath() string {
	var candidates []string
	if env := cmp.Or(strings.TrimSpace(os.Getenv("DENOVA_CHANGELOG_PATH")), strings.TrimSpace(os.Getenv("NOVA_CHANGELOG_PATH"))); env != "" {
		candidates = append(candidates, env)
	}
	// Prefer the copy shipped with the running executable; the working directory
	// is only a development fallback.
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "CHANGELOG.md"),
			filepath.Join(exeDir, "..", "CHANGELOG.md"),
			filepath.Join(exeDir, "..", "..", "CHANGELOG.md"),
		)
	}
	for _, candidate := range append(candidates, "CHANGELOG.md") {
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
	}
	return ""
}

func (s *Service) readState() (map[string]time.Time, error) {
	state := map[string]time.Time{}
	path, err := s.statePath()
	if err != nil {
		return state, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return state, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read message state failed: %w", err)
	}
	var file stateFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parse message state failed: %w", err)
	}
	for id, value := range file.Read {
		if t, err := time.Parse(time.RFC3339Nano, value); err == nil && strings.TrimSpace(id) != "" {
			state[id] = t
		}
	}
	return state, nil
}

func (s *Service) writeState(state map[string]time.Time) error {
	path, err := s.statePath()
	if err != nil {
		return err
	}
	file := stateFile{Read: make(map[string]string, len(state))}
	for id, value := range state {
		if strings.TrimSpace(id) != "" && !value.IsZero() {
			file.Read[id] = value.UTC().Format(time.RFC3339Nano)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

func (s *Service) statePath() (string, error) {
	if strings.TrimSpace(s.novaDir) == "" {
		return "", fmt.Errorf("nova dir is required")
	}
	return filepath.Join(s.novaDir, "messages", stateFileName), nil
}

// ParseReleaseNotes shares the notification parser without its feed limits.
func ParseReleaseNotes(content, locale string) []ReleaseNotes {
	items := parseChangelog(content, locale, 0)
	releases := make([]ReleaseNotes, 0, len(items))
	for _, item := range items {
		brief, body := releaseBrief(item.Body)
		releases = append(releases, ReleaseNotes{
			Version: item.Title, PublishedAt: item.PublishedAt,
			Summary: item.Summary, Brief: brief, Body: body,
		})
	}
	return releases
}

func releaseBrief(body string) (string, string) {
	lines := strings.Split(body, "\n")
	for start, line := range lines {
		if line != "### Brief" && line != "### 简要说明" {
			continue
		}
		end := start + 1
		for end < len(lines) && !strings.HasPrefix(lines[end], "### ") {
			end++
		}
		remaining := append(append([]string{}, lines[:start]...), lines[end:]...)
		return trimBlankLines(lines[start+1 : end]), trimBlankLines(remaining)
	}
	return body, ""
}

// A zero limit reads the full release history for an upgrade comparison.
func parseChangelog(content, locale string, limit int) []Message {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	msgs := make([]Message, 0, maxChangelogMessages)
	currentHeading := ""
	var body []string

	flush := func() {
		heading, rawBody := strings.TrimSpace(currentHeading), trimBlankLines(body)
		currentHeading, body = "", body[:0]
		if heading == "" || strings.TrimSpace(rawBody) == "" {
			return
		}
		label, publishedAt := parseChangelogHeading(heading)
		label = cmp.Or(strings.TrimSpace(label), heading)
		if strings.EqualFold(label, "unreleased") {
			return
		}
		bodyText := localizeChangelogBody(rawBody, locale)
		if strings.TrimSpace(bodyText) == "" {
			return
		}
		if limit > 0 {
			bodyText = truncateRunes(bodyText, maxMessageBodyRunes)
		}
		msgs = append(msgs, Message{
			ID: "changelog:" + changelogID(label, rawBody), Type: MessageTypeChangelog,
			Title: label, Summary: changelogSummary(bodyText), Body: bodyText, PublishedAt: publishedAt,
		})
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			flush()
			currentHeading = strings.TrimSpace(strings.TrimPrefix(line, "## "))
			if limit > 0 && len(msgs) >= limit {
				break
			}
			continue
		}
		if currentHeading != "" {
			body = append(body, line)
		}
	}
	if limit == 0 || len(msgs) < limit {
		flush()
	}
	if limit > 0 && len(msgs) > limit {
		return msgs[:limit]
	}
	return msgs
}

func localizeChangelogBody(body, locale string) string {
	target := "zh"
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(locale)), "en") {
		target = "en"
	}
	var result, section []string
	heading := ""
	flush := func() {
		filtered := filterChangelogLines(section, target)
		headingOld := heading
		heading, section = "", section[:0]
		if len(filtered) == 0 {
			return
		}
		if len(result) > 0 {
			result = append(result, "")
		}
		if headingOld != "" {
			result = append(result, localizeChangelogHeading(headingOld, target), "")
		}
		result = append(result, filtered...)
	}
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "### ") {
			flush()
			heading = line
			continue
		}
		section = append(section, line)
	}
	flush()
	return strings.Join(compactBlankLines(result), "\n")
}

func filterChangelogLines(lines []string, target string) []string {
	var out []string
	scopedLanguage := ""
	filterGroup := func(prefix, content string, group []string, dropEmpty bool) {
		if scopedLanguage != "" && scopedLanguage != target {
			return
		}
		lang, stripped, explicit := stripChangelogLanguageLabel(content)
		if !explicit {
			lang = detectChangelogLanguage(strings.Join(group, "\n"))
		}
		if lang != "" && lang != target {
			return
		}
		if explicit {
			if stripped = strings.TrimSpace(stripped); dropEmpty && stripped == "" {
				return
			}
			group[0] = prefix + stripped
		}
		out = append(out, group...)
	}
	for i := 0; i < len(lines); {
		line := lines[i]
		if strings.HasPrefix(line, "#### ") {
			title := strings.Trim(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(line, "#### "))), "*_`")
			if lang, ok := changelogLanguageLabels[title]; ok {
				scopedLanguage = lang
			} else {
				scopedLanguage = ""
				out = append(out, localizeChangelogHeading(line, target))
			}
			i++
			continue
		}
		if marker, content, ok := splitChangelogListItem(line); ok {
			group := []string{line}
			for i++; i < len(lines) && !strings.HasPrefix(lines[i], "### ") && !strings.HasPrefix(lines[i], "#### "); i++ {
				if _, _, isItem := splitChangelogListItem(lines[i]); isItem {
					break
				}
				group = append(group, lines[i])
			}
			filterGroup(marker, content, group, true)
			continue
		}
		i++
		if strings.TrimSpace(line) == "" {
			if scopedLanguage == "" || scopedLanguage == target {
				out = append(out, line)
			}
			continue
		}
		trimmedLeft := strings.TrimLeft(line, " \t")
		filterGroup(line[:len(line)-len(trimmedLeft)], strings.TrimSpace(line), []string{line}, false)
	}
	return compactBlankLines(out)
}

func localizeChangelogHeading(line, target string) string {
	trimmed := strings.TrimSpace(line)
	marker, rest, ok := strings.Cut(trimmed, " ")
	if !ok || (marker != "###" && marker != "####") {
		return line
	}
	title, idx := strings.TrimSpace(rest), 0
	if target == "en" {
		idx = 1
	}
	normalized := strings.ToLower(title)
	if strings.Contains(normalized, "brief") && strings.Contains(title, "简要说明") {
		return marker + " " + [2]string{"简要说明", "Brief"}[idx]
	}
	for _, part := range strings.Split(normalized, "/") {
		part = strings.TrimSpace(part)
		for _, pair := range changelogHeadings {
			if part == pair[0] || strings.EqualFold(part, pair[1]) {
				return marker + " " + pair[idx]
			}
		}
	}
	return line
}

func stripChangelogLanguageLabel(text string) (string, string, bool) {
	trimmed := strings.TrimSpace(text)
	idx := strings.IndexAny(trimmed, ":：")
	if idx <= 0 {
		return "", text, false
	}
	lang, ok := changelogLanguageLabels[strings.ToLower(trimmed[:idx])]
	if !ok {
		return "", text, false
	}
	_, width := utf8.DecodeRuneInString(trimmed[idx:])
	return lang, strings.TrimSpace(trimmed[idx+width:]), true
}

func splitChangelogListItem(line string) (string, string, bool) {
	trimmedLeft := strings.TrimLeft(line, " \t")
	if len(trimmedLeft) < 2 {
		return "", "", false
	}
	marker := trimmedLeft[:2]
	if marker != "- " && marker != "* " && marker != "+ " {
		return "", "", false
	}
	return line[:len(line)-len(trimmedLeft)] + marker, trimmedLeft[2:], true
}

func detectChangelogLanguage(text string) string {
	hasLatin := false
	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			return "zh"
		}
		if unicode.Is(unicode.Latin, r) {
			hasLatin = true
		}
	}
	if hasLatin {
		return "en"
	}
	return ""
}

func trimBlankLineSlice(lines []string) []string {
	start, end := 0, len(lines)
	for start < end && strings.TrimSpace(lines[start]) == "" {
		start++
	}
	for end > start && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	return lines[start:end]
}

func trimBlankLines(lines []string) string {
	return strings.Join(trimBlankLineSlice(lines), "\n")
}

func compactBlankLines(lines []string) []string {
	trimmed := trimBlankLineSlice(lines)
	out := make([]string, 0, len(trimmed))
	lastBlank := false
	for _, line := range trimmed {
		blank := strings.TrimSpace(line) == ""
		if blank && lastBlank {
			continue
		}
		out = append(out, line)
		lastBlank = blank
	}
	return out
}

func parseChangelogHeading(heading string) (string, string) {
	heading = strings.TrimSpace(heading)
	matches := changelogVersionHeadingRe.FindStringSubmatch(heading)
	if len(matches) != 3 {
		return heading, ""
	}
	label, dateStr := strings.TrimSpace(matches[1]), strings.TrimSpace(matches[2])
	if dateStr == "" {
		return label, ""
	}
	if parsed, err := time.Parse("2006-01-02", dateStr); err == nil {
		return label, parsed.UTC().Format(time.RFC3339)
	}
	return label, dateStr
}

func changelogID(label, body string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.TrimSpace(strings.ToLower(label)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastDash = false
		case r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
			lastDash = r == '-'
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	sum := sha256.Sum256([]byte(body))
	return cmp.Or(strings.Trim(b.String(), "-"), "entry") + ":" + hex.EncodeToString(sum[:4])
}

func changelogSummary(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "### ") {
			continue
		}
		for _, pfx := range []string{"- ", "* ", "> "} {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, pfx))
		}
		if trimmed = strings.Trim(trimmed, "`"); trimmed != "" {
			return truncateRunes(trimmed, maxMessageSummaryRune)
		}
	}
	return ""
}

func truncateRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
