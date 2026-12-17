// Package api holds the HTTP layer: server construction, routing, middleware
// and the JSON request/response helpers.
package api

import (
	"crypto/sha256"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/komiljonov/ghostman/internal/authz"
	"github.com/komiljonov/ghostman/internal/config"
	"github.com/komiljonov/ghostman/internal/ratelimit"
)

// Server timeouts. ReadHeaderTimeout in particular guards against slowloris.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 1 << 20 // 1 MiB
)

// BuildInfo identifies the running binary. The values are stamped into
// package main at link time by `task build-linux`; a plain `go run` leaves
// the defaults.
type BuildInfo struct {
	Version   string
	BuildTime string
}

// api carries the dependencies shared by all handlers. The pool is kept
// separately from the store because /healthz pings the connection itself.
type api struct {
	logger *slog.Logger
	pool   *pgxpool.Pool
	store  Store
	authz  *authz.Checker
	build  BuildInfo

	// hooksDomains are the webhook capture domains, first = default. Empty
	// means no capture routing is mounted.
	hooksDomains []string

	// Rate limiters. nil disables a limiter, which handler tests rely on.
	loginLimiter    *ratelimit.Limiter // per client IP
	registerLimiter *ratelimit.Limiter // per client IP
	captureLimiter  *ratelimit.Limiter // per webhook slug

	// App releases (releases.go). releaseTokenHash is the SHA-256 of
	// RELEASE_TOKEN; nil, or an empty releasesDir, turns publishing off.
	releasesDir            string
	releaseTokenHash       []byte
	releaseAdminLimiter    *ratelimit.Limiter // per client IP
	releaseDownloadLimiter *ratelimit.Limiter // per client IP
	// releaseUploadLimit overrides maxReleaseUpload when non-zero (tests).
	releaseUploadLimit int64

	// Admin dashboard (admin.go). adminEmails is ADMIN_EMAILS as a set;
	// empty turns the dashboard off. activity records last-active times; nil
	// records nothing (handler tests).
	adminEmails map[string]struct{}
	analyticsTZ string
	activity    *activityTracker

	// tunnels is the in-memory registry of connected desktop apps, one per
	// live endpoint. nil means no tunnel is ever connected.
	tunnels *tunnelHub
}

// NewServer builds a fully configured *http.Server. The caller owns its
// lifecycle (ListenAndServe and Shutdown).
func NewServer(cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool, store Store, build BuildInfo) *http.Server {
	a := &api{
		logger: logger,
		pool:   pool,
		store:  store,
		authz:  authz.New(store),
		build:  build,

		hooksDomains: cfg.HooksDomains,

		loginLimiter:    ratelimit.PerMinute(authAttemptsPerMinute, authAttemptsBurst),
		registerLimiter: ratelimit.PerMinute(authAttemptsPerMinute, authAttemptsBurst),
		captureLimiter:  ratelimit.New(captureRequestsPerSecond, captureRequestsBurst),

		tunnels: newTunnelHub(logger),

		releasesDir:            cfg.ReleasesDir,
		releaseAdminLimiter:    ratelimit.PerMinute(releaseAdminPerMinute, releaseAdminBurst),
		releaseDownloadLimiter: ratelimit.PerMinute(releaseDownloadPerMinute, releaseDownloadBurst),
	}
	a.adminEmails = make(map[string]struct{}, len(cfg.AdminEmails))
	for _, email := range cfg.AdminEmails {
		a.adminEmails[email] = struct{}{}
	}
	a.analyticsTZ = cfg.AnalyticsTZ
	if tracker, err := newActivityTracker(store, logger, cfg.AnalyticsTZ); err != nil {
		// Load validated the zone, so this means a broken zone database.
		logger.Error("activity tracking disabled: loading ANALYTICS_TZ", errorAttr(err))
	} else {
		a.activity = tracker
		a.authz.OnProjectAccess(tracker.touchProject)
	}

	if cfg.ReleaseToken != "" {
		hash := sha256.Sum256([]byte(cfg.ReleaseToken))
		a.releaseTokenHash = hash[:]
	}

	srv := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           a.routes(),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		// Route net/http's own error output (bad TLS handshakes, malformed
		// requests) into slog instead of the standard logger.
		ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}

	// Shutdown does not track hijacked connections, so tunnels are closed
	// here.
	srv.RegisterOnShutdown(a.tunnels.closeAll)

	return srv
}

// errorAttr keeps error logging consistent across handlers.
func errorAttr(err error) slog.Attr {
	return slog.Any("error", err)
}
