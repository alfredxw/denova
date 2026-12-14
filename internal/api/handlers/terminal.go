package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	hertzapp "github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"
	"github.com/hertz-contrib/websocket"

	projectdomain "denova/internal/project"
	"denova/internal/terminal"
)

var terminalUpgrader = websocket.HertzUpgrader{ReadBufferSize: 16 * 1024, WriteBufferSize: 16 * 1024, CheckOrigin: allowedTerminalOrigin}

const terminalWriteWait = 30 * time.Second

type terminalSessionResponse struct {
	terminal.Info
	Token string `json:"token"`
}

func (h *Handlers) withTerminal(fn func(context.Context, *hertzapp.RequestContext, *terminal.Manager)) hertzapp.HandlerFunc {
	return func(ctx context.Context, c *hertzapp.RequestContext) {
		if mgr := h.app.Terminals(); mgr == nil {
			writeErrorKey(c, 503, "api.terminal.disabled")
		} else {
			fn(ctx, c, mgr)
		}
	}
}

func (h *Handlers) registerTerminalRoutes(api, projects *route.RouterGroup) {
	projects.POST("/terminal/sessions", scoped(func(ctx context.Context, c *hertzapp.RequestContext, scope projectdomain.Layout) {
		h.withTerminal(func(ctx context.Context, c *hertzapp.RequestContext, mgr *terminal.Manager) {
			var req struct {
				OwnerTabID string `json:"owner_tab_id"`
				ProfileID  string `json:"profile_id"`
				Title      string `json:"title"`
				Cols       int    `json:"cols"`
				Rows       int    `json:"rows"`
			}
			if c.BindAndValidate(&req) != nil || strings.TrimSpace(req.OwnerTabID) == "" {
				writeErrorKey(c, 400, "api.common.invalidBody")
				return
			}
			profileID := strings.TrimSpace(req.ProfileID)
			cmd, err := mgr.ResolveStartupCommand(profileID)
			if err != nil {
				writeTerminalError(ctx, c, err)
				return
			}
			if sess, err := mgr.Create(terminal.Spec{
				OwnerTabID: strings.TrimSpace(req.OwnerTabID), ProfileID: profileID, Title: strings.TrimSpace(req.Title),
				StartupCommand: cmd, Cwd: scope.ContentRoot, Cols: req.Cols, Rows: req.Rows,
				Workspace: scope.ContentRoot, ProjectID: scope.ProjectID,
			}); err != nil {
				writeTerminalError(ctx, c, err)
			} else {
				writeJSON(c, 200, terminalSessionResponse{sess.Info(), sess.Token()})
			}
		})(ctx, c)
	}))
	api.GET("/terminal/sessions", h.withTerminal(func(_ context.Context, c *hertzapp.RequestContext, mgr *terminal.Manager) {
		cfg, infos := mgr.Config(), mgr.List()
		sessions := make([]terminalSessionResponse, 0, len(infos))
		for _, info := range infos {
			if sess, err := mgr.Get(info.ID); err == nil {
				sessions = append(sessions, terminalSessionResponse{info, sess.Token()})
			}
		}
		writeJSON(c, 200, map[string]any{
			"enabled": cfg.Enabled, "shell": mgr.ResolveShell(), "commands": mgr.AvailableCommands(),
			"default_cwd": h.app.TerminalDefaultCwd(), "max_sessions": cfg.MaxSessions,
			"sessions": sessions, "scrollback_kb": cfg.ScrollbackBytes / 1024,
		})
	}))
	api.DELETE("/terminal/sessions/:id", h.withTerminal(func(ctx context.Context, c *hertzapp.RequestContext, mgr *terminal.Manager) {
		id := c.Param("id")
		if err := mgr.Close(id); errors.Is(err, terminal.ErrNotFound) {
			writeJSON(c, 200, map[string]any{"id": id, "closed": false})
		} else if err != nil {
			writeTerminalError(ctx, c, err)
		} else {
			writeJSON(c, 200, map[string]any{"id": id, "closed": true})
		}
	}))
	api.GET("/terminal/sessions/:id/attach", h.withTerminal(func(ctx context.Context, c *hertzapp.RequestContext, mgr *terminal.Manager) {
		id := c.Param("id")
		sess, err := mgr.Get(id)
		if err != nil {
			writeTerminalError(ctx, c, err)
			return
		}
		if token := strings.TrimSpace(c.Query("token")); token == "" || token != sess.Token() {
			slog.InfoContext(ctx, fmt.Sprintf("[terminal] attach rejected id=%s reason=token_mismatch", id))
			writeErrorKey(c, 403, "api.terminal.tokenInvalid")
			return
		}
		if err := terminalUpgrader.Upgrade(c, func(conn *websocket.Conn) { serveTerminalSocket(ctx, sess, conn, 0) }); err != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[terminal] websocket upgrade failed id=%s err=%v", id, err))
		}
	}))
}

type terminalSocket interface {
	Close() error
	ReadMessage() (int, []byte, error)
	SetWriteDeadline(time.Time) error
	WriteMessage(int, []byte) error
}

