package terminal

import (
	"bytes"
	"cmp"
	"crypto/rand"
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
	"time"

	shlex "github.com/anmitsu/go-shlex"
	"github.com/charmbracelet/x/xpty"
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
	ErrSessionExited         = errors.New("terminal session exited")
)

type CommandProfile struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Command string `json:"-"`
	Enabled bool   `json:"-"`
}

type Config struct {
	Enabled         bool
	Shell           string
	Commands        []CommandProfile
	MaxSessions     int
	ScrollbackBytes int
}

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
	out.MaxSessions = min(clampMin(out.MaxSessions, DefaultMaxSessions), MaxSessionsLimit)
	out.ScrollbackBytes = min(clampMin(out.ScrollbackBytes, DefaultScrollbackKB*1024), MaxScrollbackKB*1024)
	out.Shell = strings.TrimSpace(out.Shell)
	if out.Commands == nil {
		out.Commands = DefaultConfig().Commands
	} else {
		out.Commands = slices.Clone(out.Commands)
	}
	for i := range out.Commands {
		out.Commands[i].ID, out.Commands[i].Name, out.Commands[i].Command = strings.TrimSpace(out.Commands[i].ID), strings.TrimSpace(out.Commands[i].Name), strings.TrimSpace(out.Commands[i].Command)
	}
	return out
}

