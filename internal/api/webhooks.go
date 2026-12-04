package api

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/komiljonov/ghostman/internal/db"
)

// Webhook endpoints are managed per project like folders: anyone who can
// reach the project may create, configure and delete them and read their
// captures. Capturing itself happens on a separate host (capture.go).

const (
	// maxWebhooksPerProject is the endpoint quota per project.
	maxWebhooksPerProject = 20

	// Bounds matching the webhook_endpoints CHECK constraints.
	minWebhookNameLength = 1
	maxWebhookNameLength = 100
	minRespStatus        = 100
	maxRespStatus        = 599
	maxRespBodyLength    = 65536

	// Paging of the capture list.
	defaultCapturePage = 100
	maxCapturePage     = 100

	// slugAttempts bounds retries after a (vanishingly unlikely) collision.
	slugAttempts = 5

	// Endpoint modes (webhook_endpoints_mode): static answers every capture
	// with the configured response; live forwards it through the endpoint's
	// tunnel when one is connected (tunnel.go).
	webhookModeStatic = "static"
	webhookModeLive   = "live"
)

type webhookCreateRequest struct {
	Name   string  `json:"name"`
	Domain *string `json:"domain"`
}

// webhookUpdateRequest is a partial update: an absent (or null) field keeps
// its current value. resp_headers is decoded raw for the row validator.
type webhookUpdateRequest struct {
	Name        *string         `json:"name"`
	Domain      *string         `json:"domain"`
	RespStatus  *int32          `json:"resp_status"`
	RespHeaders json.RawMessage `json:"resp_headers"`
	RespBody    *string         `json:"resp_body"`
	Mode        *string         `json:"mode"`
}

// webhookSummaryResponse is one entry of a project's endpoint list.
type webhookSummaryResponse struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Slug       string    `json:"slug"`
	Domain     string    `json:"domain"`
	RespStatus int32     `json:"resp_status"`
	Mode       string    `json:"mode"`
	CreatedAt  time.Time `json:"created_at"`
}

// webhookResponse is the full endpoint, response configuration included.
// domain is returned as stored, even if it is no longer a configured domain:
// the client falls back to the default for display.
type webhookResponse struct {
	ID          string          `json:"id"`
	ProjectID   string          `json:"project_id"`
	Name        string          `json:"name"`
	Slug        string          `json:"slug"`
	Domain      string          `json:"domain"`
	RespStatus  int32           `json:"resp_status"`
	RespHeaders json.RawMessage `json:"resp_headers"`
	RespBody    string          `json:"resp_body"`
	Mode        string          `json:"mode"`
	// TunnelConnected is a registry lookup: a desktop app holds the
	// endpoint's tunnel right now.
	TunnelConnected bool      `json:"tunnel_connected"`
	CreatedBy       string    `json:"created_by"`
	CreatedAt       time.Time `json:"created_at"`
}

// captureSummaryResponse is one entry of the capture poll: no headers, no
// bodies. The timing fields are the list chips, taken from capture_timings;
// each is null when it was not measured (older captures, no tunnel reply).
type captureSummaryResponse struct {
	ID            int64     `json:"id"`
	Method        string    `json:"method"`
	Path          string    `json:"path"`
	Query         string    `json:"query"`
	ContentType   string    `json:"content_type"`
	BodySize      int32     `json:"body_size"`
	BodyTruncated bool      `json:"body_truncated"`
	SourceIP      string    `json:"source_ip"`
	ReceivedAt    time.Time `json:"received_at"`

	RespondedVia string   `json:"responded_via"`
	RespStatus   *int32   `json:"resp_status"`
	TotalMs      *float64 `json:"total_ms"`
	TunnelMs     *float64 `json:"tunnel_ms"`
	WaitMs       *float64 `json:"wait_ms"`
}

// captureResponse is one full capture: the request, and the snapshot of the
// response actually sent. The []byte bodies are base64 in JSON (null when
// empty); capture_timings is the stored object as is.
type captureResponse struct {
	captureSummaryResponse

	Headers json.RawMessage `json:"headers"`
	Body    []byte          `json:"body"`

	RespHeaders    json.RawMessage `json:"resp_headers"`
	RespBody       []byte          `json:"resp_body"`
	RespBodySize   int32           `json:"resp_body_size"`
	RespTruncated  bool            `json:"resp_truncated"`
	CaptureTimings json.RawMessage `json:"capture_timings"`
}

// metaResponse tells clients what this server offers.
type metaResponse struct {
	// HooksDomains is ordered; the first is the default. Empty: capture off.
	HooksDomains []string `json:"hooks_domains"`
}

