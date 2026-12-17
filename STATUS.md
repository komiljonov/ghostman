# Ghostman feature status

Audited 2026-11-26 from the code: server `ghostman` at `fab939e` (main), app
`ghostman-app` at `d9231a4` (main) plus an uncommitted working tree (marked
**WIP** below). Sessions that complete or change a feature must update this
file in the same branch.

Updated 2026-11-26: server path_params retired, `GET /projects/{id}/variable-keys`
added; the app's path/dynamic-variable WIP is now committed (`f724837`). App
lint/test results below are from the audit and were not re-run since.

Updated 2026-11-26: app `36a3f70` retires path variables (one-time URL sweep into
`{{vars}}`), translates Postman scripts on import (pm → gm), and adds "Add missing
variables" on top of `GET /projects/{id}/variable-keys`; app lint, Go + frontend tests
and `frontend:check` green at that commit.

Updated 2026-12-04: server Tunnels (live webhook forwarding over WebSocket,
endpoint modes, response snapshots, capture timings). The app side is not
built yet.

Updated 2026-12-04: app `7dcb93c` implements the tunnel client (live forwarding, modes,
pause, ping banding, measured timings; "Tunnels" in the UI). Verified end to end against
a local server at `7177e20` (ws); not yet against the deployed server (wss).

Updated 2026-12-04: app `c6c76f3` applies the Ghostman brand (palette tokens, mark,
wordmark, bundled Space Grotesk 600, new app icon); app lint, Go + frontend tests and
`frontend:check` green at that commit.

Updated 2026-12-04: server app releases (history, binary hosting, token-protected
publish). The app's updater is not built yet.

Updated 2026-12-04: app `8fe0eaf` adds versioning, release tooling and in-app updates
(`internal/updater`, `updates.go`, `cmd/release`, `cmd/release-keygen`, `task new_release`,
`.github/workflows/release.yml`). Verified end to end against a local server with a
throwaway keypair (publish --ci / --local, add-only re-run, popup → update → restart,
tampered byte refused, skip, yank); app lint, Go + frontend tests and `frontend:check` green.

Updated 2026-12-04: app `0e1e146` adds the GitHub Actions release pipeline (build matrix
windows-latest + ubuntu-22.04/WebKitGTK 4.1 → one publish job, workflow_dispatch re-run,
job summary) and commits the production release public key. First real run (tag `v1.0.0`):
both builds green, publish **blocked by production nginx** (see Partial / flagged). Tag
`v1.0.0` is pushed; nothing is published yet (`GET /releases` = `[]`).

Updated 2026-12-04: nginx now routes `/api/v1/admin/releases` to the Ghostman server; 1.0.0
is published on the update server and mirrored as a GitHub Release (app `1d9959a`,
`cmd/release mirror`).

Updated 2026-12-04: server cascading timeout setting `{mode: inherit|global|custom,
timeout_ms}` on folders + requests. App `0939712` wires it end to end: resolver + Timeout row
(request Settings tab, folder Settings…), local global default (Settings, 1–600 s, default 30),
one overall deadline per send naming its source, codegen uses it. Verified against a local
server with a stalling endpoint and two accounts. Same merge: `task new_release` promotes
`## Unreleased` in CHANGELOG.md to the version's section when it has none.

Updated 2026-12-17: server admin dashboard (`/dashboard`, `ADMIN_EMAILS` sessions):
growth analytics, user/project lists with counts, activity tracking (`last_active_at` on
users + projects, `user_activity_days`). Not deployed yet.

Evidence paths: `server:` = this repo, `app:` = `../ghostman-app`.

## Implemented

### Sync / domain (server)

