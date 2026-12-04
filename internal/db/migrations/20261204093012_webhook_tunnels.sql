-- +goose Up
-- +goose StatementBegin
-- Tunnels (product name; the tables stay webhook_*): a 'live' endpoint
-- forwards each capture to the desktop app connected over a WebSocket and
-- answers the sender with the app's response. 'static' always answers with
-- the configured response.
ALTER TABLE webhook_endpoints
    ADD COLUMN mode text NOT NULL DEFAULT 'static',
    ADD CONSTRAINT webhook_endpoints_mode CHECK (mode IN ('static', 'live'));

-- The response ACTUALLY sent to the sender, recorded after it is written:
-- 'static' = the configured response (static mode, or live with no tunnel);
-- 'tunnel' = the app's response; 'tunnel_fallback' = the configured response
-- after the tunnel timed out, dropped, sent a malformed frame, or the body
-- was too large to tunnel. resp_headers are as written (after hop-by-hop
-- exclusions); resp_body keeps at most 1 MiB, resp_body_size is what was
-- sent. Rows from before this migration keep NULLs and 'static'.
ALTER TABLE webhook_captures
    ADD COLUMN responded_via   text    NOT NULL DEFAULT 'static',
    ADD COLUMN resp_status     integer,
    ADD COLUMN resp_headers    jsonb,
    ADD COLUMN resp_body       bytea,
    ADD COLUMN resp_body_size  integer NOT NULL DEFAULT 0,
    ADD COLUMN resp_truncated  boolean NOT NULL DEFAULT false,
    -- Measured values only, in milliseconds: {total_ms, body_read_ms,
    -- tunnel_ms, respond_ms, app: {...}}. The server fills its four on every
    -- capture (tunnel_ms null when no tunnel reply arrived); app is the
    -- desktop app's own timings, verbatim, only when tunneled.
    ADD COLUMN capture_timings jsonb,
    ADD CONSTRAINT webhook_captures_responded_via
        CHECK (responded_via IN ('static', 'tunnel', 'tunnel_fallback')),
    ADD CONSTRAINT webhook_captures_resp_body_size
        CHECK (resp_body_size >= 0 AND coalesce(octet_length(resp_body), 0) <= 1048576);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE webhook_captures
    DROP CONSTRAINT IF EXISTS webhook_captures_resp_body_size,
    DROP CONSTRAINT IF EXISTS webhook_captures_responded_via,
    DROP COLUMN IF EXISTS capture_timings,
    DROP COLUMN IF EXISTS resp_truncated,
    DROP COLUMN IF EXISTS resp_body_size,
    DROP COLUMN IF EXISTS resp_body,
    DROP COLUMN IF EXISTS resp_headers,
    DROP COLUMN IF EXISTS resp_status,
    DROP COLUMN IF EXISTS responded_via;

ALTER TABLE webhook_endpoints
    DROP CONSTRAINT IF EXISTS webhook_endpoints_mode,
    DROP COLUMN IF EXISTS mode;
-- +goose StatementEnd
