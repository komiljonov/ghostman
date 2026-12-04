package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/komiljonov/ghostman/internal/db"
)

// Webhook capture is a separate code path from the API. Requests to a capture
// domain never reach the API router: no auth middleware, no session lookup, no
// CORS, and none of the API's request limits. Requests to any other host
// (the API host included) never reach capture.
//
// For each configured domain D:
//
//	Host D,           path /h/<slug>[/rest] -> capture; /rest is the recorded path
//	Host D,           any other path        -> plain 404
//	Host <slug>.D,    any path              -> capture, path recorded as-is
//	Host <x>.<y>.D or a malformed slug      -> plain 404
//
// A slug is captured on EVERY configured domain; an endpoint's stored domain
// is a display preference only, so changing it never breaks a URL already
// handed out.

const (
	// slugLength and slugAlphabet define a webhook slug: DNS-label-safe, so
	// it works as a subdomain.
	slugLength   = 10
	slugAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

	// maxStoredCaptureBody is how much of a captured body is kept; the rest
	// is read and discarded up to maxReadCaptureBody, so that the sender
	// still gets the configured response (never a 413).
	maxStoredCaptureBody = 1 << 20
	maxReadCaptureBody   = 10 << 20

	// maxCapturesPerEndpoint is how many captures are kept per endpoint; older
	// ones are pruned as new ones arrive.
	maxCapturesPerEndpoint = 500

	// Per-endpoint capture rate: 10 requests a second, bursts of 30. A refused
	// request is answered 429 and not stored.
	captureRequestsPerSecond = 10
	captureRequestsBurst     = 30

	// captureIDHeader is added to every captured response.
	captureIDHeader = "X-Ghostman-Capture-Id"
)

// framingHeaders are never sent from an endpoint's configured headers: they
// describe the response body, which the server writes itself, and a wrong
// value would corrupt the response.
var framingHeaders = []string{"Content-Length", "Transfer-Encoding", "Connection"}

// hopByHopHeaders are dropped from a tunneled reply (RFC 9110 7.6.1), along
// with Content-Length (the server frames the body itself) and any header the
// reply's Connection header names.
var hopByHopHeaders = []string{
	"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "Content-Length",
}

// How the sender was answered (webhook_captures_responded_via).
const (
	respondedStatic         = "static"
	respondedTunnel         = "tunnel"
	respondedTunnelFallback = "tunnel_fallback"
)

// maxStoredResponseBody is how much of the response sent is kept in the
// capture's snapshot.
const maxStoredResponseBody = 1 << 20

// recordTimeout bounds storing the response snapshot after the sender has
// been answered; it does not depend on the sender staying connected.
const recordTimeout = 5 * time.Second

// captureTimings is capture_timings: measured values only, in milliseconds.
// TunnelMs is null unless a tunnel reply arrived (frame written -> reply
// received); App is the app's own timings, verbatim, only when tunneled.
type captureTimings struct {
	TotalMs    float64         `json:"total_ms"`
	BodyReadMs float64         `json:"body_read_ms"`
	TunnelMs   *float64        `json:"tunnel_ms"`
	RespondMs  float64         `json:"respond_ms"`
	App        json.RawMessage `json:"app,omitempty"`
}

// sentResponse is the snapshot of what the sender was actually sent.
type sentResponse struct {
	status  int
	headers []capturedHeader
	body    []byte
}

// withCapture puts the host switch in front of the API. Without configured
// capture domains it returns the API unchanged: no capture routing exists.
func (a *api) withCapture(apiHandler http.Handler) http.Handler {
	if len(a.hooksDomains) == 0 {
		return apiHandler
	}

	capture := a.logRequests(http.HandlerFunc(a.handleCapture))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.isCaptureHost(r.Host) {
			capture.ServeHTTP(w, r)
			return
		}
		apiHandler.ServeHTTP(w, r)
	})
}