- Accounts: register, login (rate-limited), logout, `GET /me`; bearer tokens stored as SHA-256, 30-day TTL, hourly expired-session sweep — server: `users`/`sessions` (migration `20260812145917`), `internal/auth/token.go`, `internal/db/sessions_cleanup.go`
- Teams: CRUD, owner = `teams.owner_id` (no role column), member removal, per-member project access — server: `teams`/`team_members` (`20260812153301`), `POST|GET|PATCH|DELETE /teams…`, `DELETE /teams/{team_id}/members/{user_id}`, `PUT /teams/{team_id}/members/{user_id}/access`
- Invitations: create/list per team, `GET /me/invitations`, accept/reject/delete, pending-only uniqueness, no email delivery — server: `team_invitations` (`20260812162410`), `internal/api/invitations.go`
- Projects: CRUD, reorder (1-based), explicit access grants, 404-not-403 access rule — server: `projects`/`project_access` (`20260813054612`), `internal/authz/authz.go`
- Folders: tree via nullable `parent_id`, move (cycle-checked), reorder (1-based) under `LockProject` — server: `folders` (`20260925085121`), `internal/api/folders.go`
- Environments + variables: case-insensitive unique names/keys, 0-based order, secrets key-only (CHECK `environment_variables_secret_no_value`) — server: `20260925092937_environments.sql`, `internal/api/environments.go`
- Requests: name/method/url/folder/order, move, 0-based reorder — server: `requests` (`20260925102950`), `internal/api/requests.go`
- Request headers + query params: `{key, value, enabled}` rows, ≤100 rows — server: `internal/api/key_value_rows.go`
- Request body: tagged union `none|raw|form|multipart`; multipart file rows hold a display name only — server: `internal/api/request_body.go`, `multipart_rows.go`
- Variable keys: `GET /projects/{id}/variable-keys` → sorted distinct `{{key}}` keys from urls, rows, text bodies, all auth fields (any type) of requests + folders, plus `gm.environment.get/set/unset` literals in scripts; `{{$…}}` excluded — server: `ListProjectVariableSources` (`internal/db/queries/variable_keys.sql`), `internal/api/variable_keys.go`
- Path params retired: `requests.path_params` added (`20261126132415`) and dropped (`20261126150353`); PATCH with `path_params` is now a 400 unknown field — server: `internal/db/migrations/20261126150353_drop_request_path_params.sql`
- Cascading `follow_redirects` (`inherit|global|on|off`) on folders + requests — server: `20261007061918_follow_redirects.sql`, `internal/api/node_settings.go`
- Cascading auth on folders + requests: `inherit|none|bearer|basic|api_key|jwt` (jwt = template HS256/384/512, client signs) — server: `20261007081844_auth_config.sql`, `20261027054206_auth_jwt.sql`, `internal/api/node_auth.go`
- Cascading timeout setting `{mode: inherit|global|custom, timeout_ms 1000..600000}` on folders + requests; value NULL unless custom (CHECK `<table>_timeout_ms_custom`); in both lists + `GET /requests/{id}` — server: `20261204150000_node_timeout.sql`, `internal/api/node_timeout.go`. App: wired (`0939712`).
- Cascading proxy setting `{mode: inherit|global|none|proxy, proxy_id}` + per-project proxy objects (`http|https|socks5`, no password column) — server: `proxies` (`20261023054104`), `/projects/{id}/proxies`, `/proxies/{id}`, `PUT /proxies/order`
- Response filter (jq text, opaque, ≤2048) on requests — server: `20261008110019_response_filter.sql`
- Pre/post scripts (accumulating, ≤32768) on folders + requests — server: `20261013090131_scripts.sql`, `internal/api/node_scripts.go`
- Saved response examples: CRUD, summaries list, 0-based order, 1 MiB base64 body cap, `example_count` on request detail + project list — server: `request_examples` (`20261028092416`), `internal/api/examples.go`
- Webhook endpoints: ≤20 per project, random 10-char slug, configured response (status/headers/body ≤64 KiB), captures list/get/clear — server: `webhook_endpoints`/`webhook_captures` (`20261013115319`), `internal/api/webhooks.go`
- App releases: `app_releases` + `app_release_assets` (`20261204120000`); public `GET /releases`, `/releases/latest?os=&arch=` (semver, skips yanked and platforms without an asset), `/releases/{version}/download/{os}/{arch}` (ServeContent, Range, ETag = sha256); `POST /admin/releases` (multipart, RELEASE_TOKEN, 300 MiB streamed, add-only re-publish, all-or-nothing), `DELETE /admin/releases/{version}` (yank); admin 5/min, downloads 60/min per IP — server: `internal/api/releases.go`, `internal/db/app_releases.go`
- Tunnels: endpoint `mode` `static|live`; `GET /webhooks/{id}/tunnel` WebSocket (coder/websocket), one per endpoint (newest replaces, close 4000), 30 s pings + session/access/mode re-check, app ping→pong echo; live captures forwarded as `req` frames and answered with the app's `resp` (15 s deadline, else the configured response as `tunnel_fallback`; bodies over 1 MiB never forwarded); `tunnel_connected` on GET — server: `20261204093012_webhook_tunnels.sql`, `internal/api/tunnel.go`, `capture.go`
- Capture response snapshot + timings on every capture: `responded_via`, `resp_status/headers/body` (1 MiB kept), `capture_timings` (`total_ms, body_read_ms, tunnel_ms, respond_ms`, app object verbatim); summaries carry `total_ms/tunnel_ms/wait_ms` — server: `RecordWebhookCaptureResponse`, `internal/api/webhooks.go` (`timingChips`)
- Server meta + health: `GET /api/v1/meta` (hooks domains), `GET /healthz` (DB ping + version), `GET /api/v1/hello` — server: `internal/api/routes.go`, `webhooks.go:128`

