package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/komiljonov/ghostman/internal/authz"
)

// Tunnels (the product name; paths and tables say webhook_*) forward the
// captures of a 'live' webhook endpoint to the desktop app over a WebSocket,
// and answer the sender with the app's response.
//
// The registry is in memory, like the rate limiters: it assumes a single
// server instance. A capture that lands on an instance without the tunnel is
// answered statically.
//
// Frames are JSON text messages:
//
//	server -> app  {type:"req",  id, method, path, query, headers, body_b64}
//	app -> server  {type:"resp", id, status, headers, body_b64, timings}
//	app -> server  {type:"ping", t}   echoed at once as {type:"pong", t}
//
// id is the capture id; headers are [{key, value}] in both directions.

const (
	// tunnelReplyTimeout bounds a tunneled capture, from writing the request
	// frame to receiving the reply. Past it the sender gets the configured
	// response.
	tunnelReplyTimeout = 15 * time.Second

	// tunnelPingInterval is how often the server pings the app (WebSocket
	// pings, which the app's library answers on its own) and re-checks that
	// the tunnel's session, access and live mode still hold.
	tunnelPingInterval = 30 * time.Second
	tunnelPingTimeout  = 10 * time.Second

	// tunnelWriteTimeout bounds writing a pong or a close.
	tunnelWriteTimeout = 5 * time.Second

	// tunnelReadLimit caps one frame from the app. A request frame carries at
	// most 1 MiB of body; a reply may carry more (the sender gets it all, the
	// snapshot keeps 1 MiB), up to 10 MiB once base64 is accounted for.
	tunnelReadLimit = 16 << 20

	// maxAppTimingsSize caps the app's timings object, stored verbatim.
	maxAppTimingsSize = 4096
)

// Close codes sent to the app (4000-4999 is the application range).
const (
	closeTunnelReplaced websocket.StatusCode = 4000 // another connection took over the endpoint
	closeTunnelNotLive  websocket.StatusCode = 4001 // the endpoint left live mode
	closeTunnelRevoked  websocket.StatusCode = 4003 // the session ended or project access was lost
	closeTunnelDeleted  websocket.StatusCode = 4004 // the endpoint was deleted
)

var (
	// errTunnelGone means the tunnel closed (or was replaced) before replying.
	errTunnelGone = errors.New("tunnel closed before replying")

	// errTunnelTimeout means no reply arrived within the deadline.
	errTunnelTimeout = errors.New("tunnel reply timed out")
)

// tunnelRequestFrame is one capture forwarded to the app.
type tunnelRequestFrame struct {
	Type    string          `json:"type"`
	ID      int64           `json:"id"`
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Query   string          `json:"query"`
	Headers json.RawMessage `json:"headers"`
	BodyB64 string          `json:"body_b64"`
}

// tunnelReplyFrame is the app's response to one request frame.
type tunnelReplyFrame struct {
	Status  int              `json:"status"`
	Headers []capturedHeader `json:"headers"`
	BodyB64 string           `json:"body_b64"`
	Timings json.RawMessage  `json:"timings"`
}

// tunnelReply is a validated reply, ready to write to the sender.
type tunnelReply struct {
	status  int
	headers []capturedHeader
	body    []byte
	// timings is the app's object verbatim, or nil when absent or unusable.
	timings json.RawMessage
}

// replyResult is what a pending capture receives.
type replyResult struct {
	reply      tunnelReply
	err        error
	receivedAt time.Time
}

// tunnelFrameEnvelope is decoded first to route a frame.
type tunnelFrameEnvelope struct {
	Type string          `json:"type"`
	ID   *int64          `json:"id"`
	T    json.RawMessage `json:"t"`
}

type pongFrame struct {
	Type string          `json:"type"`
	T    json.RawMessage `json:"t,omitempty"`
}

// tunnelHub is the registry: at most one tunnel per endpoint.
type tunnelHub struct {
	logger *slog.Logger

	replyTimeout time.Duration
	pingInterval time.Duration
	pingTimeout  time.Duration

	mu      sync.Mutex
	tunnels map[uuid.UUID]*tunnel
}

func newTunnelHub(logger *slog.Logger) *tunnelHub {
	return &tunnelHub{
		logger:       logger,
		replyTimeout: tunnelReplyTimeout,
		pingInterval: tunnelPingInterval,
		pingTimeout:  tunnelPingTimeout,
		tunnels:      make(map[uuid.UUID]*tunnel),
	}
}