// isCaptureHost reports whether host is a capture domain or a subdomain of one.
func (a *api) isCaptureHost(host string) bool {
	host = normalizeHost(host)
	for _, domain := range a.hooksDomains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// captureTarget extracts the slug and the path to record from a request to a
// capture host. ok is false when the request names no well-formed slug.
func (a *api) captureTarget(r *http.Request) (slug, path string, ok bool) {
	host := normalizeHost(r.Host)
	requestPath := r.URL.EscapedPath()

	for _, domain := range a.hooksDomains {
		if host == domain {
			rest, found := strings.CutPrefix(requestPath, "/h/")
			if !found {
				return "", "", false
			}
			slug, tail, _ := strings.Cut(rest, "/")
			return slug, "/" + tail, isValidSlug(slug)
		}

		if label, found := strings.CutSuffix(host, "."+domain); found {
			if requestPath == "" {
				requestPath = "/"
			}
			// A label with a dot in it is a deeper subdomain, not a slug.
			return label, requestPath, isValidSlug(label)
		}
	}

	return "", "", false
}

// handleCapture records one request to a webhook endpoint and answers with
// the endpoint's configured response, or, for a live endpoint with a tunnel
// connected, with the desktop app's response. It accepts any method and any
// path. The response actually sent and the timings are recorded afterwards.
func (a *api) handleCapture(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	slug, path, ok := a.captureTarget(r)

	defer func() {
		rec := recover()
		if rec == nil {
			return
		}
		if err, isErr := rec.(error); isErr && errors.Is(err, http.ErrAbortHandler) {
			panic(rec)
		}
		a.logger.ErrorContext(r.Context(), "webhook capture panicked",
			slog.String("slug", slug),
			slog.Any("panic", rec),
			slog.String("stack", string(debug.Stack())),
		)
		http.Error(w, "internal error", http.StatusInternalServerError)
	}()

	if !ok {
		http.NotFound(w, r)
		return
	}

	endpoint, err := a.store.GetWebhookEndpointBySlug(r.Context(), slug)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		a.captureError(w, r, slug, "looking up webhook endpoint", err)
		return
	}

	// After the lookup, so an unknown slug is always a 404. A refused
	// request is not stored.
	if a.captureLimiter != nil {
		if allowed, retryAfter := a.captureLimiter.Allow(slug); !allowed {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(retryAfter)))
			http.Error(w, "too many requests", http.StatusTooManyRequests)
			return
		}
	}

	bodyStart := time.Now()
	body, size, truncated, err := readCaptureBody(r.Body)
	timings := captureTimings{BodyReadMs: millis(time.Since(bodyStart))}
	if err != nil {
		a.logger.WarnContext(r.Context(), "webhook capture: reading body failed",
			slog.String("slug", slug), errorAttr(err))
		http.Error(w, "could not read request body", http.StatusBadRequest)
		return
	}

	headers, err := captureHeaders(r)
	if err != nil {
		a.captureError(w, r, slug, "encoding captured headers", err)
		return
	}

	captureID, err := a.store.CaptureWebhook(r.Context(), db.InsertWebhookCaptureParams{
		EndpointID:    endpoint.ID,
		Method:        r.Method,
		Path:          path,
		Query:         r.URL.RawQuery,
		Headers:       headers,
		ContentType:   r.Header.Get("Content-Type"),
		Body:          body,
		BodySize:      int32(size), //nolint:gosec // G115: bounded by maxReadCaptureBody (10 MiB)
		BodyTruncated: truncated,
		SourceIp:      clientIP(r),
	}, maxCapturesPerEndpoint)
	if err != nil {
		a.captureError(w, r, slug, "storing webhook capture", err)
		return
	}

	via := respondedStatic
	var reply *tunnelReply

	// A capture over the stored cap is not tunneled: the app would get a
	// partial body. Neither is anything when the endpoint is static or no app
	// is connected.
	if t := a.liveTunnel(endpoint); t != nil {
		via = respondedTunnelFallback
		if !truncated {
			reply, timings.TunnelMs, timings.App = a.forwardCapture(w, r, t, tunnelRequestFrame{
				Type:    "req",
				ID:      captureID,
				Method:  r.Method,
				Path:    path,
				Query:   r.URL.RawQuery,
				Headers: headers,
				BodyB64: base64.StdEncoding.EncodeToString(body),
			})
			if reply != nil {
				via = respondedTunnel
			}
		}
	}

	respondStart := time.Now()
	var sent sentResponse
	if reply != nil {
		sent = writeTunneledResponse(w, *reply, captureID)
	} else {
		sent = writeConfiguredResponse(w, endpoint, captureID)
	}
	timings.RespondMs = millis(time.Since(respondStart))
	timings.TotalMs = millis(time.Since(start))

	a.recordResponse(r, slug, captureID, via, sent, timings)
}

