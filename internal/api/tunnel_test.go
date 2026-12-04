package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/komiljonov/ghostman/internal/authz"
	"github.com/komiljonov/ghostman/internal/db"
	"github.com/komiljonov/ghostman/internal/ratelimit"
	"github.com/komiljonov/ghostman/internal/testdb"
)

// tunnelFixture runs the router on a real listener, so tunnels are real
// WebSocket connections and senders real HTTP clients.
type tunnelFixture struct {
	teamsFixture
	api     *api
	srv     *httptest.Server
	owner   authResponse
	team    teamResponse
	project projectResponse
}

// newTunnelFixture builds the API with capture domains, an owner, a team and
// a project. configure may adjust the api (hub timings, limiters) first.
func newTunnelFixture(t *testing.T, emailPrefix string, configure func(*api)) tunnelFixture {
	t.Helper()

	pool := testdb.New(t, "api")
	store := db.NewStore(pool)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &api{
		logger:       logger,
		pool:         pool,
		store:        store,
		authz:        authz.New(store),
		hooksDomains: testHooksDomains,
		tunnels:      newTunnelHub(logger),
	}
	if configure != nil {
		configure(a)
	}

	handler := a.routes()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	// Runs before srv.Close: hijacked connections are not the server's.
	t.Cleanup(a.tunnels.closeAll)

	f := tunnelFixture{teamsFixture: teamsFixture{handler: handler, store: store, pool: pool}, api: a, srv: srv}
	f.owner = f.newUser(t, emailPrefix+"@example.com")
	f.team = f.createTeam(t, f.owner.Token, "Ghostman")
	f.project = f.createProject(t, f.owner.Token, f.team.ID, "API")
	return f
}