func (a *api) newWebhookResponse(endpoint db.WebhookEndpoint) webhookResponse {
	return webhookResponse{
		ID:          endpoint.ID.String(),
		ProjectID:   endpoint.ProjectID.String(),
		Name:        endpoint.Name,
		Slug:        endpoint.Slug,
		Domain:      endpoint.Domain,
		RespStatus:  endpoint.RespStatus,
		RespHeaders: endpoint.RespHeaders,
		RespBody:    endpoint.RespBody,
		Mode:        endpoint.Mode,

		TunnelConnected: a.tunnels.connected(endpoint.ID),

		CreatedBy: endpoint.CreatedBy.String(),
		CreatedAt: endpoint.CreatedAt,
	}
}

// handleMeta is public: the capture domains, in order.
func (a *api) handleMeta(w http.ResponseWriter, r *http.Request) {
	domains := a.hooksDomains
	if domains == nil {
		domains = []string{}
	}
	a.writeJSON(w, r, http.StatusOK, metaResponse{HooksDomains: domains})
}

// handleCreateWebhook creates an endpoint with a random slug.
func (a *api) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	user, ok := a.authenticatedUser(w, r)
	if !ok {
		return
	}

	projectID, ok := a.pathUUID(w, r, "project_id")
	if !ok {
		return
	}

	if _, err := a.authz.RequireProjectAccess(r.Context(), projectID, user.ID); err != nil {
		a.writeAuthzError(w, r, err)
		return
	}

	if len(a.hooksDomains) == 0 {
		a.writeError(w, r, http.StatusConflict, codeConflict, messageHooksNotConfigured)
		return
	}

	var req webhookCreateRequest
	if err := readJSON(w, r, &req); err != nil {
		a.writeBodyError(w, r, err)
		return
	}

	name, err := validateName(req.Name, minWebhookNameLength, maxWebhookNameLength)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}

	domain, err := a.validateWebhookDomain(req.Domain)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}

	for attempt := 1; ; attempt++ {
		slug, slugErr := newWebhookSlug()
		if slugErr != nil {
			a.serverError(w, r, slugErr)
			return
		}

		endpoint, createErr := a.store.CreateWebhookEndpointWithQuota(r.Context(), db.CreateWebhookEndpointParams{
			ProjectID: projectID,
			Name:      name,
			Slug:      slug,
			Domain:    domain,
			CreatedBy: user.ID,
		}, maxWebhooksPerProject)

		switch {
		case createErr == nil:
			a.writeJSON(w, r, http.StatusCreated, a.newWebhookResponse(endpoint))
			return

		case errors.Is(createErr, db.ErrWebhookQuota):
			a.writeError(w, r, http.StatusConflict, codeConflict,
				fmt.Sprintf("a project can have at most %d webhook endpoints", maxWebhooksPerProject))
			return

		case db.IsWebhookSlugCollision(createErr) && attempt < slugAttempts:
			continue

		default:
			a.serverError(w, r, createErr)
			return
		}
	}
}

// handleListWebhooks lists a project's endpoints, oldest first.
func (a *api) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	user, ok := a.authenticatedUser(w, r)
	if !ok {
		return
	}

	projectID, ok := a.pathUUID(w, r, "project_id")
	if !ok {
		return
	}

	if _, err := a.authz.RequireProjectAccess(r.Context(), projectID, user.ID); err != nil {
		a.writeAuthzError(w, r, err)
		return
	}

	rows, err := a.store.ListWebhookEndpointsByProject(r.Context(), projectID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	endpoints := make([]webhookSummaryResponse, 0, len(rows))
	for _, endpoint := range rows {
		endpoints = append(endpoints, webhookSummaryResponse{
			ID:         endpoint.ID.String(),
			Name:       endpoint.Name,
			Slug:       endpoint.Slug,
			Domain:     endpoint.Domain,
			RespStatus: endpoint.RespStatus,
			Mode:       endpoint.Mode,
			CreatedAt:  endpoint.CreatedAt,
		})
	}

	a.writeJSON(w, r, http.StatusOK, endpoints)
}

// handleGetWebhook returns one endpoint with its response configuration.
func (a *api) handleGetWebhook(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	a.writeJSON(w, r, http.StatusOK, a.newWebhookResponse(endpoint))
}