// liveTunnel returns the endpoint's tunnel when the endpoint is live and an
// app is connected.
func (a *api) liveTunnel(endpoint db.WebhookEndpoint) *tunnel {
	if endpoint.Mode != webhookModeLive {
		return nil
	}
	return a.tunnels.lookup(endpoint.ID)
}

// forwardCapture sends the capture through the tunnel and waits for the
// reply. It returns nil on timeout, a dropped tunnel or a malformed reply,
// and the sender then gets the configured response.
func (a *api) forwardCapture(w http.ResponseWriter, r *http.Request, t *tunnel, frame tunnelRequestFrame) (*tunnelReply, *float64, json.RawMessage) {
	timeout := a.tunnels.replyTimeout

	// The server's WriteTimeout runs from the end of the request headers; a
	// slow upload plus a full wait could exceed it and drop the sender's
	// connection, so the deadline is moved past the wait.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + writeTimeout))

	reply, sentAt, receivedAt, err := t.roundTrip(r.Context(), frame, timeout)
	if err != nil {
		a.logger.WarnContext(r.Context(), "webhook tunnel: falling back to the configured response",
			slog.String("endpoint_id", t.endpointID.String()),
			slog.Int64("capture_id", frame.ID),
			errorAttr(err))
		return nil, nil, nil
	}

	tunnelMs := millis(receivedAt.Sub(sentAt))
	return &reply, &tunnelMs, reply.timings
}

// recordResponse stores the snapshot of what was sent and the timings. The
// sender is already answered, so a failure is only logged.
func (a *api) recordResponse(r *http.Request, slug string, captureID int64, via string, sent sentResponse, timings captureTimings) {
	headers, err := json.Marshal(sent.headers)
	if err != nil {
		a.logger.ErrorContext(r.Context(), "webhook capture: encoding response headers", slog.String("slug", slug), errorAttr(err))
		return
	}
	timingsJSON, err := json.Marshal(timings)
	if err != nil {
		a.logger.ErrorContext(r.Context(), "webhook capture: encoding timings", slog.String("slug", slug), errorAttr(err))
		return
	}

	stored, truncated := sent.body, false
	if len(stored) > maxStoredResponseBody {
		stored, truncated = stored[:maxStoredResponseBody], true
	}
	if len(stored) == 0 {
		stored = nil
	}
	status := int32(sent.status) //nolint:gosec // G115: an HTTP status, 100-599

	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), recordTimeout)
	defer cancel()

	if err := a.store.RecordWebhookCaptureResponse(ctx, db.RecordWebhookCaptureResponseParams{
		ID:             captureID,
		RespondedVia:   via,
		RespStatus:     &status,
		RespHeaders:    headers,
		RespBody:       stored,
		RespBodySize:   int32(len(sent.body)), //nolint:gosec // G115: bounded by tunnelReadLimit
		RespTruncated:  truncated,
		CaptureTimings: timingsJSON,
	}); err != nil {
		a.logger.ErrorContext(r.Context(), "webhook capture: storing the response snapshot failed",
			slog.String("slug", slug), slog.Int64("capture_id", captureID), errorAttr(err))
	}
}