// tunnel is one connected app.
type tunnel struct {
	endpointID uuid.UUID
	conn       *websocket.Conn

	// done is closed when the connection is finished.
	done      chan struct{}
	closeOnce sync.Once

	mu      sync.Mutex
	pending map[int64]chan replyResult
}

// lookup returns the endpoint's tunnel, or nil. A nil hub has no tunnels.
func (h *tunnelHub) lookup(endpointID uuid.UUID) *tunnel {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tunnels[endpointID]
}

// count is the number of connected tunnels. A nil hub has none.
func (h *tunnelHub) count() int {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.tunnels)
}

// connected reports whether the endpoint has a tunnel.
func (h *tunnelHub) connected(endpointID uuid.UUID) bool {
	return h.lookup(endpointID) != nil
}

// register makes t the endpoint's tunnel and closes the one it replaces.
func (h *tunnelHub) register(t *tunnel) {
	h.mu.Lock()
	old := h.tunnels[t.endpointID]
	h.tunnels[t.endpointID] = t
	h.mu.Unlock()

	if old != nil {
		old.close(closeTunnelReplaced, "replaced by a newer connection")
	}
}

// deregister removes t, unless a newer tunnel has already replaced it.
func (h *tunnelHub) deregister(t *tunnel) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tunnels[t.endpointID] == t {
		delete(h.tunnels, t.endpointID)
	}
}

// closeEndpoint closes the endpoint's tunnel, if any, with code.
func (h *tunnelHub) closeEndpoint(endpointID uuid.UUID, code websocket.StatusCode, reason string) {
	if t := h.lookup(endpointID); t != nil {
		t.close(code, reason)
	}
}

// closeAll closes every tunnel; registered as a server shutdown hook, since
// http.Server.Shutdown does not track hijacked connections.
func (h *tunnelHub) closeAll() {
	h.mu.Lock()
	all := make([]*tunnel, 0, len(h.tunnels))
	for _, t := range h.tunnels {
		all = append(all, t)
	}
	h.mu.Unlock()

	for _, t := range all {
		t.close(websocket.StatusGoingAway, "server shutting down")
	}
}

// tunnelCheck re-validates a tunnel on every ping tick. A non-zero code
// closes it with that code and reason.
type tunnelCheck func(ctx context.Context) (websocket.StatusCode, string)

// serve runs a registered tunnel until it ends: the read loop here, the ping
// and re-check loop alongside. It deregisters on the way out.
func (h *tunnelHub) serve(conn *websocket.Conn, endpointID uuid.UUID, check tunnelCheck) {
	t := &tunnel{
		endpointID: endpointID,
		conn:       conn,
		done:       make(chan struct{}),
		pending:    make(map[int64]chan replyResult),
	}
	conn.SetReadLimit(tunnelReadLimit)

	h.register(t)
	h.logger.Info("tunnel connected", slog.String("endpoint_id", endpointID.String()))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go h.keepAlive(ctx, t, check)

	h.readLoop(ctx, t)

	// Unblocks pending captures (they fall back) and stops keepAlive.
	t.close(websocket.StatusNormalClosure, "")
	h.deregister(t)
	h.logger.Info("tunnel disconnected", slog.String("endpoint_id", endpointID.String()))
}

// readLoop handles frames until the connection fails or closes.
func (h *tunnelHub) readLoop(ctx context.Context, t *tunnel) {
	for {
		_, data, err := t.conn.Read(ctx)
		if err != nil {
			return
		}
		receivedAt := time.Now()

		var env tunnelFrameEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			// Without an id it cannot be matched to a capture, which then
			// falls back at its deadline.
			h.logger.Warn("tunnel: undecodable frame", slog.String("endpoint_id", t.endpointID.String()), errorAttr(err))
			continue
		}

		switch env.Type {
		case "ping":
			// Echoed at once and verbatim; the app measures RTT on its own
			// clock, so the server keeps nothing.
			h.write(ctx, t, pongFrame{Type: "pong", T: env.T})

		case "resp":
			if env.ID == nil {
				h.logger.Warn("tunnel: reply without an id", slog.String("endpoint_id", t.endpointID.String()))
				continue
			}
			reply, err := parseTunnelReply(data)
			t.deliver(*env.ID, replyResult{reply: reply, err: err, receivedAt: receivedAt})

		default:
			h.logger.Warn("tunnel: unknown frame type",
				slog.String("endpoint_id", t.endpointID.String()), slog.String("type", env.Type))
		}
	}
}

