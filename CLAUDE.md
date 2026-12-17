# Ghostman — sync server

Backend for Ghostman, a lightweight API client (Postman alternative).
The desktop app (Wails + React) lives in a separate repo; this is only the sync/cloud server.

## Stack — fixed decisions, do not substitute
- Go 1.25.7+ (go.mod floor, set by goose/pgx), stdlib net/http routing (method + path patterns). No Gin. No chi unless routes outgrow stdlib.
- PostgreSQL, jackc/pgx/v5 with pgxpool
- sqlc (sql_package: pgx/v5), schema derived from migrations dir — no ORM, ever
- goose migrations: plain SQL, embedded via embed.FS, auto-run on startup
- log/slog for logging; env-var config via caarlos0/env into one Config struct — no Viper
- go-task (Taskfile.yml) for commands; docker-compose runs Postgres only, Go runs on host

## Conventions
- Handlers: plain http.HandlerFunc + shared writeJSON/readJSON helpers, consistent error envelope
- All SQL lives in internal/db/queries/*.sql, regenerated with `task sqlc`
- Must run on Windows and Linux identically — no bash-only tooling in the critical path
- Permission checks live in internal/authz — handlers call the helpers, never inline a permission query

## API conventions
- Collections live under their parent, one level deep: POST/GET /teams/{id}/invitations
- Individual resources use flat paths: /invitations/{id} — never repeat the parent id
- State-changing actions are verb sub-paths on the flat resource: POST /invitations/{id}/accept
- /me/... is for collections addressed to the current user: GET /me/invitations
- Never nest deeper than one level
- Accepted exceptions, deliberate — do not "fix": DELETE /teams/{team_id}/members/{user_id}, PUT /teams/{team_id}/members/{user_id}/access, PUT /teams/{team_id}/projects/order, PUT /folders/order (scope in the body: the parent may be null), PUT /environments/order, PUT /variables/order, PUT /requests/order, PUT /proxies/order, PUT /examples/order (same body-scoped shape), GET /webhooks/{id}/captures/{capture_id} (a capture id only means something within its endpoint), GET /releases/{version}/download/{os}/{arch} (the path is the asset's identity), /admin/releases (release-pipeline routes, RELEASE_TOKEN not sessions), /admin/stats|users|projects (admin analytics, ADMIN_EMAILS sessions), GET /dashboard (the admin page, outside /api/v1)

## Status: server v1 API is COMPLETE (steps 1–7c)
1. users + sessions (auth)
2. teams + team_members
3. team_invitations
4. projects + project_access
5. folders — a tree per project via nullable parent_id, NULL = root
6. environments + environment_variables (secrets stored key-only)
7. requests — leaves of the folder tree via nullable folder_id, NULL = root
   - 7a: name/method/url/folder/order
   - 7b: headers + query_params writable (one shared {key, value, enabled} row validator)
   - 7c: body writable (tagged union none|raw|form|multipart; form reuses the row validator;
     multipart rows are kind text|file, file rows carry a DISPLAY name only — file
     bytes and paths are client-local, never stored, like secret values)

Anything beyond this is new design work: do not invent product tables or
endpoints without discussion. Start from the backlog below.

STATUS.md is the code-verified feature inventory (server + app): a session that completes or changes a feature updates it in the same branch.

## Domain notes
- Request bodies are capped at 2 MiB server-wide (413); readJSON errors go
  through writeBodyError.
- sort_order is 0-based for new code (environments, variables, requests). Older
  reorder endpoints (projects, folders) still write 1-based positions.
- Tree writes (folder/request moves and reorders) run under db LockProject.
- path_params was shipped and then retired (dropped by migration
  20261126150353); path variables are client-only. Do not reintroduce it.
- GET /projects/{id}/variable-keys: one query (ListProjectVariableSources,
  requests UNION ALL folders) + Go extraction in variable_keys.go. Token
  grammar mirrors the client resolver ({{key}}, key = no braces, exact; {{$…}}
  excluded); scripts count only gm.environment.get/set/unset string literals.
  A new field that can hold {{vars}} must be added to that query and scan.
- Saved response examples (request_examples) hang off a request, ON DELETE
  CASCADE; access is the request's (authz.RequireExampleAccess → 404). The body
  is bytea, base64 in JSON, hard-capped at 1 MiB (db.MaxExampleBodySize; CHECK
  request_examples_body_size backstops it and keeps body_size consistent)
  because examples SYNC. The list is summaries only; the project request list
  and GET/PATCH /requests/{id} carry example_count (one lookup per request on
  the request_id index, never a separate query per request).

## Backlog (deferred, not designed)
- Sync protocol between desktop client and server — the next big design item
- Accounts: password reset, email verification, session listing, token refresh
- Teams: ownership transfer, roles, invitation email delivery, invitation expiry
- Moving projects between teams (access rows vs destination team is unresolved)
- Duplication of projects, folders and requests; cross-project moves of folders/requests
- Requests: request history (auth config and multipart bodies are done)
- Variable history
- Ops before public exposure: lock down CORS (currently *). (Login/register rate limiting is done.)
- Cleanups: make project/folder reorder 0-based; drop the redundant
  environments_project_id_idx / environment_variables_environment_id_idx
  (covered by the unique indexes)

## Cascading per-node settings (pattern for future settings)
follow_redirects is the first; auth, proxy etc. follow the same pattern:
- A NOT NULL text column on BOTH folders and requests, DEFAULT 'inherit', with
  a named CHECK (`<table>_<setting>`). On/off settings use inherit|global|on|off
  (db.ToggleSettingValues; validated by validateToggleSetting in internal/api).
- inherit = resolve via parent chain (request → folder → … → client global
  default); global = skip ancestors, use the client default; anything else is
  explicit. Resolution is CLIENT logic — the server only stores per-node
  values and never resolves or knows the global default.
- Writable only via the node's PATCH (absent = unchanged, no clear), not on
  create. Returned in GET /requests/{id} AND in the folder and request lists,
  so the client resolver gets every node's value from lists it already fetches.
- Multi-field settings (auth) are one object in the API ({type, ...fields})
  over flat auth_* columns: the object's `type` is required whenever it is sent,
  other fields merge, and fields not matching the type are preserved so
  switching back restores them. Auth types: inherit | none | bearer | basic |
  api_key | jwt (jwt = a template the CLIENT signs at send time: algorithm
  HS256|HS384|HS512, secret ({{secret_var}}), payload text with {{vars}} and
  {{$now±N}}, placement; the server never signs or parses it).
  'none' is explicit no-auth and STOPS the chain, while the end of an
  all-inherit chain is also no auth. Validated by parseAuthPatch (node_auth.go).
- Proxy: one object {mode, proxy_id} over proxy_mode + proxy_id columns.
  Modes inherit | global | none | proxy; 'none' (direct) STOPS the chain.
  proxy_id must be a proxy of the node's OWN project (requireProxyInProject;
  FK race → db.IsProxyGone → same 400) and is forced NULL for other modes.
  Deleting a proxy SETs proxy_id NULL and leaves proxy_mode 'proxy' — the
  client resolves that as 'inherit'. Proxy passwords are client-local, never
  stored (like secret values): there is no column or field for one.
- Timeout: one object {mode, timeout_ms} over timeout_mode + timeout_ms
  columns. Modes inherit | global | custom; timeout_ms (1000..600000) is
  required for custom and NULL otherwise — a number with another mode is a
  400, and CHECK <table>_timeout_ms_custom backstops it. Validated by
  parseTimeoutPatch (node_timeout.go).
- NOT this pattern: pre_script / post_script on folders and requests ACCUMULATE
  (outer folder → … → request, all run) instead of inherit/override, so they
  have no 'inherit' value and are plain text (≤ 32768 chars, validateScript).
  Request scripts are in GET /requests/{id} but NOT the request list (large,
  like headers/body); folder scripts ARE in the folder list. Client-run only.

## Secret variables
The server stores a secret variable's key but NEVER its value — values live only
in the desktop client. A non-empty value on a secret → 400; regular → secret nulls
the value in the same UPDATE; secrets always serialize value: null. The CHECK
environment_variables_secret_no_value enforces it in the database. Never add a
code path, column or log line that could carry a secret VARIABLE's value.

Known exception, by design: the auth_* columns (bearer token, basic password,
API key value) are stored and synced in plaintext to every member who can reach
the project, and returned in the lists. They are meant to hold {{secret_var}}
references, not literals — but the server does not enforce that. Do not log
them; do not widen who can read them.

## Webhook capture (isolated code path)
- HOOKS_DOMAINS (Config.HooksDomains, ordered, first = default) turns it on.
  Unset → withCapture mounts NOTHING; the API is the whole router.
- withCapture switches on the Host BEFORE any API middleware: capture hosts
  (`<domain>`, `*.<domain>`) go to handleCapture only — no auth, no sessions, no
  CORS, no 2 MiB API limit (oversized webhooks still get their configured
  response, never 413). Every other host goes to the API unchanged; /h/... on
  the API host is the API's own 404. Never route capture through the API chain.
- A slug captures on ALL configured domains; webhook_endpoints.domain is a
  display preference only. Slugs are crypto/rand [a-z0-9]{10}, never user-chosen.
- Captures: 1 MiB stored (10 MiB read cut, body_truncated), newest 500 kept
  (pruned in the insert's transaction), 10 req/s burst 30 per slug.

## Tunnels (live webhook forwarding)
- Product name "Tunnels"; API paths and tables stay webhook_* (a tunnel IS a
  webhook endpoint with mode='live'). Do not rename them.
- internal/api/tunnel.go: in-memory registry (single instance, like the rate
  limiters), one tunnel per endpoint, newest replaces (close 4000). The
  30 s ping tick also re-checks session + access + mode (4003/4001); PATCH to
  static (4001) and DELETE (4004) close at once.
- Capture: insert first, then forward; rate limit BEFORE forwarding; a body
  over the 1 MiB stored cap is never forwarded. Any tunnel failure (15 s
  timeout, drop, malformed reply) → the configured response,
  responded_via='tunnel_fallback'. The sender never waits past the deadline.
- The response snapshot + capture_timings are written AFTER the sender is
  answered (RecordWebhookCaptureResponse). capture_timings holds measured
  values only: the server's four on every capture, app's object verbatim.
- statusRecorder implements Unwrap: the upgrade hijacks through it, and the
  handler clears the server's read/write deadlines before Accept.

## App releases
- app_releases + app_release_assets; internal/api/releases.go. Public reads;
  /admin/releases takes RELEASE_TOKEN (SHA-256 + constant-time compare),
  never a user session. RELEASES_DIR or RELEASE_TOKEN unset → admin 409.
- Versions strict MAJOR.MINOR.PATCH (regex in Go AND the CHECK), so SQL can
  order by string_to_array(version, '.')::int[] — semver, not publish time.
- Publish is the ONE route exempt from the 2 MiB body limit (limitRequestBody
  checks releaseUploadPath); it caps itself at 300 MiB and extends the
  server's read/write deadlines only AFTER the token check. Downloads extend
  the write deadline too.
- All-or-nothing: files stream to RELEASES_DIR/.tmp, and are renamed into
  place inside the db transaction (PublishAppRelease's place callback); any
  failure removes what was placed. Existing os/arch → 409, never replaced.
- Filenames come from Content-Disposition directly (Part.FileName would
  silently strip a path); separators are refused, not trimmed.
- Signatures are stored, never verified: the server has no public key.

## Admin dashboard
- internal/api/admin.go + embedded internal/api/dashboard/ (vanilla JS, SVG
  charts, CSP script-src 'self'; user text only via textContent).
- Gate: requireAdmin = requireAuth + email in ADMIN_EMAILS; anyone else gets
  the catch-all 404, and with ADMIN_EMAILS empty /dashboard is 404 too.
- Activity (activity.go): requireAuth → touchUser (users.last_active_at +
  user_activity_days row in ANALYTICS_TZ); authz.RequireProjectAccess success
  → OnProjectAccess hook → touchProject. Throttled in memory, 5 min per id plus
  each day change; writes detached from request cancellation, failures logged
  and never fail the request. nil tracker = off (handler tests).
- The user list is counts only (owned projects, requests in them, teams) —
  never a nested project list. Searches are LIKE-escaped (escapeLike).
- sqlc mis-rewrites named params inside generate_series and data-modifying
  CTEs: series bounds are computed in Go and passed as dates, and
  TouchUserActivity uses $1/$2.

## Rate limiting
- internal/ratelimit: in-memory token bucket keyed by string. POST /auth/login
  and POST /auth/register are limited per client IP (5/min, burst 10, separate
  buckets) → 429 envelope + Retry-After. Capture reuses it per slug.
- clientIP (internal/api/client_ip.go) is the ONE place that reads
  X-Forwarded-For: only from a loopback peer (the local reverse proxy), and only
  its last entry. Use it for anything keyed by IP.
- A nil limiter means "off"; handler tests build api{} without them.

## Project access rule
A user can reach a project iff they are a member of its team AND one of:
team_members.all_projects, teams.owner_id, projects.owner_id, or a project_access row.
No access → 404, never 403: project existence must not leak.
Managing a project (rename/delete/access) is team owner or project owner only → 403.