### Editor (app)

- Brand: palette in `tokens.css` only (dark Ink/Night/Ghost/Mist + Spectral accent; light Ghost/white/Ink + Spectral Deep), text pairs ≥ 4.5:1; mark `GHOST_MARK_PATH` + `BrandMark.tsx` in the top bar (with the lowercase wordmark), auth screens and empty states; Space Grotesk 600 bundled locally (`@fontsource/space-grotesk`, no network); app icon `build/appicon.png`, `build/windows/icon.ico` (16–256 px) — app: `frontend/src/tokens.css`, `frontend/src/components/BrandMark.tsx`

- Tab kinds `request | env | env_list | history | webhook | proxy` (no folder tab; folder settings are a modal) — app: `frontend/src/tabModel.ts:4`, `FolderSettingsModal.tsx`
- Request sub-tabs Params, Headers, Body, Auth, Scripts, Settings (follow redirects, proxy), History, Examples — app: `frontend/src/components/RequestEditor.tsx:96-103`
- Response pane Body / Headers / Console, jq filter bar, timing dropdown, Ctrl+F search — app: `frontend/src/components/ResponseView.tsx`
- Code generation dialog: curl (multiline/one-line, optional `-x`), JS fetch, Python requests, Go net/http — app: `internal/codegen/{curl,fetch,python,gocode}.go`, `CodegenPanel.tsx`
- Split editor groups, per-tab debounced autosave — app: `EditorGroups.tsx`, `frontend/src/autosave.ts`
- Sidebar: project tree (folders → requests → examples), docked Webhooks and Proxies panels; environments in top-bar `EnvSwitcher`; History and Import in the profile menu — app: `ProjectTree.tsx`, `frontend/src/sidebarPanels.ts:13-15`, `MainScreen.tsx:328-340`
- Global shortcuts: Ctrl/Cmd+Enter send, Ctrl+Tab / Ctrl+Shift+Tab, Ctrl/Cmd+W, Ctrl/Cmd+\ split, Ctrl/Cmd+1..9 focus group; tree Ctrl/Cmd+E rename, Ctrl/Cmd+D duplicate, Delete — app: `frontend/src/tabModel.ts:152-161`, `frontend/src/treeNav.ts`
- Request duplicate and "restore from history", composed client-side (create + patch; no server copy endpoint) — app: `internal/api/duplicate.go`
- Import (Postman, OpenAPI) with conversion warnings — app: `internal/importer/`; Postman `:key` / OpenAPI `{p}` path segments become `{{variables}}` (a url.variable `{{ref}}` value is kept silently; a literal value → `{{key}}` + warning); Postman pre-request / test scripts imported into pre/post scripts, translated pm → gm where equivalent, the rest kept as `// [postman]` comment lines (whole script commented when it would not stay valid) — app: `internal/importer/pmscript.go`, `mapper.go` (`pathVariables`, `mapScripts`)
- "Add missing variables" (environment tab header): `variable-keys` minus the env's keys (secret counts as present, case-insensitive), checkbox list, created as regular variables with "" — app: `missing_variables.go`, `internal/envs/missing.go`, `MissingVariablesModal.tsx`
- Path variables retired: `:id` is plain text; a one-time per-project sweep (inside the workspace load) PATCHes `:key` URL segments to the history-cached value or `{{key}}`; `{{vars}}` are inserted as typed (no path-escaping) — app: `path_sweep.go`, `internal/pathsweep/`
- Webhook captures polled every 2 s per open webhook tab, paused when unfocused — app: `frontend/src/webhookPoll.ts`
- Agent access (MCP): a local MCP server inside the app (official Go SDK, Streamable HTTP), off by default. It listens on 127.0.0.1 only, guards Host and Origin, and needs a bearer token. It has 39 tools over the open project (tree, requests, environments, sends, history, examples, proxies, import, read-only tunnels). Every tool goes through the existing `/api/v1` client with the app's session; no server changes. Secret values and proxy passwords are never exposed — app: `internal/mcp/`, `agent_access.go`, `agent_tools*.go`, `internal/cascade/`