// keepAlive pings every interval and re-runs check; a missed pong or a failed
// check closes the tunnel, which ends the read loop and deregisters it.
func (h *tunnelHub) keepAlive(ctx context.Context, t *tunnel, check tunnelCheck) {
	ticker := time.NewTicker(h.pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-t.done:
			return
		case <-ticker.C:
		}

		pingCtx, cancel := context.WithTimeout(ctx, h.pingTimeout)
		err := t.conn.Ping(pingCtx)
		cancel()
		if err != nil {
			h.logger.Info("tunnel: ping failed, closing",
				slog.String("endpoint_id", t.endpointID.String()), errorAttr(err))
			t.closeNow()
			return
		}

		if check != nil {
			if code, reason := check(ctx); code != 0 {
				h.logger.Info("tunnel: no longer allowed, closing",
					slog.String("endpoint_id", t.endpointID.String()), slog.String("reason", reason))
				t.close(code, reason)
				return
			}
		}
	}
}

// write sends one JSON frame; a failure closes the tunnel.
func (h *tunnelHub) write(ctx context.Context, t *tunnel, frame any) {
	data, err := json.Marshal(frame)
	if err != nil {
		h.logger.Error("tunnel: encoding frame", errorAttr(err))
		return
	}

	writeCtx, cancel := context.WithTimeout(ctx, tunnelWriteTimeout)
	defer cancel()
	if err := t.conn.Write(writeCtx, websocket.MessageText, data); err != nil {
		t.closeNow()
	}
}

// roundTrip forwards one capture and waits for its reply until timeout. It
// returns the reply and when it arrived, or errTunnelGone / errTunnelTimeout
// / a malformed-reply error. sentAt is when the request frame was written.
func (t *tunnel) roundTrip(ctx context.Context, frame tunnelRequestFrame, timeout time.Duration) (reply tunnelReply, sentAt, receivedAt time.Time, err error) {
	ch := make(chan replyResult, 1)

	t.mu.Lock()
	if t.pending == nil {
		t.mu.Unlock()
		return tunnelReply{}, time.Time{}, time.Time{}, errTunnelGone
	}
	t.pending[frame.ID] = ch
	t.mu.Unlock()

	defer func() {
		t.mu.Lock()
		if t.pending != nil {
			delete(t.pending, frame.ID)
		}
		t.mu.Unlock()
	}()

	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	data, err := json.Marshal(frame)
	if err != nil {
		return tunnelReply{}, time.Time{}, time.Time{}, fmt.Errorf("encoding request frame: %w", err)
	}

	writeCtx, cancel := context.WithTimeout(ctx, timeout)
	err = t.conn.Write(writeCtx, websocket.MessageText, data)
	cancel()
	if err != nil {
		t.closeNow()
		return tunnelReply{}, time.Time{}, time.Time{}, fmt.Errorf("%w: writing request frame: %w", errTunnelGone, err)
	}
	sentAt = time.Now()

	select {
	case result := <-ch:
		return result.reply, sentAt, result.receivedAt, result.err
	case <-t.done:
		return tunnelReply{}, sentAt, time.Time{}, errTunnelGone
	case <-deadline.C:
		return tunnelReply{}, sentAt, time.Time{}, errTunnelTimeout
	}
}

// deliver hands a reply to its waiting capture; a reply nobody waits for
// (late, or an unknown id) is dropped.
func (t *tunnel) deliver(id int64, result replyResult) {
	t.mu.Lock()
	ch := t.pending[id]
	t.mu.Unlock()

	if ch != nil {
		select {
		case ch <- result:
		default: // a duplicate reply for the same id
		}
	}
}

// close ends the tunnel with a close frame; the first call wins.
func (t *tunnel) close(code websocket.StatusCode, reason string) {
	t.finish(func() {
		// Close waits for the app's close frame; bounded so a dead peer
		// cannot hold this up.
		go func() {
			_ = t.conn.Close(code, reason)
		}()
	})
}

// closeNow drops the connection without a handshake.
func (t *tunnel) closeNow() {
	t.finish(func() { _ = t.conn.CloseNow() })
}

