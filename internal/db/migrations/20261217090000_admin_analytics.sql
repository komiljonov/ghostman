-- +goose Up
-- +goose StatementBegin
-- Activity tracking for the admin dashboard. "Active" means any API use: an
-- authenticated call for a user, any read or write inside a project for a
-- project. The server writes these at most once per 5 minutes per user or
-- project (in-memory throttle), plus once per new day for the day table.

-- Backfill: the latest login we still have a session for (expired sessions
-- are swept, so older history is gone), else the registration time. Projects
-- use their newest request edit or folder, else their creation time.
ALTER TABLE users
    ADD COLUMN last_active_at timestamptz NOT NULL DEFAULT now();

UPDATE users
SET last_active_at = GREATEST(
    users.created_at,
    (SELECT max(sessions.created_at) FROM sessions WHERE sessions.user_id = users.id)
);

ALTER TABLE projects
    ADD COLUMN last_active_at timestamptz NOT NULL DEFAULT now();

UPDATE projects
SET last_active_at = GREATEST(
    projects.created_at,
    (SELECT max(requests.updated_at) FROM requests WHERE requests.project_id = projects.id),
    (SELECT max(folders.created_at) FROM folders WHERE folders.project_id = projects.id)
);

-- One row per user per day they used the API, in the analytics time zone
-- (ANALYTICS_TZ). This is what daily/weekly/monthly active-user history is
-- computed from: last_active_at alone only knows the latest day. Starts empty;
-- history begins with this migration.
CREATE TABLE user_activity_days (
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    day     date NOT NULL,

    PRIMARY KEY (user_id, day)
);

-- Day-range scans (DAU/WAU/MAU series) read by day, not by user.
CREATE INDEX user_activity_days_day_idx ON user_activity_days (day);

-- The admin user list counts projects per owner.
CREATE INDEX projects_owner_id_idx ON projects (owner_id);

COMMENT ON COLUMN users.last_active_at IS
    'Last authenticated API call (throttled: up to 5 min stale). Admin analytics only.';
COMMENT ON COLUMN projects.last_active_at IS
    'Last read or write inside the project by anyone (throttled: up to 5 min stale). Admin analytics only.';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS projects_owner_id_idx;
DROP TABLE IF EXISTS user_activity_days;
ALTER TABLE projects DROP COLUMN IF EXISTS last_active_at;
ALTER TABLE users DROP COLUMN IF EXISTS last_active_at;
-- +goose StatementEnd
