package terminal

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"

	shlex "github.com/anmitsu/go-shlex"
)

const (
	defaultScrollbackBytes = 256 * 1024
	defaultSubscriberQueue = 512

	defaultCols = 80
	defaultRows = 24
	minCols     = 2
	minRows     = 1
	maxCols     = 1000
	maxRows     = 500

	DefaultMaxSessions  = 8
	DefaultScrollbackKB = 256
	MaxScrollbackKB     = 4096
	MaxSessionsLimit    = 64
)

var (
	ErrDisabled              = errors.New("terminal disabled")
	ErrTooManySessions       = errors.New("too many terminal sessions")
	ErrNotFound              = errors.New("terminal session not found")
	ErrInvalidProfile        = errors.New("invalid terminal profile")
	ErrInvalidLaunchCommand  = errors.New("invalid terminal launch command")
	ErrOwnerConflict         = errors.New("terminal owner belongs to another project")
	ErrProjectSessionsActive = errors.New("project has active terminal sessions")
)

// CommandProfile is one backend-authoritative CLI shortcut.
type CommandProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Command string `json:"-"`
	Enabled bool   `json:"-"`
}

// Config is the resolved terminal runtime configuration.
type Config struct {
	Enabled         bool
	Shell           string
	Commands        []CommandProfile
	MaxSessions     int
	ScrollbackBytes int
}

// DefaultConfig returns the built-in defaults.
func DefaultConfig() Config {
	return Config{
		Enabled: true,
		Commands: []CommandProfile{
			{ID: "codex", Name: "Codex CLI", Command: "codex", Enabled: true},
			{ID: "claude", Name: "Claude Code", Command: "claude", Enabled: true},
		},
		MaxSessions:     DefaultMaxSessions,
		ScrollbackBytes: DefaultScrollbackKB * 1024,
	}
}

func (c Config) normalized() Config {
	out := c
	if out.MaxSessions <= 0 {
		out.MaxSessions = DefaultMaxSessions
	}
	out.MaxSessions = min(out.MaxSessions, MaxSessionsLimit)
	if out.ScrollbackBytes <= 0 {
		out.ScrollbackBytes = DefaultScrollbackKB * 1024
	}
	out.ScrollbackBytes = min(out.ScrollbackBytes, MaxScrollbackKB*1024)
	out.Shell = strings.TrimSpace(out.Shell)
	if out.Commands == nil {
		out.Commands = DefaultConfig().Commands
	} else {
		out.Commands = slices.Clone(out.Commands)
	}
	for i := range out.Commands {
		out.Commands[i].ID = strings.TrimSpace(out.Commands[i].ID)
		out.Commands[i].Name = strings.TrimSpace(out.Commands[i].Name)
		out.Commands[i].Command = strings.TrimSpace(out.Commands[i].Command)
	}
	return out
}

// Manager owns all live terminal sessions across browser reconnects.
type Manager struct {
	mu              sync.Mutex
	cfg             Config
	sessions        map[string]*Session
	sessionsByOwner map[string]string
}

func NewManager(cfg Config) *Manager {
	return &Manager{cfg: cfg.normalized(), sessions: map[string]*Session{}, sessionsByOwner: map[string]string{}}
}

func (m *Manager) SetConfig(cfg Config) {
	normalized := cfg.normalized()
	m.mu.Lock()
	wasEnabled := m.cfg.Enabled
	m.cfg = normalized
	m.mu.Unlock()
	if wasEnabled && !normalized.Enabled {
		slog.Info("[terminal] terminal disabled by config, closing all sessions")
		m.CloseAll()
	}
}

func (m *Manager) Config() Config {
	m.mu.Lock()
	defer m.mu.Unlock()
	snapshot := m.cfg
	snapshot.Commands = slices.Clone(m.cfg.Commands)
	return snapshot
}

func (m *Manager) ResolveShell() string {
	m.mu.Lock()
	configured := m.cfg.Shell
	m.mu.Unlock()
	return resolveShell(configured)
}

