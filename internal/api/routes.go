package api

import (
	"context"
	"net/http"
	"time"
)

// healthPingTimeout bounds the database ping performed by /healthz.
const healthPingTimeout = 2 * time.Second

// routes builds the router. Patterns use the Go 1.22 method+path syntax of
// http.ServeMux, so no third-party router is needed.
func (a *api) routes() http.Handler {
	mux := http.NewServeMux()

	// Public.
	mux.HandleFunc("GET /healthz", a.handleHealthz)
	mux.HandleFunc("GET /api/v1/hello", a.handleHello)
	mux.HandleFunc("GET /api/v1/meta", a.handleMeta)
	// Rate-limited per client IP: the only unauthenticated writes.
	mux.HandleFunc("POST /api/v1/auth/register", a.rateLimitByIP(a.registerLimiter, a.handleRegister))
	mux.HandleFunc("POST /api/v1/auth/login", a.rateLimitByIP(a.loginLimiter, a.handleLogin))

	// Authenticated. Paths stay flat: no resource is nested under another.
	mux.Handle("POST /api/v1/auth/logout", a.requireAuth(http.HandlerFunc(a.handleLogout)))
	mux.Handle("GET /api/v1/me", a.requireAuth(http.HandlerFunc(a.handleMe)))

	mux.Handle("GET /api/v1/me/invitations", a.requireAuth(http.HandlerFunc(a.handleListMyInvitations)))

	mux.Handle("POST /api/v1/teams", a.requireAuth(http.HandlerFunc(a.handleCreateTeam)))
	mux.Handle("GET /api/v1/teams", a.requireAuth(http.HandlerFunc(a.handleListTeams)))
	mux.Handle("GET /api/v1/teams/{id}", a.requireAuth(http.HandlerFunc(a.handleGetTeam)))
	mux.Handle("PATCH /api/v1/teams/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateTeam)))
	mux.Handle("DELETE /api/v1/teams/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteTeam)))

	// Collections hang off their parent, one level deep; the individual
	// resources they contain live at a flat path.
	mux.Handle("POST /api/v1/teams/{team_id}/invitations", a.requireAuth(http.HandlerFunc(a.handleCreateInvitation)))
	mux.Handle("GET /api/v1/teams/{team_id}/invitations", a.requireAuth(http.HandlerFunc(a.handleListTeamInvitations)))
	mux.Handle("DELETE /api/v1/teams/{team_id}/members/{user_id}", a.requireAuth(http.HandlerFunc(a.handleDeleteTeamMember)))

	mux.Handle("POST /api/v1/invitations/{id}/accept", a.requireAuth(http.HandlerFunc(a.handleAcceptInvitation)))
	mux.Handle("POST /api/v1/invitations/{id}/reject", a.requireAuth(http.HandlerFunc(a.handleRejectInvitation)))
	mux.Handle("DELETE /api/v1/invitations/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteInvitation)))

	mux.Handle("POST /api/v1/teams/{team_id}/projects", a.requireAuth(http.HandlerFunc(a.handleCreateProject)))
	mux.Handle("GET /api/v1/teams/{team_id}/projects", a.requireAuth(http.HandlerFunc(a.handleListProjects)))
	mux.Handle("PUT /api/v1/teams/{team_id}/projects/order", a.requireAuth(http.HandlerFunc(a.handleReorderProjects)))

	mux.Handle("GET /api/v1/projects/{id}", a.requireAuth(http.HandlerFunc(a.handleGetProject)))
	mux.Handle("PATCH /api/v1/projects/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateProject)))
	mux.Handle("DELETE /api/v1/projects/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteProject)))
	mux.Handle("GET /api/v1/projects/{id}/access", a.requireAuth(http.HandlerFunc(a.handleListProjectAccess)))
	mux.Handle("PUT /api/v1/projects/{id}/access", a.requireAuth(http.HandlerFunc(a.handleSetProjectAccess)))

	mux.Handle("POST /api/v1/projects/{project_id}/folders", a.requireAuth(http.HandlerFunc(a.handleCreateFolder)))
	mux.Handle("GET /api/v1/projects/{project_id}/folders", a.requireAuth(http.HandlerFunc(a.handleListFolders)))

	// The order endpoint is scoped by its body: the siblings being ordered may
	// sit at the project root, and a null parent has no path form.
	mux.Handle("PUT /api/v1/folders/order", a.requireAuth(http.HandlerFunc(a.handleReorderFolders)))
	mux.Handle("PATCH /api/v1/folders/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateFolder)))
	mux.Handle("DELETE /api/v1/folders/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteFolder)))
	mux.Handle("POST /api/v1/folders/{id}/move", a.requireAuth(http.HandlerFunc(a.handleMoveFolder)))

	mux.Handle("POST /api/v1/projects/{project_id}/environments", a.requireAuth(http.HandlerFunc(a.handleCreateEnvironment)))
	mux.Handle("GET /api/v1/projects/{project_id}/environments", a.requireAuth(http.HandlerFunc(a.handleListEnvironments)))

	// Like folders/order, the reorder endpoints name their scope in the body.
	mux.Handle("PUT /api/v1/environments/order", a.requireAuth(http.HandlerFunc(a.handleReorderEnvironments)))
	mux.Handle("PATCH /api/v1/environments/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateEnvironment)))
	mux.Handle("DELETE /api/v1/environments/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteEnvironment)))

	mux.Handle("POST /api/v1/environments/{env_id}/variables", a.requireAuth(http.HandlerFunc(a.handleCreateVariable)))
	mux.Handle("GET /api/v1/environments/{env_id}/variables", a.requireAuth(http.HandlerFunc(a.handleListVariables)))

	mux.Handle("PUT /api/v1/variables/order", a.requireAuth(http.HandlerFunc(a.handleReorderVariables)))
	mux.Handle("PATCH /api/v1/variables/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateVariable)))
	mux.Handle("DELETE /api/v1/variables/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteVariable)))

	mux.Handle("POST /api/v1/projects/{project_id}/requests", a.requireAuth(http.HandlerFunc(a.handleCreateRequest)))
	mux.Handle("GET /api/v1/projects/{project_id}/requests", a.requireAuth(http.HandlerFunc(a.handleListRequests)))
	mux.Handle("GET /api/v1/projects/{project_id}/variable-keys", a.requireAuth(http.HandlerFunc(a.handleListVariableKeys)))

	// Body-scoped like folders/order: the folder may be the project root.
	mux.Handle("PUT /api/v1/requests/order", a.requireAuth(http.HandlerFunc(a.handleReorderRequests)))
	mux.Handle("GET /api/v1/requests/{id}", a.requireAuth(http.HandlerFunc(a.handleGetRequest)))
	mux.Handle("PATCH /api/v1/requests/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateRequest)))
	mux.Handle("DELETE /api/v1/requests/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteRequest)))
	mux.Handle("POST /api/v1/requests/{id}/move", a.requireAuth(http.HandlerFunc(a.handleMoveRequest)))

	// Two levels deep, which the convention otherwise avoids: this configures
	// one member's access across a whole team, so it belongs to neither the
	// member nor any single project on its own.
	mux.Handle("PUT /api/v1/teams/{team_id}/members/{user_id}/access", a.requireAuth(http.HandlerFunc(a.handleSetMemberAccess)))

	mux.Handle("POST /api/v1/projects/{project_id}/proxies", a.requireAuth(http.HandlerFunc(a.handleCreateProxy)))
	mux.Handle("GET /api/v1/projects/{project_id}/proxies", a.requireAuth(http.HandlerFunc(a.handleListProxies)))
	// Body-scoped like the other orders.
	mux.Handle("PUT /api/v1/proxies/order", a.requireAuth(http.HandlerFunc(a.handleReorderProxies)))
	mux.Handle("GET /api/v1/proxies/{id}", a.requireAuth(http.HandlerFunc(a.handleGetProxy)))
	mux.Handle("PATCH /api/v1/proxies/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateProxy)))
	mux.Handle("DELETE /api/v1/proxies/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteProxy)))

	mux.Handle("POST /api/v1/requests/{request_id}/examples", a.requireAuth(http.HandlerFunc(a.handleCreateExample)))
	mux.Handle("GET /api/v1/requests/{request_id}/examples", a.requireAuth(http.HandlerFunc(a.handleListExamples)))
	mux.Handle("PUT /api/v1/examples/order", a.requireAuth(http.HandlerFunc(a.handleReorderExamples)))
	mux.Handle("GET /api/v1/examples/{id}", a.requireAuth(http.HandlerFunc(a.handleGetExample)))
	mux.Handle("PATCH /api/v1/examples/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateExample)))
	mux.Handle("DELETE /api/v1/examples/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteExample)))

	// Webhook endpoints are managed here; the capturing itself happens only on
	// the capture hosts (withCapture), never on this router.
	mux.Handle("POST /api/v1/projects/{project_id}/webhooks", a.requireAuth(http.HandlerFunc(a.handleCreateWebhook)))
	mux.Handle("GET /api/v1/projects/{project_id}/webhooks", a.requireAuth(http.HandlerFunc(a.handleListWebhooks)))
	mux.Handle("GET /api/v1/webhooks/{id}", a.requireAuth(http.HandlerFunc(a.handleGetWebhook)))
	mux.Handle("PATCH /api/v1/webhooks/{id}", a.requireAuth(http.HandlerFunc(a.handleUpdateWebhook)))
	mux.Handle("DELETE /api/v1/webhooks/{id}", a.requireAuth(http.HandlerFunc(a.handleDeleteWebhook)))
	mux.Handle("GET /api/v1/webhooks/{id}/captures", a.requireAuth(http.HandlerFunc(a.handleListCaptures)))
	mux.Handle("DELETE /api/v1/webhooks/{id}/captures", a.requireAuth(http.HandlerFunc(a.handleClearCaptures)))
	// A WebSocket upgrade: the desktop app's tunnel for a live endpoint.
	mux.Handle("GET /api/v1/webhooks/{id}/tunnel", a.requireAuth(http.HandlerFunc(a.handleTunnel)))
	// Two levels deep, a documented exception: a capture id is only
	// meaningful within its endpoint, and the endpoint carries the access
	// check.
	mux.Handle("GET /api/v1/webhooks/{id}/captures/{capture_id}", a.requireAuth(http.HandlerFunc(a.handleGetCapture)))

	// App releases. Reads are public; the admin routes take RELEASE_TOKEN,
	// not a session. The upload is the one route exempt from the 2 MiB body
	// limit (it sets its own). download nests deeper than the convention
	// allows: a documented exception, the path is the asset's identity.
	mux.HandleFunc("POST "+releaseUploadPath, a.rateLimitByIP(a.releaseAdminLimiter, a.handlePublishRelease))
	mux.HandleFunc("DELETE /api/v1/admin/releases/{version}", a.rateLimitByIP(a.releaseAdminLimiter, a.handleYankRelease))
	mux.HandleFunc("GET /api/v1/releases", a.handleListReleases)
	mux.HandleFunc("GET /api/v1/releases/latest", a.handleLatestRelease)
	mux.HandleFunc("GET /api/v1/releases/{version}/download/{os}/{arch}",
		a.rateLimitByIP(a.releaseDownloadLimiter, a.handleDownloadRelease))

	// Admin dashboard: ADMIN_EMAILS sessions only, everyone else 404. The
	// page is static; its data comes from the JSON routes below.
	mux.HandleFunc("GET /dashboard", a.handleDashboard)
	mux.HandleFunc("GET /dashboard/{$}", a.handleDashboard)
	mux.HandleFunc("GET /dashboard/{file}", a.handleDashboard)
	mux.Handle("GET /api/v1/admin/stats", a.requireAdmin(a.handleAdminStats))
	mux.Handle("GET /api/v1/admin/users", a.requireAdmin(a.handleAdminUsers))
	mux.Handle("GET /api/v1/admin/projects", a.requireAdmin(a.handleAdminProjects))

	// Catch-all so unknown paths get the JSON error envelope instead of
	// ServeMux's plain-text 404.
	mux.HandleFunc("/", a.handleNotFound)

	apiHandler := chain(mux,
		a.recoverPanics,
		a.withCORS,
		a.logRequests,
		a.limitRequestBody,
	)

	// Capture hosts are switched off before any of the API middleware runs;
	// without HOOKS_DOMAINS this returns apiHandler as is.
	return a.withCapture(apiHandler)
}

// healthResponse is the /healthz body, with the version of the running binary.
type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
}

// handleHealthz reports server liveness, database reachability and the
// running version.
func (a *api) handleHealthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), healthPingTimeout)
	defer cancel()

	if err := a.pool.Ping(ctx); err != nil {
		a.logger.ErrorContext(r.Context(), "health check: database ping failed", errorAttr(err))
		a.writeError(w, r, http.StatusServiceUnavailable, codeUnavailable, messageDBUnready)
		return
	}

	a.writeJSON(w, r, http.StatusOK, healthResponse{Status: "ok", Version: a.build.Version})
}

// handleHello is the placeholder API endpoint used to verify routing end to end.
func (a *api) handleHello(w http.ResponseWriter, r *http.Request) {
	a.writeJSON(w, r, http.StatusOK, map[string]string{"message": "hello from ghostman"})
}

func (a *api) handleNotFound(w http.ResponseWriter, r *http.Request) {
	a.writeError(w, r, http.StatusNotFound, codeNotFound, "the requested resource was not found")
}