func clampMin(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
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
	result, seen := make([]CommandProfile, 0, len(commands)), make(map[string]bool, len(commands))
	for _, c := range commands {
		if c.Enabled && c.ID != "" && c.Name != "" && c.Command != "" && !seen[c.ID] {
			seen[c.ID] = true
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

	id, token := rand.Text(), rand.Text()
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
	if session, ok := m.sessions[id]; ok {
		return session, nil
	}
	return nil, ErrNotFound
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
	for _, session := range m.sessions {
		info := session.Info()
		if info.ProjectID != projectID {
			continue
		}
		if !info.Exited {
			m.mu.Unlock()
			return fmt.Errorf("%w: project_id=%s session_id=%s", ErrProjectSessionsActive, projectID, info.ID)
		}
		exited = append(exited, session)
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
	var candidates []Info
	for _, session := range m.sessions {
		if info := session.Info(); info.Exited && info.Attached == 0 {
			candidates = append(candidates, info)
		}
	}
	slices.SortFunc(candidates, func(a, b Info) int { return a.CreatedAt.Compare(b.CreatedAt) })
	for _, info := range candidates {
		if len(m.sessions) < limit {
			return
		}
		session := m.sessions[info.ID]
		m.removeSessionLocked(info.ID, session)
		session.Close()
		slog.Info("[terminal] evicted exited session", "id", info.ID)
	}
}

func (m *Manager) removeSessionLocked(id string, session *Session) {
	delete(m.sessions, id)
	if owner := session.OwnerTabID(); owner != "" && m.sessionsByOwner[owner] == id {
		delete(m.sessionsByOwner, owner)
	}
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
	overridden := make(map[string]bool, len(overrides))
	for _, entry := range overrides {
		if key := envKey(entry); key != "" {
			overridden[key] = true
		}
	}
	env := make([]string, 0, len(inherited)+len(overrides))
	for _, entry := range inherited {
		if key := envKey(entry); key != "NO_COLOR" && !overridden[key] {
			env = append(env, entry)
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
	if key, _, found := strings.Cut(entry, "="); found {
		return strings.ToUpper(strings.TrimSpace(key))
	}
	return ""
}

func describeCommand(command string, args []string) string {
	return cmp.Or(strings.TrimSpace(command+" "+strings.Join(args, " ")), command)
}

type Spec struct {
	OwnerTabID     string
	ProfileID      string
	Title          string
	Command        string
	Args           []string
	StartupCommand string
	Cwd            string
	Env            []string
	Cols           int
	Rows           int
	Workspace      string
	ProjectID      string
}

type Info struct {
	ID         string    `json:"id"`
	OwnerTabID string    `json:"owner_tab_id"`
	ProfileID  string    `json:"profile_id"`
	Title      string    `json:"title"`
	Command    string    `json:"command"`
	Args       []string  `json:"args"`
	Cwd        string    `json:"cwd"`
	Workspace  string    `json:"workspace"`
	ProjectID  string    `json:"project_id"`
	Cols       int       `json:"cols"`
	Rows       int       `json:"rows"`
	CreatedAt  time.Time `json:"created_at"`
	Attached   int       `json:"attached"`
	Exited     bool      `json:"exited"`
	ExitCode   int       `json:"exit_code"`
	ExitError  string    `json:"exit_error,omitempty"`
}

type subscriber struct {
	out    chan []byte
	closed bool
}

type scrollback struct {
	buf   []byte
	limit int
}

func newScrollback(limit int) *scrollback {
	limit = clampMin(limit, defaultScrollbackBytes)
	return &scrollback{buf: make([]byte, 0, min(limit, 32*1024)), limit: limit}
}

func (s *scrollback) append(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	if len(chunk) >= s.limit {
		s.buf = append(s.buf[:0], chunk[len(chunk)-s.limit:]...)
		return
	}
	if drop := len(s.buf) + len(chunk) - s.limit; drop > 0 {
		s.buf = append(s.buf[:0], s.buf[drop:]...)
	}
	s.buf = append(s.buf, chunk...)
}

func (s *scrollback) snapshot() []byte {
	if len(s.buf) == 0 {
		return nil
	}
	return bytes.Clone(s.buf)
}

// Session is a long-lived PTY process whose lifetime is independent of client connections.
type Session struct {
	id, token  string
	spec       Spec
	createdAt  time.Time
	pty        xpty.Pty
	cmd        *exec.Cmd
	mu         sync.Mutex
	history    *scrollback
	subs       map[*subscriber]struct{}
	cols, rows int
	exited     bool
	exitCode   int
	exitErr    string
	closed     bool
	outputDone bool
	exitedCh   chan struct{}
	closeOnce  sync.Once
	onTerminal func(*Session)
}

func newSession(id, token string, spec Spec, scrollbackBytes int, onTerminal func(*Session)) (*Session, error) {
	cols, rows := normalizeSize(spec.Cols, spec.Rows)
	termPty, err := xpty.NewPty(cols, rows)
	if err != nil {
		return nil, fmt.Errorf("open pty: %w", err)
	}
	cmd := exec.Command(spec.Command, spec.Args...)
	cmd.Dir, cmd.Env = spec.Cwd, terminalProcessEnv(os.Environ(), spec.Env)
	prepareCommandForPTY(cmd)
	if err := termPty.Start(cmd); err != nil {
		_ = termPty.Close()
		return nil, fmt.Errorf("start %q: %w", spec.Command, err)
	}
	preparePTYAfterStart(termPty)
	if startup := strings.TrimSpace(spec.StartupCommand); startup != "" {
		if _, err := termPty.Write([]byte(startup + "\r")); err != nil {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			_ = termPty.Close()
			return nil, fmt.Errorf("enter startup command: %w", err)
		}
	}
	s := &Session{
		id: id, token: token, spec: spec, createdAt: time.Now(),
		pty: termPty, cmd: cmd, history: newScrollback(scrollbackBytes),
		subs: map[*subscriber]struct{}{}, cols: cols, rows: rows,
		exitedCh: make(chan struct{}), onTerminal: onTerminal,
	}
	slog.Info("[terminal] session started", "id", s.id, "profile", spec.ProfileID, "command", spec.Command, "cwd", spec.Cwd, "cols", cols, "rows", rows)
	go s.pumpOutput()
	go s.waitProcess()
	return s, nil
}

func (s *Session) ID() string              { return s.id }
func (s *Session) OwnerTabID() string      { return s.spec.OwnerTabID }
func (s *Session) Token() string           { return s.token }
func (s *Session) Exited() <-chan struct{} { return s.exitedCh }
func (s *Session) ExitStatus() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.exitErr
}

func (s *Session) Info() Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Info{
		ID: s.id, OwnerTabID: s.spec.OwnerTabID, ProfileID: s.spec.ProfileID,
		Title: s.spec.Title, Command: s.spec.Command, Args: slices.Clone(s.spec.Args),
		Cwd: s.spec.Cwd, Workspace: s.spec.Workspace, ProjectID: s.spec.ProjectID,
		Cols: s.cols, Rows: s.rows, CreatedAt: s.createdAt, Attached: len(s.subs),
		Exited: s.exited, ExitCode: s.exitCode, ExitError: s.exitErr,
	}
}

func (s *Session) Write(data []byte) error {
	s.mu.Lock()
	exited := s.exited || s.closed
	s.mu.Unlock()
	if exited {
		return ErrSessionExited
	}
	if _, err := s.pty.Write(data); err != nil {
		return fmt.Errorf("write pty: %w", err)
	}
	return nil
}

func (s *Session) Resize(cols, rows int) error {
	cols, rows = normalizeSize(cols, rows)
	s.mu.Lock()
	if s.exited || s.closed {
		s.mu.Unlock()
		return ErrSessionExited
	}
	unchanged := s.cols == cols && s.rows == rows
	s.cols, s.rows = cols, rows
	s.mu.Unlock()
	if unchanged {
		return nil
	}
	if err := s.pty.Resize(cols, rows); err != nil {
		return fmt.Errorf("resize pty: %w", err)
	}
	return nil
}

func (s *Session) Attach(queueSize int) (history []byte, out <-chan []byte, detach func()) {
	sub := &subscriber{out: make(chan []byte, clampMin(queueSize, defaultSubscriberQueue))}
	s.mu.Lock()
	history = s.history.snapshot()
	if s.closed || (s.exited && s.outputDone) {
		s.mu.Unlock()
		close(sub.out)
		return history, sub.out, func() {}
	}
	s.subs[sub] = struct{}{}
	attached := len(s.subs)
	s.mu.Unlock()
	slog.Info("[terminal] client attached", "id", s.id, "attached", attached, "history_bytes", len(history))
	return history, sub.out, func() { s.detach(sub) }
}

func (s *Session) detach(sub *subscriber) {
	s.mu.Lock()
	if _, ok := s.subs[sub]; ok {
		delete(s.subs, sub)
		if !sub.closed {
			sub.closed = true
			close(sub.out)
		}
	}
	attached := len(s.subs)
	s.mu.Unlock()
	slog.Info("[terminal] client detached", "id", s.id, "attached", attached)
}

func (s *Session) pumpOutput() {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("[terminal] output pump panic recovered", "id", s.id, "panic", recovered)
		}
		s.mu.Lock()
		s.outputDone = true
		var subs []*subscriber
		if s.exited {
			subs = s.takeSubscribersLocked()
		}
		s.mu.Unlock()
		closeSubscribers(subs)
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := s.pty.Read(buf)
		if n > 0 {
			s.broadcast(bytes.Clone(buf[:n]))
		}
		if err != nil {
			slog.Info("[terminal] output pump finished", "id", s.id, "err", err)
			return
		}
	}
}

func (s *Session) broadcast(chunk []byte) {
	var lagging []*subscriber
	s.mu.Lock()
	s.history.append(chunk)
	for sub := range s.subs {
		if sub.closed {
			continue
		}
		select {
		case sub.out <- chunk:
		default:
			lagging = append(lagging, sub)
		}
	}
	for _, sub := range lagging {
		delete(s.subs, sub)
		sub.closed = true
		close(sub.out)
	}
	s.mu.Unlock()
	for _, sub := range lagging {
		slog.Info("[terminal] dropped lagging subscriber", "id", s.id, "queue", cap(sub.out))
	}
}

func (s *Session) waitProcess() {
	defer func() {
		if recovered := recover(); recovered != nil {
			slog.Error("[terminal] wait panic recovered", "id", s.id, "panic", recovered)
		}
	}()
	err := s.cmd.Wait()
	code, message := 0, ""
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	default:
		code, message = -1, err.Error()
	}
	s.mu.Lock()
	s.exited, s.exitCode, s.exitErr = true, code, message
	close(s.exitedCh)
	var subs []*subscriber
	if s.outputDone {
		subs = s.takeSubscribersLocked()
	}
	s.mu.Unlock()
	closeSubscribers(subs)
	slog.Info("[terminal] process exited", "id", s.id, "code", code, "err", message)
	finishPTYAfterWait(s.pty)
	if s.onTerminal != nil {
		s.onTerminal(s)
	}
}

func (s *Session) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		subs, exited := s.takeSubscribersLocked(), s.exited
		s.mu.Unlock()
		if !exited && s.cmd.Process != nil {
			if err := s.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				slog.Error("[terminal] kill process failed", "id", s.id, "err", err)
			}
		}
		if err := s.pty.Close(); err != nil {
			slog.Error("[terminal] close pty failed", "id", s.id, "err", err)
		}
		closeSubscribers(subs)
		slog.Info("[terminal] session closed", "id", s.id)
	})
}

func (s *Session) takeSubscribersLocked() []*subscriber {
	subs := make([]*subscriber, 0, len(s.subs))
	for sub := range s.subs {
		if !sub.closed {
			sub.closed = true
			subs = append(subs, sub)
		}
	}
	s.subs = map[*subscriber]struct{}{}
	return subs
}

func closeSubscribers(subs []*subscriber) {
	for _, sub := range subs {
		close(sub.out)
	}
}

func normalizeSize(cols, rows int) (int, int) {
	return max(minCols, min(maxCols, clampMin(cols, defaultCols))), max(minRows, min(maxRows, clampMin(rows, defaultRows)))
}