### Engine (app, Go)

- Manual redirect chain, ≤10 hops, per-hop trace (DNS/connect/TLS/wait/download, reuse, remote addr, failed phase), sensitive headers dropped cross-host — app: `internal/engine/engine.go`, `redirect.go`, `trace.go`
- Cascading send timeout (request → folders → local global default, 30 s): ONE overall deadline per send over the whole redirect chain, error names the limit + source ("set on folder 'x'" / "global default"); dial 10 s, TLS 10 s — app: `internal/engine/engine.go`, `timeouts.go`, `frontend/src/timeoutSettings.ts`
- Proxy http/https (Basic auth incl. CONNECT) and socks5 (user/pass), bypass list with `*.domain` — app: `internal/engine/proxy.go`
- Auth bearer/basic/api_key(header|query)/jwt; JWT signed at send time with golang-jwt (HS256/384/512, base64 secret) — app: `internal/engine/auth.go`, `jwt.go`
- Multipart streamed from disk, re-opened for 307/308 — app: `internal/engine/multipart.go`
- `{{var}}` resolution: env variables + local secret overlay, unknown tokens left literal and reported; built from the server per send (online-only) — app: `internal/engine/resolve.go`, `internal/envs/envs.go`
- jq filter via gojq (1 s, 256 KiB preview, 200k outputs) — app: `internal/filter/filter.go`
- Scripts: goja VM per script, 2 s budget, `gm.environment/request/response/crypto/console`, no network/fs — app: `internal/scripting/`
- Body limits: 256 KiB UI preview, 20 MB full body — app: `internal/engine/engine.go:28-33`

### Local-only (app SQLite, `internal/store/migrations/`)