// finish marks the tunnel done once: waiting captures fall back at once and
// no new ones are accepted.
func (t *tunnel) finish(closeConn func()) {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		t.pending = nil
		t.mu.Unlock()
		close(t.done)
		closeConn()
	})
}

// parseTunnelReply validates a reply frame. Any problem makes the capture
// fall back to the configured response.
func parseTunnelReply(data []byte) (tunnelReply, error) {
	var frame tunnelReplyFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return tunnelReply{}, fmt.Errorf("malformed reply: %w", err)
	}

	// 1xx is not a final response.
	if frame.Status < 200 || frame.Status > 599 {
		return tunnelReply{}, fmt.Errorf("malformed reply: status %d is not between 200 and 599", frame.Status)
	}

	for _, h := range frame.Headers {
		if !validHeaderName(h.Key) || strings.ContainsAny(h.Value, "\r\n\x00") {
			return tunnelReply{}, fmt.Errorf("malformed reply: invalid header %q", h.Key)
		}
	}

	body, err := base64.StdEncoding.DecodeString(frame.BodyB64)
	if err != nil {
		return tunnelReply{}, fmt.Errorf("malformed reply: body_b64: %w", err)
	}

	return tunnelReply{
		status:  frame.Status,
		headers: frame.Headers,
		body:    body,
		timings: appTimings(frame.Timings),
	}, nil
}

// appTimings keeps the app's timings verbatim when they are a JSON object of
// reasonable size. Bad timings never cost the sender the app's response;
// they are just not stored.
func appTimings(raw json.RawMessage) json.RawMessage {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed[0] != '{' || len(trimmed) > maxAppTimingsSize {
		return nil
	}
	return json.RawMessage(trimmed)
}

// validHeaderName reports an RFC 9110 token.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

// handleTunnel upgrades GET /webhooks/{id}/tunnel to the endpoint's tunnel.
// The usual webhook access rules apply (missing or unreachable: 404), and the
// endpoint must be in live mode (409). A new connection replaces the old one.
func (a *api) handleTunnel(w http.ResponseWriter, r *http.Request) {
	endpoint, ok := a.webhookFromPath(w, r)
	if !ok {
		return
	}

	if endpoint.Mode != webhookModeLive {
		a.writeError(w, r, http.StatusConflict, codeConflict, "endpoint is not in live mode")
		return
	}

	user, _ := UserFromContext(r.Context())
	tokenHash, _ := sessionTokenHashFromContext(r.Context())

	// The server's read/write timeouts are connection deadlines that would
	// otherwise survive the hijack and kill the tunnel. Unsupported writers
	// (none in production) leave them as they are.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})

	// Origin checks stay on: the desktop app sends no Origin, and a browser
	// page on another site must not open a tunnel with a stolen token.
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		// Accept has already answered the request.
		a.logger.WarnContext(r.Context(), "tunnel upgrade failed", errorAttr(err))
		return
	}

	// The request context ends when this handler returns; the re-check gets
	// its own timeout per run.
	check := func(ctx context.Context) (websocket.StatusCode, string) {
		ctx, cancel := context.WithTimeout(ctx, tunnelPingTimeout)
		defer cancel()
		return a.recheckTunnel(ctx, endpoint.ID, user.ID, tokenHash)
	}

	a.tunnels.serve(conn, endpoint.ID, check)
}

// recheckTunnel confirms that the tunnel's session is still valid, its user
// can still reach the endpoint, and the endpoint is still live. A database
// error keeps the tunnel: it is retried on the next tick.
func (a *api) recheckTunnel(ctx context.Context, endpointID, userID uuid.UUID, tokenHash []byte) (websocket.StatusCode, string) {
	if _, err := a.store.GetSessionByTokenHash(ctx, tokenHash); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return closeTunnelRevoked, "session ended"
		}
		return 0, ""
	}

	endpoint, err := a.authz.RequireWebhookAccess(ctx, endpointID, userID)
	if err != nil {
		if errors.Is(err, authz.ErrNoWebhookAccess) {
			return closeTunnelRevoked, "no access to the endpoint"
		}
		return 0, ""
	}

	if endpoint.Mode != webhookModeLive {
		return closeTunnelNotLive, "endpoint is not in live mode"
	}
	return 0, ""
}