// handleUpdateWebhook applies a partial update to an endpoint.
func (a *api) handleUpdateWebhook(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	var req webhookUpdateRequest
	if err := readJSON(w, r, &req); err != nil {
		a.writeBodyError(w, r, err)
		return
	}

	params := db.UpdateWebhookEndpointParams{ID: endpoint.ID, RespStatus: req.RespStatus, RespBody: req.RespBody, Mode: req.Mode}

	var err error
	if params.RespHeaders, err = parseKeyValueRows(req.RespHeaders, "resp_headers"); err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}

	if req.Name == nil && req.Domain == nil && req.RespStatus == nil && params.RespHeaders == nil && req.RespBody == nil && req.Mode == nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			"provide at least one of name, domain, resp_status, resp_headers, resp_body or mode")
		return
	}

	if req.Mode != nil && *req.Mode != webhookModeStatic && *req.Mode != webhookModeLive {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			fmt.Sprintf("mode must be %q or %q", webhookModeStatic, webhookModeLive))
		return
	}

	if req.Name != nil {
		name, nameErr := validateName(*req.Name, minWebhookNameLength, maxWebhookNameLength)
		if nameErr != nil {
			a.writeError(w, r, http.StatusBadRequest, codeBadRequest, nameErr.Error())
			return
		}
		params.Name = &name
	}

	if req.Domain != nil {
		domain, domainErr := a.validateWebhookDomain(req.Domain)
		if domainErr != nil {
			a.writeError(w, r, http.StatusBadRequest, codeBadRequest, domainErr.Error())
			return
		}
		params.Domain = &domain
	}

	if req.RespStatus != nil && (*req.RespStatus < minRespStatus || *req.RespStatus > maxRespStatus) {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			fmt.Sprintf("resp_status must be between %d and %d", minRespStatus, maxRespStatus))
		return
	}

	if req.RespBody != nil && utf8.RuneCountInString(*req.RespBody) > maxRespBodyLength {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			fmt.Sprintf("resp_body must be at most %d characters", maxRespBodyLength))
		return
	}

	updated, err := a.store.UpdateWebhookEndpoint(r.Context(), params)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.writeError(w, r, http.StatusNotFound, codeNotFound, messageWebhookNotFound)
			return
		}
		a.serverError(w, r, err)
		return
	}

	// Leaving live mode ends the tunnel now rather than at its next re-check.
	if updated.Mode != webhookModeLive {
		a.tunnels.closeEndpoint(updated.ID, closeTunnelNotLive, "endpoint is not in live mode")
	}

	a.writeJSON(w, r, http.StatusOK, a.newWebhookResponse(updated))
}

// handleDeleteWebhook deletes an endpoint and, by cascade, its captures. Its
// slug stops capturing at once.
func (a *api) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	if err := a.store.DeleteWebhookEndpoint(r.Context(), endpoint.ID); err != nil {
		a.serverError(w, r, err)
		return
	}
	a.tunnels.closeEndpoint(endpoint.ID, closeTunnelDeleted, "endpoint deleted")

	w.WriteHeader(http.StatusNoContent)
}

// handleListCaptures is the polling cursor: captures with id > after, oldest
// first, summary fields only. The client appends and polls again with the
// last id it has.
func (a *api) handleListCaptures(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	after, err := queryInt(r, "after", 0, 0, -1)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}
	limit, err := queryInt(r, "limit", defaultCapturePage, 1, maxCapturePage)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}

	rows, err := a.store.ListWebhookCapturesAfter(r.Context(), db.ListWebhookCapturesAfterParams{
		EndpointID: endpoint.ID,
		After:      after,
		MaxRows:    int32(limit), //nolint:gosec // G115: bounded by maxCapturePage
	})
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	captures := make([]captureSummaryResponse, 0, len(rows))
	for _, row := range rows {
		captures = append(captures, newCaptureSummary(db.WebhookCapture{
			ID:             row.ID,
			Method:         row.Method,
			Path:           row.Path,
			Query:          row.Query,
			ContentType:    row.ContentType,
			BodySize:       row.BodySize,
			BodyTruncated:  row.BodyTruncated,
			SourceIp:       row.SourceIp,
			ReceivedAt:     row.ReceivedAt,
			RespondedVia:   row.RespondedVia,
			RespStatus:     row.RespStatus,
			CaptureTimings: row.CaptureTimings,
		}))
	}

	a.writeJSON(w, r, http.StatusOK, captures)
}

// handleGetCapture returns one capture in full, headers and body included.
func (a *api) handleGetCapture(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	captureID, err := strconv.ParseInt(r.PathValue("capture_id"), 10, 64)
	if err != nil || captureID <= 0 {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, "capture_id must be a positive integer")
		return
	}

	capture, err := a.store.GetWebhookCapture(r.Context(), db.GetWebhookCaptureParams{
		ID:         captureID,
		EndpointID: endpoint.ID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.writeError(w, r, http.StatusNotFound, codeNotFound, messageCaptureNotFound)
			return
		}
		a.serverError(w, r, err)
		return
	}

	a.writeJSON(w, r, http.StatusOK, captureResponse{
		captureSummaryResponse: newCaptureSummary(capture),
		Headers:                capture.Headers,
		Body:                   capture.Body,
		RespHeaders:            capture.RespHeaders,
		RespBody:               capture.RespBody,
		RespBodySize:           capture.RespBodySize,
		RespTruncated:          capture.RespTruncated,
		CaptureTimings:         capture.CaptureTimings,
	})
}