// liveEndpoint creates an endpoint, applies patch (if any) and switches it
// to live mode.
func (f tunnelFixture) liveEndpoint(t *testing.T, patch string) webhookResponse {
	t.Helper()

	endpoint := f.createWebhook(t, f.owner.Token, f.project.ID, map[string]any{"name": "Tunnel"})
	if patch != "" {
		f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, patch)
	}
	return f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{"mode":"live"}`)
}

func (f tunnelFixture) tunnelURL(endpointID string) string {
	return "ws" + strings.TrimPrefix(f.srv.URL, "http") + "/api/v1/webhooks/" + endpointID + "/tunnel"
}

// dial opens a tunnel; the response is returned for failed upgrades.
func (f tunnelFixture) dial(t *testing.T, token, endpointID string) (*websocket.Conn, *http.Response, error) {
	t.Helper()

	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	conn, resp, err := websocket.Dial(ctx, f.tunnelURL(endpointID), &websocket.DialOptions{HTTPHeader: header})
	if conn != nil {
		t.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, resp, err
}

// mustDial opens a tunnel and waits until the registry has it.
func (f tunnelFixture) mustDial(t *testing.T, token, endpointID string) *websocket.Conn {
	t.Helper()

	conn, resp, err := f.dial(t, token, endpointID)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("dialing tunnel: %v (status %d)", err, status)
	}
	f.waitConnected(t, endpointID, true)
	return conn
}

// waitConnected polls the registry until the endpoint's tunnel state is want.
func (f tunnelFixture) waitConnected(t *testing.T, endpointID string, want bool) {
	t.Helper()

	id := uuid.MustParse(endpointID)
	deadline := time.Now().Add(5 * time.Second)
	for f.api.tunnels.connected(id) != want {
		if time.Now().After(deadline) {
			t.Fatalf("tunnel connected = %v, want %v", !want, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sent is one sender's view of a capture.
type sent struct {
	status    int
	header    http.Header
	body      []byte
	captureID int64
	elapsed   time.Duration
}

// send is a webhook sender: a real HTTP request to <slug>.<domain>.
func (f tunnelFixture) send(t *testing.T, method, slug, target string, body []byte, header http.Header) sent {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, f.srv.URL+target, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building capture request: %v", err)
	}
	req.Host = slug + ".ear.hooks.test"
	for name, values := range header {
		req.Header[name] = values
	}

	client := &http.Client{Timeout: 30 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		// The sender must never get a dropped connection.
		t.Fatalf("sending capture: %v", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading capture response: %v", err)
	}

	id, _ := strconv.ParseInt(resp.Header.Get(captureIDHeader), 10, 64)
	return sent{status: resp.StatusCode, header: resp.Header, body: respBody, captureID: id, elapsed: time.Since(start)}
}

// recordedCapture waits for the response snapshot, written just after the
// sender is answered, and returns the full capture.
func (f tunnelFixture) recordedCapture(t *testing.T, endpointID string, captureID int64) captureResponse {
	t.Helper()

	path := "/api/v1/webhooks/" + endpointID + "/captures/" + strconv.FormatInt(captureID, 10)
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec := do(t, f.handler, http.MethodGet, path, "", f.owner.Token)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET capture: status = %d (body: %s)", rec.Code, rec.Body)
		}
		var capture captureResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &capture); err != nil {
			t.Fatalf("decoding capture: %v", err)
		}
		if capture.RespStatus != nil {
			return capture
		}
		if time.Now().After(deadline) {
			t.Fatalf("capture %d never got its response snapshot", captureID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// captureSummaries polls the capture list.
func (f tunnelFixture) captureSummaries(t *testing.T, endpointID string) []captureSummaryResponse {
	t.Helper()

	rec := do(t, f.handler, http.MethodGet, "/api/v1/webhooks/"+endpointID+"/captures", "", f.owner.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("listing captures: status = %d (body: %s)", rec.Code, rec.Body)
	}
	var captures []captureSummaryResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &captures); err != nil {
		t.Fatalf("decoding captures: %v", err)
	}
	return captures
}

func (f tunnelFixture) getWebhook(t *testing.T, endpointID string) webhookResponse {
	t.Helper()

	rec := do(t, f.handler, http.MethodGet, "/api/v1/webhooks/"+endpointID, "", f.owner.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET webhook: status = %d (body: %s)", rec.Code, rec.Body)
	}
	var endpoint webhookResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &endpoint); err != nil {
		t.Fatalf("decoding webhook: %v", err)
	}
	return endpoint
}

// replyFrame is what the fake app sends back; Status etc. are any so tests
// can send malformed values.
type replyFrame map[string]any

// fakeApp is the desktop app's side of a tunnel: it reads continuously (so
// WebSocket pings are answered), hands each request frame to handle on its
// own goroutine, and sends back what handle returns (nil: no reply).
type fakeApp struct {
	conn   *websocket.Conn
	frames chan tunnelRequestFrame
	pongs  chan []byte
	closed chan error
}

func startFakeApp(t *testing.T, conn *websocket.Conn, handle func(tunnelRequestFrame) replyFrame) *fakeApp {
	t.Helper()

	// Like the real app must: the library's default 32 KiB read limit is
	// below a request frame with a 1 MiB body.
	conn.SetReadLimit(tunnelReadLimit)

	app := &fakeApp{
		conn:   conn,
		frames: make(chan tunnelRequestFrame, 100),
		pongs:  make(chan []byte, 10),
		closed: make(chan error, 1),
	}

	go func() {
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				app.closed <- err
				return
			}

			var env struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(data, &env)

			switch env.Type {
			case "pong":
				app.pongs <- data
			case "req":
				var frame tunnelRequestFrame
				if err := json.Unmarshal(data, &frame); err != nil {
					continue
				}
				app.frames <- frame
				if handle == nil {
					continue
				}
				go func() {
					reply := handle(frame)
					if reply == nil {
						return
					}
					reply["type"] = "resp"
					if _, ok := reply["id"]; !ok {
						reply["id"] = frame.ID
					}
					out, _ := json.Marshal(reply)
					_ = conn.Write(context.Background(), websocket.MessageText, out)
				}()
			}
		}
	}()

	return app
}

// closeCode waits for the server to close the app's connection and returns
// the close code (-1 for a drop without one).
func (app *fakeApp) closeCode(t *testing.T) websocket.StatusCode {
	t.Helper()

	select {
	case err := <-app.closed:
		return websocket.CloseStatus(err)
	case <-time.After(5 * time.Second):
		t.Fatal("the server never closed the tunnel")
		return 0
	}
}

func (app *fakeApp) frame(t *testing.T) tunnelRequestFrame {
	t.Helper()

	select {
	case frame := <-app.frames:
		return frame
	case <-time.After(5 * time.Second):
		t.Fatal("the app never received a request frame")
		return tunnelRequestFrame{}
	}
}

func (app *fakeApp) assertNoFrame(t *testing.T) {
	t.Helper()

	select {
	case frame := <-app.frames:
		t.Fatalf("the app received a request frame (capture %d), want none", frame.ID)
	case <-time.After(100 * time.Millisecond):
	}
}

// echoReply answers every request with 200 and its own body.
func echoReply(frame tunnelRequestFrame) replyFrame {
	return replyFrame{"status": 200, "headers": []capturedHeader{}, "body_b64": frame.BodyB64}
}

func TestTunnelDefaults(t *testing.T) {
	hub := newTunnelHub(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if hub.replyTimeout != 15*time.Second {
		t.Errorf("reply timeout = %s, want 15s", hub.replyTimeout)
	}
	if hub.pingInterval != 30*time.Second {
		t.Errorf("ping interval = %s, want 30s", hub.pingInterval)
	}
}

func TestTunnelModeGating(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-mode", nil)
	endpoint := f.createWebhook(t, f.owner.Token, f.project.ID, map[string]any{"name": "Hook"})
	path := "/api/v1/webhooks/" + endpoint.ID

	t.Run("new endpoints are static, and a static upgrade is 409", func(t *testing.T) {
		if endpoint.Mode != "static" {
			t.Fatalf("mode = %q, want static", endpoint.Mode)
		}

		rec := do(t, f.handler, http.MethodGet, path+"/tunnel", "", f.owner.Token)
		if rec.Code != http.StatusConflict {
			t.Fatalf("static tunnel: status = %d, want 409 (body: %s)", rec.Code, rec.Body)
		}
		if env := decodeEnvelope(t, rec); env.Error.Message != "endpoint is not in live mode" {
			t.Errorf("message = %q", env.Error.Message)
		}

		_, resp, err := f.dial(t, f.owner.Token, endpoint.ID)
		if err == nil || resp == nil || resp.StatusCode != http.StatusConflict {
			t.Fatalf("WebSocket dial of a static endpoint: err = %v, resp = %v, want a 409", err, resp)
		}
	})

	t.Run("PATCH mode round-trips into GET and the list", func(t *testing.T) {
		if got := f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{"mode":"live"}`); got.Mode != "live" {
			t.Fatalf("PATCH response mode = %q, want live", got.Mode)
		}
		got := f.getWebhook(t, endpoint.ID)
		if got.Mode != "live" || got.TunnelConnected {
			t.Fatalf("GET: mode = %q, tunnel_connected = %v; want live, false", got.Mode, got.TunnelConnected)
		}

		rec := do(t, f.handler, http.MethodGet, "/api/v1/projects/"+f.project.ID+"/webhooks", "", f.owner.Token)
		var list []webhookSummaryResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 || list[0].Mode != "live" {
			t.Fatalf("list = %s, want the endpoint with mode live", rec.Body)
		}

		for _, body := range []string{`{"mode":"tunnel"}`, `{"mode":""}`, `{"mode":"LIVE"}`, `{"mode":1}`} {
			if rec := do(t, f.handler, http.MethodPatch, path, body, f.owner.Token); rec.Code != http.StatusBadRequest {
				t.Errorf("PATCH %s: status = %d, want 400", body, rec.Code)
			}
		}
		// Other fields leave mode alone.
		if got := f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{"name":"Renamed"}`); got.Mode != "live" {
			t.Errorf("mode after renaming = %q, want live", got.Mode)
		}
	})

	t.Run("live with no tunnel answers statically", func(t *testing.T) {
		got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("x"), nil)
		if got.status != http.StatusOK || string(got.body) != "ok" {
			t.Fatalf("sender got %d %q, want the configured 200 ok", got.status, got.body)
		}
		if capture := f.recordedCapture(t, endpoint.ID, got.captureID); capture.RespondedVia != respondedStatic {
			t.Errorf("responded_via = %q, want static", capture.RespondedVia)
		}
	})

	t.Run("a connected tunnel is used only while live", func(t *testing.T) {
		app := startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), echoReply)
		if !f.getWebhook(t, endpoint.ID).TunnelConnected {
			t.Fatal("tunnel_connected = false with a tunnel up")
		}

		got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("via app"), nil)
		if string(got.body) != "via app" {
			t.Fatalf("live: sender got %q, want the app's echo", got.body)
		}
		app.frame(t)

		// The mode is read per capture: flipped under a connected tunnel,
		// the capture is answered statically and nothing is forwarded.
		if _, err := f.pool.Exec(t.Context(), `UPDATE webhook_endpoints SET mode = 'static' WHERE id = $1`, endpoint.ID); err != nil {
			t.Fatal(err)
		}
		got = f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("via app"), nil)
		if string(got.body) != "ok" {
			t.Fatalf("static: sender got %q, want the configured ok", got.body)
		}
		app.assertNoFrame(t)
		if capture := f.recordedCapture(t, endpoint.ID, got.captureID); capture.RespondedVia != respondedStatic {
			t.Errorf("responded_via = %q, want static", capture.RespondedVia)
		}

		// PATCHing to static closes the tunnel at once.
		f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{"mode":"live"}`)
		f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{"mode":"static"}`)
		if code := app.closeCode(t); code != closeTunnelNotLive {
			t.Errorf("close code = %d, want %d", code, closeTunnelNotLive)
		}
		f.waitConnected(t, endpoint.ID, false)
	})
}

func TestTunnelUpgradeAuth(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-auth", nil)
	endpoint := f.liveEndpoint(t, "")
	stranger := f.newUser(t, "tunnel-stranger@example.com")

	if _, resp, err := f.dial(t, "", endpoint.ID); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: err = %v, resp = %v, want 401", err, resp)
	}
	if _, resp, err := f.dial(t, "not-a-token", endpoint.ID); err == nil || resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("bad token: err = %v, resp = %v, want 401", err, resp)
	}
	// No project access: 404, like every other webhook route.
	if _, resp, err := f.dial(t, stranger.Token, endpoint.ID); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("stranger: err = %v, resp = %v, want 404", err, resp)
	}
	if _, resp, err := f.dial(t, f.owner.Token, uuid.NewString()); err == nil || resp == nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown endpoint: err = %v, resp = %v, want 404", err, resp)
	}
	// Allowed, but not a WebSocket request.
	if rec := do(t, f.handler, http.MethodGet, "/api/v1/webhooks/"+endpoint.ID+"/tunnel", "", f.owner.Token); rec.Code != http.StatusUpgradeRequired {
		t.Errorf("plain GET: status = %d, want 426", rec.Code)
	}
	if f.api.tunnels.connected(uuid.MustParse(endpoint.ID)) {
		t.Fatal("a refused upgrade registered a tunnel")
	}

	// A member with access may connect.
	member := f.newUser(t, "tunnel-member@example.com")
	f.addMember(t, uuid.MustParse(f.team.ID), uuid.MustParse(member.User.ID))
	f.mustDial(t, member.Token, endpoint.ID)
}

func TestTunnelRegistry(t *testing.T) {
	t.Run("a new connection replaces the old one", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-replace", nil)
		endpoint := f.liveEndpoint(t, "")

		first := startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), nil)
		secondConn := f.mustDial(t, f.owner.Token, endpoint.ID)
		second := startFakeApp(t, secondConn, echoReply)

		if code := first.closeCode(t); code != closeTunnelReplaced {
			t.Fatalf("replaced tunnel close code = %d, want %d", code, closeTunnelReplaced)
		}
		// The old connection's teardown must not deregister the new one.
		time.Sleep(50 * time.Millisecond)
		if !f.getWebhook(t, endpoint.ID).TunnelConnected {
			t.Fatal("tunnel_connected = false after a replacement")
		}
		got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("to the new one"), nil)
		if string(got.body) != "to the new one" {
			t.Fatalf("sender got %q, want the new tunnel's echo", got.body)
		}
		second.frame(t)

		// A clean disconnect deregisters.
		_ = secondConn.Close(websocket.StatusNormalClosure, "bye")
		f.waitConnected(t, endpoint.ID, false)
		if f.getWebhook(t, endpoint.ID).TunnelConnected {
			t.Fatal("tunnel_connected = true after the app disconnected")
		}
	})

	t.Run("an abrupt disconnect deregisters", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-drop", nil)
		endpoint := f.liveEndpoint(t, "")

		conn := f.mustDial(t, f.owner.Token, endpoint.ID)
		_ = conn.CloseNow()
		f.waitConnected(t, endpoint.ID, false)
	})

	t.Run("a connection that stops answering pings deregisters", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-ping-death", func(a *api) {
			a.tunnels.pingInterval = 50 * time.Millisecond
			a.tunnels.pingTimeout = 100 * time.Millisecond
		})
		endpoint := f.liveEndpoint(t, "")

		// Never read: pings go unanswered, as with a frozen app.
		f.mustDial(t, f.owner.Token, endpoint.ID)
		f.waitConnected(t, endpoint.ID, false)
	})

	t.Run("a reading app survives the pings", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-ping-alive", func(a *api) {
			a.tunnels.pingInterval = 20 * time.Millisecond
			a.tunnels.pingTimeout = 500 * time.Millisecond
		})
		endpoint := f.liveEndpoint(t, "")

		startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), echoReply)
		time.Sleep(300 * time.Millisecond)
		if !f.api.tunnels.connected(uuid.MustParse(endpoint.ID)) {
			t.Fatal("a responsive tunnel was dropped by the pings")
		}
	})
}

func TestTunnelClosedWhenNoLongerAllowed(t *testing.T) {
	fast := func(a *api) {
		a.tunnels.pingInterval = 30 * time.Millisecond
	}

	t.Run("endpoint deleted", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-deleted", nil)
		endpoint := f.liveEndpoint(t, "")
		app := startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), nil)

		if rec := do(t, f.handler, http.MethodDelete, "/api/v1/webhooks/"+endpoint.ID, "", f.owner.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("DELETE: status = %d", rec.Code)
		}
		if code := app.closeCode(t); code != closeTunnelDeleted {
			t.Errorf("close code = %d, want %d", code, closeTunnelDeleted)
		}
		f.waitConnected(t, endpoint.ID, false)
	})

	t.Run("session logged out", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-logout", fast)
		endpoint := f.liveEndpoint(t, "")
		member := f.newUser(t, "tunnel-logout-member@example.com")
		f.addMember(t, uuid.MustParse(f.team.ID), uuid.MustParse(member.User.ID))
		app := startFakeApp(t, f.mustDial(t, member.Token, endpoint.ID), nil)

		if rec := do(t, f.handler, http.MethodPost, "/api/v1/auth/logout", "", member.Token); rec.Code != http.StatusNoContent {
			t.Fatalf("logout: status = %d", rec.Code)
		}
		if code := app.closeCode(t); code != closeTunnelRevoked {
			t.Errorf("close code = %d, want %d", code, closeTunnelRevoked)
		}
	})

	t.Run("project access lost", func(t *testing.T) {
		f := newTunnelFixture(t, "tunnel-removed", fast)
		endpoint := f.liveEndpoint(t, "")
		member := f.newUser(t, "tunnel-removed-member@example.com")
		f.addMember(t, uuid.MustParse(f.team.ID), uuid.MustParse(member.User.ID))
		app := startFakeApp(t, f.mustDial(t, member.Token, endpoint.ID), nil)

		rec := do(t, f.handler, http.MethodDelete, "/api/v1/teams/"+f.team.ID+"/members/"+member.User.ID, "", f.owner.Token)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("removing member: status = %d (body: %s)", rec.Code, rec.Body)
		}
		if code := app.closeCode(t); code != closeTunnelRevoked {
			t.Errorf("close code = %d, want %d", code, closeTunnelRevoked)
		}
	})
}

func TestTunnelPingPong(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-pingpong", nil)
	endpoint := f.liveEndpoint(t, "")
	conn := f.mustDial(t, f.owner.Token, endpoint.ID)
	app := startFakeApp(t, conn, nil)

	cases := []struct{ ping, pong string }{
		{`{"type":"ping","t":1733312345678.125}`, `{"type":"pong","t":1733312345678.125}`},
		{`{"type":"ping","t":"opaque-123"}`, `{"type":"pong","t":"opaque-123"}`},
		{`{"type":"ping","t":{"sent":[1,2,{"x":null}],"n":"a"}}`, `{"type":"pong","t":{"sent":[1,2,{"x":null}],"n":"a"}}`},
		{`{"type":"ping"}`, `{"type":"pong"}`},
	}
	for _, c := range cases {
		if err := conn.Write(t.Context(), websocket.MessageText, []byte(c.ping)); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-app.pongs:
			if string(got) != c.pong {
				t.Errorf("ping %s: pong = %s, want %s", c.ping, got, c.pong)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no pong for %s", c.ping)
		}
	}
}

func TestTunnelRoundTripFidelity(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-fidelity", nil)
	endpoint := f.liveEndpoint(t, "")

	// Every byte value, in both directions.
	binary := make([]byte, 512)
	for i := range binary {
		binary[i] = byte(i)
	}
	reversed := make([]byte, len(binary))
	for i, b := range binary {
		reversed[len(binary)-1-i] = b
	}

	app := startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), func(frame tunnelRequestFrame) replyFrame {
		return replyFrame{
			"status": 201,
			"headers": []capturedHeader{
				{Key: "Content-Type", Value: "application/octet-stream"},
				{Key: "X-Multi", Value: "one"},
				{Key: "X-Multi", Value: "two"},
				{Key: "Connection", Value: "X-Hop"},
				{Key: "X-Hop", Value: "named by Connection"},
				{Key: "Keep-Alive", Value: "timeout=5"},
				{Key: "Transfer-Encoding", Value: "chunked"},
				{Key: "Content-Length", Value: "999999"},
				{Key: "X-Ghostman-Capture-Id", Value: "spoofed"},
			},
			"body_b64": base64.StdEncoding.EncodeToString(reversed),
			"timings": map[string]any{
				"app_ms": 4.5, "connect_ms": 0.5, "wait_ms": 3, "download_ms": 1, "reused": true, "extra": "kept",
			},
		}
	})

	got := f.send(t, http.MethodPut, endpoint.Slug, "/orders/7?x=1&y=two", binary, http.Header{
		"X-Sender": {"a", "b"},
	})

	frame := app.frame(t)
	body, _ := base64.StdEncoding.DecodeString(frame.BodyB64)
	if frame.ID != got.captureID || frame.Method != http.MethodPut || frame.Path != "/orders/7" || frame.Query != "x=1&y=two" || !bytes.Equal(body, binary) {
		t.Errorf("frame = {id %d, %s %s ? %s, %d body bytes}, want capture %d PUT /orders/7 ? x=1&y=two with the binary body",
			frame.ID, frame.Method, frame.Path, frame.Query, len(body), got.captureID)
	}
	var frameHeaders []capturedHeader
	_ = json.Unmarshal(frame.Headers, &frameHeaders)
	if !hasHeader(frameHeaders, "X-Sender", "a") || !hasHeader(frameHeaders, "X-Sender", "b") || frameHeaders[0].Key != "Host" {
		t.Errorf("frame headers = %+v, want Host first and both X-Sender values", frameHeaders)
	}

	if got.status != http.StatusCreated || !bytes.Equal(got.body, reversed) {
		t.Fatalf("sender got %d with %d bytes, want 201 with the app's binary body", got.status, len(got.body))
	}
	if v := got.header.Values("X-Multi"); len(v) != 2 || v[0] != "one" || v[1] != "two" {
		t.Errorf("X-Multi = %v, want [one two]", v)
	}
	for _, name := range []string{"X-Hop", "Keep-Alive", "Transfer-Encoding"} {
		if got.header.Get(name) != "" {
			t.Errorf("hop-by-hop %s reached the sender", name)
		}
	}
	if got.header.Get("Content-Length") != strconv.Itoa(len(reversed)) {
		t.Errorf("Content-Length = %q, want the real length", got.header.Get("Content-Length"))
	}
	if got.header.Get(captureIDHeader) != strconv.FormatInt(got.captureID, 10) || got.captureID == 0 {
		t.Errorf("capture id header = %q, want the real capture id", got.header.Get(captureIDHeader))
	}

	capture := f.recordedCapture(t, endpoint.ID, got.captureID)
	if capture.RespondedVia != respondedTunnel || *capture.RespStatus != 201 {
		t.Errorf("responded_via %q, resp_status %d; want tunnel, 201", capture.RespondedVia, *capture.RespStatus)
	}
	if !bytes.Equal(capture.RespBody, reversed) || capture.RespBodySize != int32(len(reversed)) || capture.RespTruncated {
		t.Errorf("snapshot body: %d bytes, size %d, truncated %v", len(capture.RespBody), capture.RespBodySize, capture.RespTruncated)
	}
	var snapshot []capturedHeader
	if err := json.Unmarshal(capture.RespHeaders, &snapshot); err != nil {
		t.Fatalf("resp_headers: %v", err)
	}
	if !hasHeader(snapshot, "X-Multi", "one") || !hasHeader(snapshot, "X-Multi", "two") ||
		!hasHeader(snapshot, captureIDHeader, strconv.FormatInt(got.captureID, 10)) ||
		hasHeader(snapshot, "X-Hop", "named by Connection") || hasHeader(snapshot, "Keep-Alive", "timeout=5") {
		t.Errorf("resp_headers = %+v, want the headers as written", snapshot)
	}

	var timings map[string]json.RawMessage
	if err := json.Unmarshal(capture.CaptureTimings, &timings); err != nil {
		t.Fatalf("capture_timings: %v", err)
	}
	for _, key := range []string{"total_ms", "body_read_ms", "tunnel_ms", "respond_ms"} {
		if jsonNumber(timings[key]) == nil {
			t.Errorf("capture_timings.%s = %s, want a number", key, timings[key])
		}
	}
	var appTimings map[string]any
	_ = json.Unmarshal(timings["app"], &appTimings)
	if appTimings["extra"] != "kept" || appTimings["reused"] != true || appTimings["wait_ms"] != 3.0 {
		t.Errorf("capture_timings.app = %s, want the app's object verbatim", timings["app"])
	}

	summaries := f.captureSummaries(t, endpoint.ID)
	if len(summaries) != 1 {
		t.Fatalf("%d summaries, want 1", len(summaries))
	}
	s := summaries[0]
	if s.RespondedVia != respondedTunnel || s.RespStatus == nil || *s.RespStatus != 201 ||
		s.TotalMs == nil || s.TunnelMs == nil || s.WaitMs == nil || *s.WaitMs != 3 {
		t.Errorf("summary = %+v, want tunnel/201 with total_ms, tunnel_ms and wait_ms 3", s)
	}
}

func hasHeader(headers []capturedHeader, key, value string) bool {
	for _, h := range headers {
		if http.CanonicalHeaderKey(h.Key) == http.CanonicalHeaderKey(key) && h.Value == value {
			return true
		}
	}
	return false
}

// proxyingApp behaves like the desktop app: it replays each frame against
// target and measures the exchange with httptrace. ?pre=<duration> in the
// captured query delays the reply after the local request.
func proxyingApp(target string) func(tunnelRequestFrame) replyFrame {
	client := &http.Client{Timeout: 10 * time.Second}

	return func(frame tunnelRequestFrame) replyFrame {
		start := time.Now()
		body, _ := base64.StdEncoding.DecodeString(frame.BodyB64)

		var connectStart, connectDone, wrote, firstByte time.Time
		reused := false
		trace := &httptrace.ClientTrace{
			ConnectStart:         func(string, string) { connectStart = time.Now() },
			ConnectDone:          func(string, string, error) { connectDone = time.Now() },
			GotConn:              func(info httptrace.GotConnInfo) { reused = info.Reused },
			WroteRequest:         func(httptrace.WroteRequestInfo) { wrote = time.Now() },
			GotFirstResponseByte: func() { firstByte = time.Now() },
		}

		ctx := httptrace.WithClientTrace(context.Background(), trace)
		req, _ := http.NewRequestWithContext(ctx, frame.Method, target+frame.Path+"?"+frame.Query, bytes.NewReader(body))
		resp, err := client.Do(req)
		if err != nil {
			return replyFrame{"status": 502, "body_b64": ""}
		}
		respBody, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		done := time.Now()

		query, _ := url.ParseQuery(frame.Query)
		if pre, err := time.ParseDuration(query.Get("pre")); err == nil {
			time.Sleep(pre)
		}

		ms := func(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }
		return replyFrame{
			"status":   resp.StatusCode,
			"headers":  []capturedHeader{{Key: "Content-Type", Value: resp.Header.Get("Content-Type")}},
			"body_b64": base64.StdEncoding.EncodeToString(respBody),
			"timings": map[string]any{
				"app_ms":      ms(time.Since(start)),
				"connect_ms":  ms(connectDone.Sub(connectStart)),
				"wait_ms":     ms(firstByte.Sub(wrote)),
				"download_ms": ms(done.Sub(firstByte)),
				"reused":      reused,
			},
		}
	}
}

func TestTunnelTimingPlausibility(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-timing", nil)
	endpoint := f.liveEndpoint(t, "")

	// The developer's local server: ?delay=<duration> before answering.
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay, err := time.ParseDuration(r.URL.Query().Get("delay")); err == nil {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "local says hi")
	}))
	t.Cleanup(local.Close)

	startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), proxyingApp(local.URL))

	type measured struct{ total, tunnel, app, wait float64 }
	measure := func(query string) measured {
		t.Helper()
		got := f.send(t, http.MethodPost, endpoint.Slug, "/hook?"+query, []byte("{}"), nil)
		if got.status != http.StatusOK || string(got.body) != "local says hi" {
			t.Fatalf("%s: sender got %d %q, want the local server's reply", query, got.status, got.body)
		}
		capture := f.recordedCapture(t, endpoint.ID, got.captureID)
		var timings struct {
			TotalMs  float64 `json:"total_ms"`
			TunnelMs float64 `json:"tunnel_ms"`
			App      struct {
				AppMs  float64 `json:"app_ms"`
				WaitMs float64 `json:"wait_ms"`
			} `json:"app"`
		}
		if err := json.Unmarshal(capture.CaptureTimings, &timings); err != nil {
			t.Fatalf("capture_timings: %v", err)
		}
		m := measured{total: timings.TotalMs, tunnel: timings.TunnelMs, app: timings.App.AppMs, wait: timings.App.WaitMs}
		// Each span contains the next: sender total > server tunnel wait >
		// app handling > local server wait.
		if m.total < m.tunnel || m.tunnel < m.app || m.app < m.wait {
			t.Errorf("%s: implausible nesting %+v, want total >= tunnel >= app >= wait", query, m)
		}
		return m
	}

	const delay = 300.0 // ms
	base := measure("x=1")
	slowHandler := measure("delay=300ms")
	slowApp := measure("pre=300ms")

	if slowHandler.wait < delay || slowHandler.wait < base.wait+delay*0.8 {
		t.Errorf("handler delay: wait_ms %.1f (base %.1f), want it grown by about %.0f", slowHandler.wait, base.wait, delay)
	}
	if slowHandler.tunnel < delay {
		t.Errorf("handler delay: tunnel_ms %.1f, want at least %.0f", slowHandler.tunnel, delay)
	}
	if slowApp.app < delay || slowApp.tunnel < delay {
		t.Errorf("reply delay: app_ms %.1f, tunnel_ms %.1f, want both at least %.0f", slowApp.app, slowApp.tunnel, delay)
	}
	if slowApp.wait > delay/2 {
		t.Errorf("reply delay: wait_ms %.1f grew, want only app_ms and tunnel_ms to", slowApp.wait)
	}
}

func TestTunnelFallback(t *testing.T) {
	const timeout = 400 * time.Millisecond
	f := newTunnelFixture(t, "tunnel-fallback", func(a *api) {
		a.tunnels.replyTimeout = timeout
	})
	endpoint := f.liveEndpoint(t, `{"resp_status":202,"resp_body":"configured","resp_headers":[{"key":"X-Configured","value":"yes","enabled":true}]}`)

	assertFallback := func(t *testing.T, got sent) {
		t.Helper()
		if got.status != http.StatusAccepted || string(got.body) != "configured" || got.header.Get("X-Configured") != "yes" {
			t.Fatalf("sender got %d %q, want the configured 202 response", got.status, got.body)
		}
		capture := f.recordedCapture(t, endpoint.ID, got.captureID)
		if capture.RespondedVia != respondedTunnelFallback || *capture.RespStatus != 202 || string(capture.RespBody) != "configured" {
			t.Errorf("recorded %q %d %q, want tunnel_fallback with the configured response", capture.RespondedVia, *capture.RespStatus, capture.RespBody)
		}
		var snapshot []capturedHeader
		_ = json.Unmarshal(capture.RespHeaders, &snapshot)
		if !hasHeader(snapshot, "X-Configured", "yes") {
			t.Errorf("resp_headers = %+v, want the configured headers", snapshot)
		}
		var timings map[string]json.RawMessage
		_ = json.Unmarshal(capture.CaptureTimings, &timings)
		if string(timings["tunnel_ms"]) != "null" || timings["app"] != nil {
			t.Errorf("capture_timings = %s, want tunnel_ms null and no app object", capture.CaptureTimings)
		}
	}

	t.Run("timeout", func(t *testing.T) {
		conn := f.mustDial(t, f.owner.Token, endpoint.ID)
		app := startFakeApp(t, conn, func(tunnelRequestFrame) replyFrame { return nil })

		got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("x"), nil)
		app.frame(t)
		if got.elapsed < timeout || got.elapsed > timeout+time.Second {
			t.Errorf("answered after %s, want just past the %s deadline", got.elapsed, timeout)
		}
		assertFallback(t, got)
		// A late reply is dropped quietly; the tunnel stays up.
		late, _ := json.Marshal(replyFrame{"type": "resp", "id": got.captureID, "status": 200, "body_b64": ""})
		_ = conn.Write(t.Context(), websocket.MessageText, late)
		time.Sleep(50 * time.Millisecond)
		if !f.api.tunnels.connected(uuid.MustParse(endpoint.ID)) {
			t.Error("a late reply closed the tunnel")
		}
	})

	t.Run("tunnel dropped mid-flight", func(t *testing.T) {
		f.api.tunnels.replyTimeout = 10 * time.Second
		defer func() { f.api.tunnels.replyTimeout = timeout }()

		conn := f.mustDial(t, f.owner.Token, endpoint.ID)
		startFakeApp(t, conn, func(tunnelRequestFrame) replyFrame {
			_ = conn.CloseNow()
			return nil
		})

		got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("x"), nil)
		if got.elapsed > 2*time.Second {
			t.Errorf("answered after %s, want at once when the tunnel drops", got.elapsed)
		}
		assertFallback(t, got)
		f.waitConnected(t, endpoint.ID, false)
	})

	malformed := map[string]replyFrame{
		"status not a number": {"status": "200", "body_b64": ""},
		"status 1xx":          {"status": 101, "body_b64": ""},
		"status over 599":     {"status": 600, "body_b64": ""},
		"bad base64":          {"status": 200, "body_b64": "%%%"},
		"bad header name":     {"status": 200, "headers": []capturedHeader{{Key: "Bad Header", Value: "x"}}},
		"header injection":    {"status": 200, "headers": []capturedHeader{{Key: "X-A", Value: "a\r\nSet-Cookie: x=1"}}},
		"headers not a list":  {"status": 200, "headers": map[string]string{"X-A": "a"}},
	}
	for name, reply := range malformed {
		t.Run("malformed reply: "+name, func(t *testing.T) {
			f.api.tunnels.replyTimeout = 10 * time.Second
			defer func() { f.api.tunnels.replyTimeout = timeout }()

			startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), func(tunnelRequestFrame) replyFrame {
				out := replyFrame{}
				for k, v := range reply {
					out[k] = v
				}
				return out
			})

			got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("x"), nil)
			if got.elapsed > 2*time.Second {
				t.Errorf("answered after %s, want at once on a malformed reply", got.elapsed)
			}
			assertFallback(t, got)
		})
	}

	t.Run("bad app timings keep the reply", func(t *testing.T) {
		startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), func(tunnelRequestFrame) replyFrame {
			return replyFrame{"status": 200, "body_b64": base64.StdEncoding.EncodeToString([]byte("app")), "timings": "fast"}
		})
		got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("x"), nil)
		if string(got.body) != "app" {
			t.Fatalf("sender got %q, want the app's reply", got.body)
		}
		capture := f.recordedCapture(t, endpoint.ID, got.captureID)
		if capture.RespondedVia != respondedTunnel || strings.Contains(string(capture.CaptureTimings), `"app"`) {
			t.Errorf("recorded %q with timings %s, want tunnel without an app object", capture.RespondedVia, capture.CaptureTimings)
		}
	})
}

func TestTunnelMultiplexing(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-mux", nil)
	endpoint := f.liveEndpoint(t, "")

	const senders = 20
	// Replies go out in roughly reverse order of arrival, so they interleave.
	startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), func(frame tunnelRequestFrame) replyFrame {
		body, _ := base64.StdEncoding.DecodeString(frame.BodyB64)
		n, _ := strconv.Atoi(strings.TrimPrefix(string(body), "n="))
		time.Sleep(time.Duration(senders-n) * 15 * time.Millisecond)
		return replyFrame{
			"status":   200,
			"headers":  []capturedHeader{{Key: "X-Echo-Id", Value: strconv.FormatInt(frame.ID, 10)}},
			"body_b64": base64.StdEncoding.EncodeToString([]byte("echo:" + string(body))),
		}
	})

	var wg sync.WaitGroup
	results := make([]sent, senders)
	for i := range senders {
		wg.Go(func() {
			results[i] = f.send(t, http.MethodPost, endpoint.Slug, "/", []byte(fmt.Sprintf("n=%d", i)), nil)
		})
	}
	wg.Wait()

	for i, got := range results {
		if want := fmt.Sprintf("echo:n=%d", i); string(got.body) != want {
			t.Errorf("sender %d got %q, want %q", i, got.body, want)
		}
		if echoed := got.header.Get("X-Echo-Id"); echoed != strconv.FormatInt(got.captureID, 10) {
			t.Errorf("sender %d: capture %d got the reply for %s", i, got.captureID, echoed)
		}
	}
}

func TestTunnelOversizedBodyIsNotTunneled(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-oversized", nil)
	endpoint := f.liveEndpoint(t, `{"resp_body":"configured"}`)
	app := startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), echoReply)

	got := f.send(t, http.MethodPost, endpoint.Slug, "/", bytes.Repeat([]byte("a"), maxStoredCaptureBody+1), nil)
	if got.status != http.StatusOK || string(got.body) != "configured" {
		t.Fatalf("sender got %d %q, want the configured response", got.status, got.body)
	}
	app.assertNoFrame(t)

	capture := f.recordedCapture(t, endpoint.ID, got.captureID)
	if capture.RespondedVia != respondedTunnelFallback || !capture.BodyTruncated {
		t.Errorf("responded_via %q, body_truncated %v; want tunnel_fallback, true", capture.RespondedVia, capture.BodyTruncated)
	}

	// Exactly at the cap still tunnels.
	got = f.send(t, http.MethodPost, endpoint.Slug, "/", bytes.Repeat([]byte("b"), maxStoredCaptureBody), nil)
	if len(got.body) != maxStoredCaptureBody {
		t.Fatalf("at the cap: sender got %d bytes, want the 1 MiB echo", len(got.body))
	}
	app.frame(t)
}

func TestCaptureStaticSnapshot(t *testing.T) {
	f := newTunnelFixture(t, "capture-snapshot", nil)
	endpoint := f.createWebhook(t, f.owner.Token, f.project.ID, map[string]any{"name": "Static"})
	f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{
		"resp_status": 201,
		"resp_body": "hello",
		"resp_headers": [
			{"key":"X-On","value":"1","enabled":true},
			{"key":"X-Off","value":"0","enabled":false},
			{"key":"Content-Length","value":"999","enabled":true}
		]}`)

	got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("payload"), nil)
	// The sender's view is what it always was.
	if got.status != http.StatusCreated || string(got.body) != "hello" || got.header.Get("X-On") != "1" ||
		got.header.Get("X-Off") != "" || got.header.Get("Content-Length") != "5" {
		t.Fatalf("sender got %d %q %v", got.status, got.body, got.header)
	}

	capture := f.recordedCapture(t, endpoint.ID, got.captureID)
	if capture.RespondedVia != respondedStatic || *capture.RespStatus != 201 || string(capture.RespBody) != "hello" ||
		capture.RespBodySize != 5 || capture.RespTruncated {
		t.Errorf("snapshot %q %d %q size %d", capture.RespondedVia, *capture.RespStatus, capture.RespBody, capture.RespBodySize)
	}
	var snapshot []capturedHeader
	_ = json.Unmarshal(capture.RespHeaders, &snapshot)
	if !hasHeader(snapshot, "X-On", "1") || hasHeader(snapshot, "X-Off", "0") || hasHeader(snapshot, "Content-Length", "999") ||
		!hasHeader(snapshot, captureIDHeader, strconv.FormatInt(got.captureID, 10)) {
		t.Errorf("resp_headers = %+v, want the headers as written", snapshot)
	}

	var timings map[string]json.RawMessage
	if err := json.Unmarshal(capture.CaptureTimings, &timings); err != nil {
		t.Fatalf("capture_timings: %v", err)
	}
	for _, key := range []string{"total_ms", "body_read_ms", "respond_ms"} {
		if n := jsonNumber(timings[key]); n == nil || *n < 0 {
			t.Errorf("capture_timings.%s = %s, want a measured number", key, timings[key])
		}
	}
	if string(timings["tunnel_ms"]) != "null" || timings["app"] != nil {
		t.Errorf("capture_timings = %s, want tunnel_ms null and no app", capture.CaptureTimings)
	}

	s := f.captureSummaries(t, endpoint.ID)[0]
	if s.RespondedVia != respondedStatic || *s.RespStatus != 201 || s.TotalMs == nil || s.TunnelMs != nil || s.WaitMs != nil {
		t.Errorf("summary = %+v, want static/201 with only total_ms", s)
	}

	// A bodiless status records no body.
	f.mustPatchWebhook(t, f.owner.Token, endpoint.ID, `{"resp_status":204}`)
	got = f.send(t, http.MethodPost, endpoint.Slug, "/", nil, nil)
	capture = f.recordedCapture(t, endpoint.ID, got.captureID)
	if *capture.RespStatus != 204 || capture.RespBody != nil || capture.RespBodySize != 0 {
		t.Errorf("204 snapshot: status %d, body %q, size %d", *capture.RespStatus, capture.RespBody, capture.RespBodySize)
	}
}

func TestTunnelRateLimitPrecedesTunneling(t *testing.T) {
	f := newTunnelFixture(t, "tunnel-limit", func(a *api) {
		a.captureLimiter = ratelimit.New(0.01, 1)
	})
	endpoint := f.liveEndpoint(t, "")
	app := startFakeApp(t, f.mustDial(t, f.owner.Token, endpoint.ID), echoReply)

	if got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("first"), nil); string(got.body) != "first" {
		t.Fatalf("first: sender got %d %q, want the app's echo", got.status, got.body)
	}
	app.frame(t)

	if got := f.send(t, http.MethodPost, endpoint.Slug, "/", []byte("second"), nil); got.status != http.StatusTooManyRequests {
		t.Fatalf("second: status = %d, want 429", got.status)
	}
	app.assertNoFrame(t)
	if n := len(f.storedCaptures(t, endpoint.ID)); n != 1 {
		t.Errorf("%d captures stored, want 1", n)
	}
}