// serveTerminalSocket relays terminal data bidirectionally over one WebSocket:
// binary frames carry raw PTY bytes; text frames carry JSON control messages.
func serveTerminalSocket(ctx context.Context, sess *terminal.Session, conn terminalSocket, subscriberQueue int) {
	done, writes := make(chan struct{}), make(chan func() error, 64)
	var closeOnce sync.Once
	closeSocket := func() { closeOnce.Do(func() { close(done); _ = conn.Close() }) }
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(ctx, fmt.Sprintf("[terminal] socket panic recovered id=%s err=%v", sess.ID(), r))
		}
		closeSocket()
	}()

	history, output, detach := sess.Attach(subscriberQueue)
	defer detach()

	// Single writer goroutine: WebSockets forbid concurrent writes.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[terminal] writer panic recovered id=%s err=%v", sess.ID(), r))
			}
			closeSocket()
		}()
		for {
			select {
			case <-done:
				return
			case write := <-writes:
				if err := write(); err != nil {
					slog.ErrorContext(ctx, fmt.Sprintf("[terminal] write failed id=%s err=%v", sess.ID(), err))
					return
				}
			}
		}
	}()

	writeFrame := func(msgType int, payload []byte) bool {
		write := func() error {
			_ = conn.SetWriteDeadline(time.Now().Add(terminalWriteWait))
			return conn.WriteMessage(msgType, payload)
		}
		select {
		case <-done:
			return false
		case writes <- write:
			return true
		default:
			slog.InfoContext(ctx, fmt.Sprintf("[terminal] write queue saturated, closing socket id=%s", sess.ID()))
			closeSocket()
			return false
		}
	}
	writeControl := func(msg map[string]any) bool {
		payload, err := json.Marshal(msg)
		return err != nil || writeFrame(websocket.TextMessage, payload)
	}
	writePTY := func(data []byte) {
		if err := sess.Write(data); err != nil {
			writeControl(map[string]any{"type": "error", "error": err.Error()})
		}
	}

	if len(history) > 0 {
		writeFrame(websocket.BinaryMessage, history)
	}
	writeControl(map[string]any{"type": "ready", "session": sess.Info()})

	// Output relay goroutine: PTY output -> WebSocket.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.ErrorContext(ctx, fmt.Sprintf("[terminal] output relay panic recovered id=%s err=%v", sess.ID(), r))
			}
		}()
		for {
			select {
			case <-done:
				return
			case chunk, ok := <-output:
				if !ok {
					select {
					case <-sess.Exited():
						code, msg := sess.ExitStatus()
						writeControl(map[string]any{"type": "exit", "code": code, "error": msg})
					default:
						closeSocket()
					}
					return
				}
				if !writeFrame(websocket.BinaryMessage, chunk) {
					return
				}
			}
		}
	}()

	for {
		msgType, payload, err := conn.ReadMessage()
		if err != nil {
			return
		}
		if msgType == websocket.BinaryMessage {
			writePTY(payload)
			continue
		}
		var msg struct {
			Type string `json:"type"`
			Data string `json:"data,omitempty"`
			Cols int    `json:"cols,omitempty"`
			Rows int    `json:"rows,omitempty"`
		}
		if msgType != websocket.TextMessage || json.Unmarshal(payload, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "input":
			writePTY([]byte(msg.Data))
		case "resize":
			if err := sess.Resize(msg.Cols, msg.Rows); err != nil && !errors.Is(err, terminal.ErrSessionExited) {
				slog.ErrorContext(ctx, fmt.Sprintf("[terminal] resize failed id=%s err=%v", sess.ID(), err))
			}
		case "ping":
			writeControl(map[string]any{"type": "pong"})
		}
	}
}

var terminalErrRules = []errRule{
	{503, "api.terminal.disabled", []error{terminal.ErrDisabled}},
	{404, "api.terminal.notFound", []error{terminal.ErrNotFound}},
	{429, "api.terminal.tooMany", []error{terminal.ErrTooManySessions}},
	{409, "api.terminal.ownerConflict", []error{terminal.ErrOwnerConflict}},
	{400, "api.terminal.invalidProfile", []error{terminal.ErrInvalidProfile}},
	{400, "api.terminal.invalidLaunchCommand", []error{terminal.ErrInvalidLaunchCommand}},
}

func writeTerminalError(ctx context.Context, c *hertzapp.RequestContext, err error) {
	if !writeErrRules(c, err, terminalErrRules) {
		slog.ErrorContext(ctx, fmt.Sprintf("[terminal] request failed err=%v", err))
		writeError(c, 500, err.Error())
	}
}

func allowedTerminalOrigin(c *hertzapp.RequestContext) bool {
	origin := strings.TrimSpace(string(c.Request.Header.Peek("Origin")))
	if origin == "" {
		return true
	}
	host := strings.TrimSpace(string(c.Request.Header.Peek("Host")))
	if strings.EqualFold(origin, "http://"+host) || strings.EqualFold(origin, "https://"+host) {
		return true
	}
	lowered := strings.ToLower(origin)
	for _, prefix := range []string{"http://localhost:", "http://127.0.0.1:", "https://localhost:", "https://127.0.0.1:"} {
		if strings.HasPrefix(lowered, prefix) {
			return true
		}
	}
	return false
}
