-- +goose Up
-- +goose StatementBegin
-- The request timeout is a cascading per-node setting on folders and
-- requests, like follow_redirects and proxy:
--
--   'inherit' - resolve through the parent chain; the end of the chain is the
--               client's global default. The default.
--   'global'  - skip every ancestor and use the client's global default.
--   'custom'  - use timeout_ms, in milliseconds, 1 s to 10 min.
--
-- timeout_ms is required when the mode is 'custom' and NULL otherwise, so a
-- stale value never lingers behind another mode. Resolution is CLIENT logic;
-- the server only stores per-node values and never knows the global default.
ALTER TABLE requests
    ADD COLUMN timeout_mode text NOT NULL DEFAULT 'inherit',
    ADD COLUMN timeout_ms   integer,
    ADD CONSTRAINT requests_timeout_mode CHECK (timeout_mode IN ('inherit', 'global', 'custom')),
    ADD CONSTRAINT requests_timeout_ms CHECK (timeout_ms BETWEEN 1000 AND 600000),
    ADD CONSTRAINT requests_timeout_ms_custom CHECK ((timeout_mode = 'custom') = (timeout_ms IS NOT NULL));

ALTER TABLE folders
    ADD COLUMN timeout_mode text NOT NULL DEFAULT 'inherit',
    ADD COLUMN timeout_ms   integer,
    ADD CONSTRAINT folders_timeout_mode CHECK (timeout_mode IN ('inherit', 'global', 'custom')),
    ADD CONSTRAINT folders_timeout_ms CHECK (timeout_ms BETWEEN 1000 AND 600000),
    ADD CONSTRAINT folders_timeout_ms_custom CHECK ((timeout_mode = 'custom') = (timeout_ms IS NOT NULL));

COMMENT ON COLUMN requests.timeout_mode IS
    'inherit = parent chain (end = the client''s global default); global = skip ancestors, use the global default; custom = use timeout_ms. Resolved by the client.';
COMMENT ON COLUMN folders.timeout_mode IS
    'inherit = parent chain (end = the client''s global default); global = skip ancestors, use the global default; custom = use timeout_ms. Resolved by the client.';
COMMENT ON COLUMN requests.timeout_ms IS
    'Timeout in milliseconds (1000..600000). Required when timeout_mode = custom, NULL otherwise.';
COMMENT ON COLUMN folders.timeout_ms IS
    'Timeout in milliseconds (1000..600000). Required when timeout_mode = custom, NULL otherwise.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Dropping the columns drops their CHECK constraints.
ALTER TABLE folders
    DROP COLUMN IF EXISTS timeout_ms,
    DROP COLUMN IF EXISTS timeout_mode;
ALTER TABLE requests
    DROP COLUMN IF EXISTS timeout_ms,
    DROP COLUMN IF EXISTS timeout_mode;
-- +goose StatementEnd