func (m *Manager) ResolveStartupCommand(profileID string) (string, error) {
	m.mu.Lock()
	commands := m.cfg.Commands
	m.mu.Unlock()
	profileID = strings.TrimSpace(profileID)
	if profileID == "shell" {
		return "", nil
	}
	for _, profile := range commands {
		if profile.Enabled && profile.ID == profileID {
			parts, err := shlex.Split(strings.TrimSpace(profile.Command), true)
			if err != nil {
				return "", fmt.Errorf("%w: %v", ErrInvalidLaunchCommand, err)
			}
			if len(parts) == 0 {
				return "", fmt.Errorf("%w: command is empty", ErrInvalidLaunchCommand)
			}
			return profile.Command, nil
		}
	}
	return "", fmt.Errorf("%w: %q", ErrInvalidProfile, profileID)
}

func (m *Manager) AvailableCommands() []CommandProfile {
	m.mu.Lock()
	commands := slices.Clone(m.cfg.Commands)
	m.mu.Unlock()
	result := make([]CommandProfile, 0, len(commands))
	seen := make(map[string]struct{}, len(commands))
	for _, c := range commands {
		if !c.Enabled || c.ID == "" || c.Name == "" || c.Command == "" {
			continue
		}
		if _, dup := seen[c.ID]; !dup {
			seen[c.ID] = struct{}{}
			result = append(result, CommandProfile{ID: c.ID, Name: c.Name})
		}
	}
	return result
}

func (m *Manager) Create(spec Spec) (*Session, error) {
	m.mu.Lock()
	cfg := m.cfg
	if !cfg.Enabled {
		m.mu.Unlock()
		return nil, ErrDisabled
	}
	spec.OwnerTabID = strings.TrimSpace(spec.OwnerTabID)
	if spec.OwnerTabID != "" {
		if id, ok := m.sessionsByOwner[spec.OwnerTabID]; ok {
			if session, exists := m.sessions[id]; exists {
				if strings.TrimSpace(session.Info().ProjectID) != strings.TrimSpace(spec.ProjectID) {
					m.mu.Unlock()
					return nil, fmt.Errorf("%w: owner_tab_id=%s", ErrOwnerConflict, spec.OwnerTabID)
				}
				m.mu.Unlock()
				slog.Info("[terminal] reused session", "id", id, "owner_tab_id", spec.OwnerTabID)
				return session, nil
			}
			delete(m.sessionsByOwner, spec.OwnerTabID)
		}
	}
	m.evictExitedLocked(cfg.MaxSessions)
	if len(m.sessions) >= cfg.MaxSessions {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: limit=%d", ErrTooManySessions, cfg.MaxSessions)
	}
	if strings.TrimSpace(spec.Command) == "" {
		spec.Command = resolveShell(cfg.Shell)
	}
	if strings.TrimSpace(spec.Title) == "" {
		spec.Title = describeCommand(spec.Command, spec.Args)
	}
	spec.Env = append(baseEnv(spec), spec.Env...)

	id, token := newID(), newID()
	session, err := newSession(id, token, spec, cfg.ScrollbackBytes, m.handleSessionExit)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.sessions[id] = session
	if spec.OwnerTabID != "" {
		m.sessionsByOwner[spec.OwnerTabID] = id
	}
	total := len(m.sessions)
	m.mu.Unlock()
	slog.Info("[terminal] session created", "id", id, "owner_tab_id", spec.OwnerTabID, "total", total)
	return session, nil
}

func (m *Manager) Get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, ok := m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	return session, nil
}

