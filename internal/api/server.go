package api

import (
	"compress/gzip"
	"context"
	"log/slog"
	"net"

	hertzserver "github.com/cloudwego/hertz/pkg/app/server"
	hertzconfig "github.com/cloudwego/hertz/pkg/common/config"
	hertzgzip "github.com/hertz-contrib/gzip"

	"denova/config"
	"denova/internal/api/sse"
	"denova/internal/app"
	"denova/internal/update"
)

// Release uploads need multipart overhead above the archive limit. Hertz spills
// large multipart files to disk; individual handlers enforce their content limits.
const maxRequestBodyBytes = int(update.MaxLocalArchiveBytes) + (1 << 20)

// Server owns the Hertz HTTP engine and its bound application runtime.
type Server struct {
	engine *hertzserver.Hertz
	app    *app.App
	port   string
	host   string
	access *remoteAccessGate
}

// NewServer constructs an HTTP server listening on the configured host and port.
func NewServer(application *app.App, port string) *Server {
	return newServer(application, port, nil)
}

// NewServerWithListener constructs an HTTP server using a pre-bound listener.
func NewServerWithListener(application *app.App, port string, listener net.Listener) *Server {
	return newServer(application, port, listener)
}

func newServer(application *app.App, port string, listener net.Listener) *Server {
	configureHertzLogging()
	host := config.HTTPListenHost(application.RemoteAccessConfig().AllowLANAccess)
	options := []hertzconfig.Option{
		hertzserver.WithHostPorts(host + ":" + port),
		hertzserver.WithMaxRequestBodySize(maxRequestBodyBytes),
	}
	if listener != nil {
		options = append(options, hertzserver.WithListener(listener))
	}
	h := hertzserver.Default(options...)
	streamShutdown, closeStreams := context.WithCancel(context.Background())
	h.OnShutdown = append(h.OnShutdown, func(context.Context) {
		slog.Info("http_server_shutdown_started")
		closeStreams()
	})
	accessGate := newRemoteAccessGate(application.RemoteAccessConfig, port)
	s := &Server{app: application, port: port, host: host, access: accessGate, engine: h}

	h.Use(sse.ShutdownMiddleware(streamShutdown), requestObservabilityMiddleware, corsMiddleware, accessGate.middleware, analyticsMiddleware(application))
	accessGate.registerRoutes(h)
	// Exclude every SSE route from gzip so browsers receive events as they arrive.
	h.Use(hertzgzip.Gzip(gzip.BestSpeed, hertzgzip.WithExcludedPathRegexes([]string{
		`^/api/.*/stream(?:\?.*)?$`,
		`^/api/(?:chat|interactive/chat|projects/[^/]+/(?:agent-chat/chat|events)|workspace/events)(?:\?.*)?$`,
	})))
	// Error envelopes must be correlated before gzip compresses the body.
	h.Use(errorEnvelopeMiddleware)
	s.registerRoutes(h)
	return s
}

// Run starts the HTTP server and blocks until shutdown.
func (s *Server) Run() {
	slog.InfoContext(context.Background(), "http_server_started", "host", s.host, "port", s.port)
	s.engine.Spin()
	slog.InfoContext(context.Background(), "http_server_stopped")
}

// EnableDesktopAccess grants the owned desktop transport access. Call once before serving.
func (s *Server) EnableDesktopAccess(token, origin string) {
	s.access.desktopToken, s.access.desktopOrigin = token, origin
}

// RunUntil serves HTTP until ctx is canceled, triggering graceful shutdown.
func (s *Server) RunUntil(ctx context.Context) {
	s.engine.SetCustomSignalWaiter(func(failures chan error) error {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failures:
			return err
		}
	})
	s.Run()
}
