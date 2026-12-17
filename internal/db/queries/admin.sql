-- Admin analytics. Every query here is read-only except the two Touch
-- queries, which the activity tracker calls (throttled) on API use.
-- @tz is an IANA zone name (ANALYTICS_TZ), validated at startup; days and
-- months are bucketed in that zone.

-- name: TouchUserActivity :exec
-- Stamps last_active_at and records today (in @tz) in user_activity_days.
-- A user deleted in the meantime touches nothing. $1 = user id, $2 = tz
-- (positional: sqlc mis-rewrites named parameters in a data-modifying CTE).
WITH touched AS (
    UPDATE users
    SET last_active_at = now()
    WHERE id = $1
    RETURNING id
)
INSERT INTO user_activity_days (user_id, day)
SELECT touched.id, (now() AT TIME ZONE $2::text)::date
FROM touched
ON CONFLICT DO NOTHING;

-- name: TouchProjectActivity :exec
UPDATE projects
SET last_active_at = now()
WHERE id = $1;

-- name: AdminTotals :one
SELECT
    (SELECT count(*) FROM users) AS users,
    (SELECT count(*) FROM teams) AS teams,
    (SELECT count(*) FROM projects) AS projects,
    (SELECT count(*) FROM folders) AS folders,
    (SELECT count(*) FROM requests) AS requests,
    (SELECT count(*) FROM environments) AS environments,
    (SELECT count(*) FROM webhook_endpoints) AS webhooks,
    (SELECT count(*) FROM webhook_captures) AS captures,
    (SELECT count(*) FROM request_examples) AS examples,
    (SELECT count(*) FROM proxies) AS proxies,
    (SELECT count(*) FROM users WHERE last_active_at > now() - interval '1 day') AS users_active_1d,
    (SELECT count(*) FROM users WHERE last_active_at > now() - interval '7 days') AS users_active_7d,
    (SELECT count(*) FROM users WHERE last_active_at > now() - interval '30 days') AS users_active_30d,
    (SELECT count(*) FROM users WHERE created_at > now() - interval '1 day') AS users_new_1d,
    (SELECT count(*) FROM users WHERE created_at > now() - interval '7 days') AS users_new_7d,
    (SELECT count(*) FROM users WHERE created_at > now() - interval '30 days') AS users_new_30d,
    -- Users who own at least one project holding a request: they got past
    -- the empty state.
    (
        SELECT count(DISTINCT projects.owner_id)
        FROM projects
        WHERE EXISTS (SELECT 1 FROM requests WHERE requests.project_id = projects.id)
    ) AS users_with_requests,
    (SELECT count(*) FROM projects WHERE last_active_at > now() - interval '1 day') AS projects_active_1d,
    (SELECT count(*) FROM projects WHERE last_active_at > now() - interval '7 days') AS projects_active_7d,
    (SELECT count(*) FROM projects WHERE last_active_at > now() - interval '30 days') AS projects_active_30d,
    (SELECT count(*) FROM projects WHERE created_at > now() - interval '7 days') AS projects_new_7d,
    (SELECT count(*) FROM projects WHERE created_at > now() - interval '30 days') AS projects_new_30d;

-- name: AdminDailySeries :many
-- Every day from @first_day to @last_day (the caller computes them in @tz:
-- today and N-1 days before), gap-filled. active_users is
-- distinct users that day; wau is distinct users in the 7 days ending that
-- day. Both come from user_activity_days, so they are 0 before tracking began.
WITH days AS (
    SELECT generate_series(@first_day::date, @last_day::date, interval '1 day')::date AS day
),
window_start AS (
    -- The first day's midnight in @tz, as an instant: lets the created_at
    -- filters below use plain comparisons.
    SELECT (min(day)::timestamp AT TIME ZONE @tz::text) AS at FROM days
),
registrations AS (
    SELECT (users.created_at AT TIME ZONE @tz::text)::date AS day, count(*) AS n
    FROM users, window_start
    WHERE users.created_at >= window_start.at
    GROUP BY 1
),
new_projects AS (
    SELECT (projects.created_at AT TIME ZONE @tz::text)::date AS day, count(*) AS n
    FROM projects, window_start
    WHERE projects.created_at >= window_start.at
    GROUP BY 1
),
new_requests AS (
    SELECT (requests.created_at AT TIME ZONE @tz::text)::date AS day, count(*) AS n
    FROM requests, window_start
    WHERE requests.created_at >= window_start.at
    GROUP BY 1
),
active AS (
    SELECT user_activity_days.day, count(*) AS n
    FROM user_activity_days
    WHERE user_activity_days.day >= (SELECT min(day) FROM days)
    GROUP BY 1
),
weekly AS (
    SELECT days.day, count(DISTINCT user_activity_days.user_id) AS n
    FROM days
    JOIN user_activity_days
      ON user_activity_days.day BETWEEN days.day - 6 AND days.day
    GROUP BY days.day
)
SELECT days.day::date AS day,
       COALESCE(registrations.n, 0)::bigint AS registrations,
       COALESCE(active.n, 0)::bigint AS active_users,
       COALESCE(weekly.n, 0)::bigint AS weekly_active_users,
       COALESCE(new_projects.n, 0)::bigint AS new_projects,
       COALESCE(new_requests.n, 0)::bigint AS new_requests
FROM days
LEFT JOIN registrations ON registrations.day = days.day
LEFT JOIN active ON active.day = days.day
LEFT JOIN weekly ON weekly.day = days.day
LEFT JOIN new_projects ON new_projects.day = days.day
LEFT JOIN new_requests ON new_requests.day = days.day
ORDER BY days.day;