func newCaptureSummary(capture db.WebhookCapture) captureSummaryResponse {
	summary := captureSummaryResponse{
		ID:            capture.ID,
		Method:        capture.Method,
		Path:          capture.Path,
		Query:         capture.Query,
		ContentType:   capture.ContentType,
		BodySize:      capture.BodySize,
		BodyTruncated: capture.BodyTruncated,
		SourceIP:      capture.SourceIp,
		ReceivedAt:    capture.ReceivedAt,
		RespondedVia:  capture.RespondedVia,
		RespStatus:    capture.RespStatus,
	}
	summary.TotalMs, summary.TunnelMs, summary.WaitMs = timingChips(capture.CaptureTimings)
	return summary
}

// timingChips reads total_ms, tunnel_ms and app.wait_ms from a stored
// capture_timings object. app is the desktop app's object verbatim, so a
// field that is missing or not a number is simply null.
func timingChips(raw json.RawMessage) (total, tunnel, wait *float64) {
	var timings struct {
		TotalMs  json.RawMessage `json:"total_ms"`
		TunnelMs json.RawMessage `json:"tunnel_ms"`
		App      struct {
			WaitMs json.RawMessage `json:"wait_ms"`
		} `json:"app"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &timings) != nil {
		return nil, nil, nil
	}
	return jsonNumber(timings.TotalMs), jsonNumber(timings.TunnelMs), jsonNumber(timings.App.WaitMs)
}

// jsonNumber decodes a JSON number, or nil for anything else (null included:
// it would otherwise decode as 0).
func jsonNumber(raw json.RawMessage) *float64 {
	var n *float64
	if json.Unmarshal(raw, &n) != nil {
		return nil
	}
	return n
}

// handleClearCaptures deletes every capture of an endpoint.
func (a *api) handleClearCaptures(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	if err := a.store.DeleteWebhookCaptures(r.Context(), endpoint.ID); err != nil {
		a.serverError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// webhookFromPath authenticates, parses {id} and checks access. On failure
// it has already written the response.
func (a *api) webhookFromPath(w http.ResponseWriter, r *http.Request) (db.WebhookEndpoint, bool) {
	user, ok := a.authenticatedUser(w, r)
	if !ok {
		return db.WebhookEndpoint{}, false
	}

	endpointID, ok := a.pathUUID(w, r, "id")
	if !ok {
		return db.WebhookEndpoint{}, false
	}

	endpoint, err := a.authz.RequireWebhookAccess(r.Context(), endpointID, user.ID)
	if err != nil {
		a.writeAuthzError(w, r, err)
		return db.WebhookEndpoint{}, false
	}

	return endpoint, true
}

// validateWebhookDomain normalises an endpoint's preferred domain: absent or
// empty is "" (the server default); anything else must be a configured
// capture domain.
func (a *api) validateWebhookDomain(raw *string) (string, error) {
	if raw == nil {
		return "", nil
	}

	domain := strings.ToLower(strings.TrimSpace(*raw))
	if domain == "" || slices.Contains(a.hooksDomains, domain) {
		return domain, nil
	}

	if len(a.hooksDomains) == 0 {
		return "", errors.New("domain must be empty: " + messageHooksNotConfigured)
	}
	return "", fmt.Errorf("domain must be one of %s, or empty for the default (%s)",
		strings.Join(a.hooksDomains, ", "), a.hooksDomains[0])
}

// newWebhookSlug returns slugLength random characters of slugAlphabet from
// crypto/rand, without modulo bias.
func newWebhookSlug() (string, error) {
	const unbiased = 256 - 256%len(slugAlphabet) // 252: largest multiple of 36

	slug := make([]byte, 0, slugLength)
	buf := make([]byte, slugLength*2)

	for len(slug) < slugLength {
		if _, err := rand.Read(buf); err != nil {
			return "", fmt.Errorf("generating webhook slug: %w", err)
		}
		for _, b := range buf {
			if int(b) < unbiased && len(slug) < slugLength {
				slug = append(slug, slugAlphabet[int(b)%len(slugAlphabet)])
			}
		}
	}

	return string(slug), nil
}

// queryInt reads an optional integer query parameter with bounds; maxValue
// below zero means unbounded.
func queryInt(r *http.Request, name string, fallback, minValue, maxValue int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, nil
	}

	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < minValue || (maxValue >= 0 && value > maxValue) {
		if maxValue >= 0 {
			return 0, fmt.Errorf("%s must be an integer between %d and %d", name, minValue, maxValue)
		}
		return 0, fmt.Errorf("%s must be an integer of at least %d", name, minValue)
	}

	return value, nil
}