- `history.source` (`user` | `agent`, default `user`): sends made through Agent access — app: 00016
- `history`: full send log (template + resolved request, response, timings, auth, console, proxy) with entry/size caps — app: 00001/00006/00008–00010/00012, `internal/store/history.go`; `req_path_params_json` (00014) is no longer written, read once by the path-variable sweep
- `settings` key/value: session token, server URL, theme, active env, follow-redirects default, codegen prefs, UI layout — app: 00002
- `secret_values`: secret variable values (never synced) — app: 00003
- `request_files`: multipart file paths (never synced) — app: 00011
- `proxy_passwords`: proxy passwords (never synced) — app: 00012
- `auth_defaults`: last-used auth fields per project/type for prefill — app: 00013, `internal/authmemory`
- `request_settings`: legacy, kept only for the one-time push to the server — app: 00004/00005, `redirects.go:144-149`

### Infra

- Server: stdlib mux, middleware chain recover → CORS (`*`) → request log → 2 MiB body limit — server: `internal/api/routes.go:130-135`, `middleware.go:141`, `json.go:16`
- Webhook host switch before any API middleware (`HOOKS_DOMAINS`; unset = not mounted) — server: `withCapture`, `internal/api/capture.go`
- Rate limiting: login/register 5/min burst 10 per IP; capture 10/s burst 30 per slug; `X-Forwarded-For` trusted only from loopback — server: `internal/ratelimit`, `internal/api/ratelimit.go:18`, `capture.go:54`, `client_ip.go`
- Embedded goose migrations auto-run on startup; sqlc queries — server: `internal/db/migrations/`, `internal/db/queries/`
- Loud-fail test guard: `task test` always sets `DATABASE_URL`; unreachable → `t.Fatal`, unset → skip — server: `internal/testdb/testdb.go:65-101`, `Taskfile.yml:115`
- Linux build + upload (scp protocol over Go's SSH client, password auth, progress output) — server: `Taskfile.yml` (`build-linux`, `upload`), `cmd/upload/main.go:242`
- Admin dashboard: `GET /dashboard` (embedded page, strict CSP) + `GET /api/v1/admin/stats|users|projects`, gated by `ADMIN_EMAILS` (others 404); activity = any API use, throttled 5 min/id + day change; days in `ANALYTICS_TZ` — server: `20261217090000_admin_analytics.sql`, `internal/api/admin.go`, `activity.go`, `internal/api/dashboard/`, `internal/db/queries/admin.sql`. DAU/WAU/MAU history starts at deploy (backfill covers `last_active_at` only).
- App: online-only; unreachable server switches the UI to a retry screen — app: `UnreachableScreen.tsx`, `internal/session`

## Partial / flagged

- ~~App/server mismatch on `path_params`~~ — resolved in app `36a3f70`: the app no longer sends `path_params`; URLs were migrated by the sweep.
- Dynamic vars (committed in `b24d112`) `$uuid $now $now±N $timestamp $isoTimestamp $date $randomInt $randomHex` — `internal/engine/dynamic.go`; UI hint/completion not re-checked since the audit.
- (Historical, fixed since) at audit time (before `f724837`) app `task lint` failed, all in then-uncommitted files: `internal/envs/envs_test.go:299,302,306` (errorlint: compare with `errors.Is`), `internal/engine/dynamic.go:82` (gocritic unlambda); one gofmt report was already gone on re-check.
- App `TestMemoryBudget` (`internal/scripting`) failed in the full `task test` run but passes alone — timing/load-sensitive.
- App skips: `internal/engine/multipart_test.go:196` `t.Skip("large upload")` under `-short`; `internal/codegen/roundtrip_test.go:197` `t.Skipf("%s not available")` when curl/node/python/go is missing.
- App "for now" notes: `internal/codegen/codegen.go:41` "Options are the per-target choices (curl only for now)"; `internal/importer/openapi.go:391` "Ghostman has no cookies yet"; OAuth etc. imported as Inherit — `internal/importer/mapper.go:515`, `openapi.go:914`.
- App updates: checks `/releases/latest` at startup + every 6 h, sha256 + ed25519 verified, selfupdate swap keeping `<exe>.old`; publishing via `cmd/release` from the GitHub Actions release workflow (one add-only multipart call). Production public key committed (app `02d95cb`); repo secrets `GHOSTMAN_SIGNING_KEY` / `GHOSTMAN_RELEASE_TOKEN` and variable `UPDATE_URL` set.
- ~~**Blocker (prod nginx, 2026-12-04)**~~ — fixed the same day (the route now reaches the Ghostman server; 1.0.0 published). Was: `/api/v1/admin/releases*` (a prefix: even `/admin/releasesX`) is answered by a DIFFERENT backend — `{"detail":"authentication required"}` + `Vary: Cookie` (Django-style), while `/api/v1/admin/x` and everything else reach the Ghostman server (`{"error":…}`). The 45 MB CI upload got nginx `502 Bad Gateway`. Fix: proxy `/api/v1/admin/releases` to the Ghostman server with `client_max_body_size 300m;` and `proxy_request_buffering off;`, then re-run the failed publish job of the `v1.0.0` run.
- Tunnel client (app `7dcb93c`): one WebSocket per live, non-paused endpoint with a local target (all at once, independent of the UI), backoff 1 s → 30 s + wake retry, read limit 16 MiB; frames replayed via the engine (10 s); 502 with the reason on a local failure, or no frame (fallback) — app: `internal/tunnel/`, `tunnels.go`, `webhook_tunnel` (00015). Known gap: "fallback on local failure" sends no frame, so the sender waits for the server's 15 s deadline (an explicit fallback frame would answer at once). Not yet verified against the deployed server over wss.
- Tunnel registry is in memory, single-instance only (like the rate limiters); a second instance would answer its captures statically.
- Server: no TODO/FIXME/"not implemented" in code; the only skip is the `DATABASE_URL`-unset guard (`internal/testdb/testdb.go:101`).
- Server: sqlc queries never called — `GetAppMeta`, `SetAppMeta` (table `app_meta` has no reader or writer), `GetProjectByID`.
- Server: stale comment `internal/api/requests.go:21-24` says headers/query_params/body are read-only ("nothing here writes them"); they are writable.
- Server: CLAUDE.md cleanup still open — project/folder reorder write 1-based (`BulkUpdateProjectOrder`, `BulkUpdateFolderOrder`); redundant `environments_project_id_idx` / `environment_variables_environment_id_idx` still exist.
- Server: no single-item GET for folders, environments or variables (lists only); every registered route has a handler.

### Docs vs code

- CLAUDE.md "Status" lists only steps 1–7c; follow_redirects, auth/jwt, proxies, scripts, response_filter, webhooks, examples are described in later sections but not in the status list.
- Not in CLAUDE.md (README covers them): `GET /api/v1/meta`, `GET /api/v1/hello`, 30-day session TTL + expiry sweep, 20-webhooks-per-project cap, `cmd/upload` / `build-linux` / `upload` tasks.
- README "Not implemented yet" is stale: "Sync and every other product table" predates webhooks, proxies and examples; "Projects hold folders, requests and environments" omits proxies, webhooks and examples; "a user who still owns a team cannot be deleted" — there is no user-deletion endpoint at all.
- CLAUDE.md backlog says request duplication is deferred; the app ships request duplicate by composing create + patch (no server endpoint; folders/projects still cannot be duplicated).

## Not present

From the README "Not implemented yet" section and the CLAUDE.md backlog, confirmed absent in code:

- Sync protocol / offline mode / outbox — app is online-only, edits autosave per tab, last write wins
- Password reset, email verification, session listing, token refresh, account deletion
- Team roles, ownership transfer, invitation email delivery, invitation expiry
- Moving projects between teams; duplicating projects or folders; cross-project moves of folders/requests
- Server-side request history (history is local-only in the app); variable history
- Locked-down CORS (still `*`); distributed rate limiting (in-memory per process)
- Also absent in the app: cookie jar, TLS options (insecure / client certs)
