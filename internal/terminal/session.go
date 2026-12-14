package terminal

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/xpty"
)

var ErrSessionExited = errors.New("terminal session exited")

// Spec describes how to launch one terminal session.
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

// Info is the read-only session snapshot returned to callers.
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
	if limit <= 0 {
		limit = defaultScrollbackBytes
	}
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
	cmd.Dir = spec.Cwd
	cmd.Env = terminalProcessEnv(os.Environ(), spec.Env)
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

func (s *Session) ID() string         { return s.id }
func (s *Session) OwnerTabID() string { return s.spec.OwnerTabID }
func (s *Session) Token() string      { return s.token }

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
	if queueSize <= 0 {
		queueSize = defaultSubscriberQueue
	}
	sub := &subscriber{out: make(chan []byte, queueSize)}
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

func (s *Session) Exited() <-chan struct{} { return s.exitedCh }

func (s *Session) ExitStatus() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitCode, s.exitErr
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
		subs := s.takeSubscribersLocked()
		exited := s.exited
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

func clampDim(v, def, lo, hi int) int {
	if v <= 0 {
		return def
	}
	return max(lo, min(hi, v))
}

func normalizeSize(cols, rows int) (int, int) {
	return clampDim(cols, defaultCols, minCols, maxCols), clampDim(rows, defaultRows, minRows, maxRows)
}