-- name: AdminMonthlySeries :many
-- Every month from @first_month to @last_month (first days of months, the
-- caller computes them in @tz), gap-filled.
-- total_users is the user count at the end of the month (today for the
-- current one), counting only users that still exist.
WITH months AS (
    SELECT generate_series(@first_month::date, @last_month::date, interval '1 month')::date AS month
),
registrations AS (
    SELECT date_trunc('month', users.created_at AT TIME ZONE @tz::text)::date AS month, count(*) AS n
    FROM users
    GROUP BY 1
),
new_projects AS (
    SELECT date_trunc('month', projects.created_at AT TIME ZONE @tz::text)::date AS month, count(*) AS n
    FROM projects
    GROUP BY 1
),
active AS (
    SELECT date_trunc('month', user_activity_days.day)::date AS month,
           count(DISTINCT user_activity_days.user_id) AS n
    FROM user_activity_days
    WHERE user_activity_days.day >= (SELECT min(month) FROM months)
    GROUP BY 1
)
SELECT months.month::date AS month,
       COALESCE((SELECT registrations.n FROM registrations WHERE registrations.month = months.month), 0)::bigint AS registrations,
       COALESCE((SELECT sum(registrations.n) FROM registrations WHERE registrations.month <= months.month), 0)::bigint AS total_users,
       COALESCE((SELECT active.n FROM active WHERE active.month = months.month), 0)::bigint AS active_users,
       COALESCE((SELECT new_projects.n FROM new_projects WHERE new_projects.month = months.month), 0)::bigint AS new_projects,
       COALESCE((SELECT sum(new_projects.n) FROM new_projects WHERE new_projects.month <= months.month), 0)::bigint AS total_projects
FROM months
ORDER BY months.month;

-- name: AdminCountUsers :one
SELECT count(*)
FROM users
WHERE @search::text = ''
   OR users.email ILIKE '%' || @search::text || '%'
   OR users.name ILIKE '%' || @search::text || '%';

-- name: AdminListUsers :many
-- projects = projects the user owns; requests = requests inside those
-- projects (requests have no author column). teams = memberships.
WITH owned AS (
    SELECT projects.owner_id, count(*) AS n
    FROM projects
    GROUP BY projects.owner_id
),
owned_requests AS (
    SELECT projects.owner_id, count(*) AS n
    FROM projects
    JOIN requests ON requests.project_id = projects.id
    GROUP BY projects.owner_id
),
memberships AS (
    SELECT team_members.user_id, count(*) AS n
    FROM team_members
    GROUP BY team_members.user_id
)
SELECT users.id, users.email, users.name, users.created_at, users.last_active_at,
       COALESCE(memberships.n, 0)::bigint AS teams,
       COALESCE(owned.n, 0)::bigint AS projects,
       COALESCE(owned_requests.n, 0)::bigint AS requests
FROM users
LEFT JOIN owned ON owned.owner_id = users.id
LEFT JOIN owned_requests ON owned_requests.owner_id = users.id
LEFT JOIN memberships ON memberships.user_id = users.id
WHERE @search::text = ''
   OR users.email ILIKE '%' || @search::text || '%'
   OR users.name ILIKE '%' || @search::text || '%'
ORDER BY
    CASE WHEN @sort::text = 'last_active' THEN users.last_active_at END DESC,
    CASE WHEN @sort::text = 'created' THEN users.created_at END DESC,
    CASE WHEN @sort::text = 'projects' THEN COALESCE(owned.n, 0) END DESC,
    CASE WHEN @sort::text = 'requests' THEN COALESCE(owned_requests.n, 0) END DESC,
    CASE WHEN @sort::text = 'email' THEN users.email END ASC,
    users.created_at DESC,
    users.id
LIMIT @row_limit OFFSET @row_offset;

-- name: AdminCountProjects :one
SELECT count(*)
FROM projects
JOIN users AS owner ON owner.id = projects.owner_id
WHERE @search::text = ''
   OR projects.name ILIKE '%' || @search::text || '%'
   OR owner.email ILIKE '%' || @search::text || '%';

-- name: AdminListProjects :many
-- members = the team's member count: who could reach it at most.
WITH request_counts AS (
    SELECT requests.project_id, count(*) AS n
    FROM requests
    GROUP BY requests.project_id
),
folder_counts AS (
    SELECT folders.project_id, count(*) AS n
    FROM folders
    GROUP BY folders.project_id
),
member_counts AS (
    SELECT team_members.team_id, count(*) AS n
    FROM team_members
    GROUP BY team_members.team_id
)
SELECT projects.id, projects.name, projects.created_at, projects.last_active_at,
       teams.name AS team_name,
       owner.email AS owner_email,
       COALESCE(member_counts.n, 0)::bigint AS members,
       COALESCE(folder_counts.n, 0)::bigint AS folders,
       COALESCE(request_counts.n, 0)::bigint AS requests
FROM projects
JOIN teams ON teams.id = projects.team_id
JOIN users AS owner ON owner.id = projects.owner_id
LEFT JOIN request_counts ON request_counts.project_id = projects.id
LEFT JOIN folder_counts ON folder_counts.project_id = projects.id
LEFT JOIN member_counts ON member_counts.team_id = projects.team_id
WHERE @search::text = ''
   OR projects.name ILIKE '%' || @search::text || '%'
   OR owner.email ILIKE '%' || @search::text || '%'
ORDER BY
    CASE WHEN @sort::text = 'last_active' THEN projects.last_active_at END DESC,
    CASE WHEN @sort::text = 'created' THEN projects.created_at END DESC,
    CASE WHEN @sort::text = 'requests' THEN COALESCE(request_counts.n, 0) END DESC,
    CASE WHEN @sort::text = 'name' THEN lower(projects.name) END ASC,
    projects.created_at DESC,
    projects.id
LIMIT @row_limit OFFSET @row_offset;