func (m *Manager) List() []Info {
	m.mu.Lock()
	sessions := slices.Collect(maps.Values(m.sessions))
	m.mu.Unlock()
	out := make([]Info, len(sessions))
	for i, s := range sessions {
		out[i] = s.Info()
	}
	slices.SortFunc(out, func(a, b Info) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

func (m *Manager) Close(id string) error {
	m.mu.Lock()
	session, ok := m.sessions[id]
	if ok {
		m.removeSessionLocked(id, session)
	}
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	session.Close()
	return nil
}

func (m *Manager) CloseProject(projectID string) error {
	projectID = strings.TrimSpace(projectID)
	if projectID == "" {
		return errors.New("terminal Project ID is required")
	}
	m.mu.Lock()
	var exited []*Session
	for id, session := range m.sessions {
		info := session.Info()
		if info.ProjectID != projectID {
			continue
		}
		if !info.Exited {
			m.mu.Unlock()
			return fmt.Errorf("%w: project_id=%s session_id=%s", ErrProjectSessionsActive, projectID, info.ID)
		}
		exited = append(exited, session)
		_ = id
	}
	for _, session := range exited {
		m.removeSessionLocked(session.ID(), session)
	}
	m.mu.Unlock()
	for _, session := range exited {
		session.Close()
	}
	return nil
}

func (m *Manager) CloseAll() {
	m.mu.Lock()
	sessions := slices.Collect(maps.Values(m.sessions))
	m.sessions, m.sessionsByOwner = map[string]*Session{}, map[string]string{}
	m.mu.Unlock()
	for _, session := range sessions {
		session.Close()
	}
	if len(sessions) > 0 {
		slog.Info("[terminal] closed all sessions", "count", len(sessions))
	}
}

func (m *Manager) handleSessionExit(session *Session) {
	code, msg := session.ExitStatus()
	slog.Info("[terminal] session process exited", "id", session.ID(), "code", code, "err", msg)
}

func (m *Manager) evictExitedLocked(limit int) {
	if len(m.sessions) < limit {
		return
	}
	type candidate struct {
		id   string
		info Info
	}
	var candidates []candidate
	for id, session := range m.sessions {
		if info := session.Info(); info.Exited && info.Attached == 0 {
			candidates = append(candidates, candidate{id, info})
		}
	}
	slices.SortFunc(candidates, func(a, b candidate) int { return a.info.CreatedAt.Compare(b.info.CreatedAt) })
	for _, item := range candidates {
		if len(m.sessions) < limit {
			return
		}
		session := m.sessions[item.id]
		m.removeSessionLocked(item.id, session)
		session.Close()
		slog.Info("[terminal] evicted exited session", "id", item.id)
	}
}

func (m *Manager) removeSessionLocked(id string, session *Session) {
	delete(m.sessions, id)
	if owner := session.OwnerTabID(); owner != "" && m.sessionsByOwner[owner] == id {
		delete(m.sessionsByOwner, owner)
	}
}

func newID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Sprintf("terminal: read random id: %v", err))
	}
	return hex.EncodeToString(buf)
}

func resolveShell(configured string) string {
	if configured = strings.TrimSpace(configured); configured != "" {
		if _, err := exec.LookPath(configured); err == nil {
			return configured
		} else {
			slog.Warn("[terminal] configured terminal shell is unavailable; using current-host default", "configured_shell", configured, "error", err)
		}
	}
	return platformDefaultShell()
}

func platformDefaultShell() string {
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("pwsh.exe"); err == nil {
			return "pwsh.exe"
		}
		return "powershell.exe"
	}
	if shell := strings.TrimSpace(os.Getenv("SHELL")); shell != "" {
		return shell
	}
	if runtime.GOOS == "darwin" {
		return "/bin/zsh"
	}
	return "/bin/bash"
}

func baseEnv(spec Spec) []string {
	env := []string{"TERM=xterm-256color", "COLORTERM=truecolor"}
	if spec.Workspace != "" {
		env = append(env, "DENOVA_WORKSPACE="+spec.Workspace)
	}
	if spec.ProjectID != "" {
		env = append(env, "DENOVA_PROJECT_ID="+spec.ProjectID)
	}
	if os.Getenv("LANG") == "" && runtime.GOOS != "windows" {
		env = append(env, "LANG=en_US.UTF-8")
	}
	return env
}

// terminalProcessEnv strips host NO_COLOR hints and applies terminal overrides cleanly.
func terminalProcessEnv(inherited, overrides []string) []string {
	overridden := make(map[string]struct{}, len(overrides))
	for _, entry := range overrides {
		if key := envKey(entry); key != "" {
			overridden[key] = struct{}{}
		}
	}
	env := make([]string, 0, len(inherited)+len(overrides))
	for _, entry := range inherited {
		key := envKey(entry)
		if key != "NO_COLOR" {
			if _, replaced := overridden[key]; !replaced {
				env = append(env, entry)
			}
		}
	}
	for _, entry := range overrides {
		if envKey(entry) != "NO_COLOR" {
			env = append(env, entry)
		}
	}
	return env
}

func envKey(entry string) string {
	key, _, found := strings.Cut(entry, "=")
	if !found {
		return ""
	}
	return strings.ToUpper(strings.TrimSpace(key))
}

func describeCommand(command string, args []string) string {
	return cmp.Or(strings.TrimSpace(command+" "+strings.Join(args, " ")), command)
}