// millis is d in milliseconds, to the microsecond.
func millis(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

// readCaptureBody keeps up to maxStoredCaptureBody bytes, then reads and
// discards the rest up to maxReadCaptureBody. It returns the stored bytes (nil
// for an empty body), the number of bytes received, and whether the stored
// body is cut short.
func readCaptureBody(body io.Reader) ([]byte, int64, bool, error) {
	stored, err := io.ReadAll(io.LimitReader(body, maxStoredCaptureBody+1))
	if err != nil {
		return nil, 0, false, err
	}

	size := int64(len(stored))
	truncated := false

	if size > maxStoredCaptureBody {
		stored = stored[:maxStoredCaptureBody]
		truncated = true

		discarded, err := io.Copy(io.Discard, io.LimitReader(body, maxReadCaptureBody-size))
		if err != nil {
			return nil, 0, false, err
		}
		size += discarded
	}

	if len(stored) == 0 {
		return nil, 0, false, nil
	}

	return stored, size, truncated, nil
}

// capturedHeader is one header of a captured request.
type capturedHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// captureHeaders lists the request's headers as [{key, value}], Host first
// (Go keeps it out of r.Header), the rest sorted by name with each value kept
// in order, so repeated headers survive.
func captureHeaders(r *http.Request) (json.RawMessage, error) {
	headers := []capturedHeader{{Key: "Host", Value: r.Host}}

	names := make([]string, 0, len(r.Header))
	for name := range r.Header {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		for _, value := range r.Header[name] {
			headers = append(headers, capturedHeader{Key: name, Value: value})
		}
	}

	return json.Marshal(headers)
}

// writeConfiguredResponse answers the sender with the endpoint's status,
// enabled headers and body, plus the capture id, and returns what it sent.
func writeConfiguredResponse(w http.ResponseWriter, endpoint db.WebhookEndpoint, captureID int64) sentResponse {
	var rows []keyValueRow
	// Stored rows were validated on the way in; a decode failure only means
	// no custom headers are sent.
	_ = json.Unmarshal(endpoint.RespHeaders, &rows)

	for _, row := range rows {
		if !row.Enabled || slices.Contains(framingHeaders, http.CanonicalHeaderKey(row.Key)) {
			continue
		}
		w.Header().Add(row.Key, row.Value)
	}

	return writeCaptureResponse(w, int(endpoint.RespStatus), []byte(endpoint.RespBody), captureID)
}

// writeTunneledResponse answers the sender with the app's reply, minus
// hop-by-hop headers, plus the capture id, and returns what it sent.
func writeTunneledResponse(w http.ResponseWriter, reply tunnelReply, captureID int64) sentResponse {
	excluded := slices.Clone(hopByHopHeaders)
	for _, h := range reply.headers {
		if http.CanonicalHeaderKey(h.Key) == "Connection" {
			for _, name := range strings.Split(h.Value, ",") {
				excluded = append(excluded, http.CanonicalHeaderKey(strings.TrimSpace(name)))
			}
		}
	}

	for _, h := range reply.headers {
		if slices.Contains(excluded, http.CanonicalHeaderKey(h.Key)) {
			continue
		}
		w.Header().Add(h.Key, h.Value)
	}

	return writeCaptureResponse(w, reply.status, reply.body, captureID)
}

// writeCaptureResponse adds the capture id, writes the status and body, and
// snapshots the headers as written.
func writeCaptureResponse(w http.ResponseWriter, status int, body []byte, captureID int64) sentResponse {
	w.Header().Set(captureIDHeader, strconv.FormatInt(captureID, 10))

	sent := sentResponse{status: status, headers: snapshotHeaders(w.Header())}
	w.WriteHeader(status)

	// 1xx, 204 and 304 responses cannot carry a body.
	if status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified {
		_, _ = w.Write(body)
		sent.body = body
	}

	return sent
}

// snapshotHeaders lists response headers as [{key, value}], sorted by name
// with each value kept in order: the same shape as captured headers.
func snapshotHeaders(header http.Header) []capturedHeader {
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	slices.Sort(names)

	headers := make([]capturedHeader, 0, len(names))
	for _, name := range names {
		for _, value := range header[name] {
			headers = append(headers, capturedHeader{Key: name, Value: value})
		}
	}
	return headers
}

// captureError logs a capture failure with its slug and answers 500 in plain
// text.
func (a *api) captureError(w http.ResponseWriter, r *http.Request, slug, action string, err error) {
	a.logger.ErrorContext(r.Context(), "webhook capture failed",
		slog.String("slug", slug),
		slog.String("action", action),
		errorAttr(err),
	)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// normalizeHost lowercases a Host header and strips its port and any
// trailing dot.
func normalizeHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// isValidSlug reports a well-formed slug: exactly slugLength characters of
// slugAlphabet.
func isValidSlug(slug string) bool {
	if len(slug) != slugLength {
		return false
	}
	for _, c := range slug {
		if !strings.ContainsRune(slugAlphabet, c) {
			return false
		}
	}
	return true
}
