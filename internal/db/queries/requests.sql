-- name: CreateRequest :one
-- Appends the request after its siblings: the requests sharing its project
-- and folder, 0-based. folder_id is NULL at the root, so sibling filters here
-- and below compare it with IS NOT DISTINCT FROM. Concurrent creates may pick
-- the same sort_order, which is harmless: ties fall back to created_at.
INSERT INTO requests (project_id, folder_id, name, method, url, sort_order)
VALUES (
    @project_id,
    sqlc.narg(folder_id),
    @name,
    @method,
    @url,
    (
        SELECT COALESCE(MAX(siblings.sort_order) + 1, 0)::int
        FROM requests AS siblings
        WHERE siblings.project_id = @project_id
          AND siblings.folder_id IS NOT DISTINCT FROM sqlc.narg(folder_id)
    )
)
RETURNING *;

-- name: GetRequestByID :one
SELECT *
FROM requests
WHERE id = $1;

-- name: UpdateRequest :one
-- A partial update merged in SQL, so it is atomic against concurrent edits:
-- NULL keeps the current value. An empty url is a real value, not "keep".
-- headers, query_params and body each replace the whole value; the caller has
-- already validated and normalised them.
UPDATE requests
SET name = COALESCE(sqlc.narg(name), name),
    method = COALESCE(sqlc.narg(method), method),
    url = COALESCE(sqlc.narg(url), url),
    headers = COALESCE(sqlc.narg(headers)::jsonb, headers),
    query_params = COALESCE(sqlc.narg(query_params)::jsonb, query_params),
    body = COALESCE(sqlc.narg(body)::jsonb, body),
    follow_redirects = COALESCE(sqlc.narg(follow_redirects), follow_redirects),
    auth_type = COALESCE(sqlc.narg(auth_type), auth_type),
    auth_bearer_token = COALESCE(sqlc.narg(auth_bearer_token), auth_bearer_token),
    auth_basic_username = COALESCE(sqlc.narg(auth_basic_username), auth_basic_username),
    auth_basic_password = COALESCE(sqlc.narg(auth_basic_password), auth_basic_password),
    auth_api_key_name = COALESCE(sqlc.narg(auth_api_key_name), auth_api_key_name),
    auth_api_key_value = COALESCE(sqlc.narg(auth_api_key_value), auth_api_key_value),
    auth_api_key_in = COALESCE(sqlc.narg(auth_api_key_in), auth_api_key_in),
    auth_jwt_algorithm = COALESCE(sqlc.narg(auth_jwt_algorithm), auth_jwt_algorithm),
    auth_jwt_secret = COALESCE(sqlc.narg(auth_jwt_secret), auth_jwt_secret),
    auth_jwt_secret_base64 = COALESCE(sqlc.narg(auth_jwt_secret_base64)::boolean, auth_jwt_secret_base64),
    auth_jwt_payload = COALESCE(sqlc.narg(auth_jwt_payload), auth_jwt_payload),
    auth_jwt_add_to = COALESCE(sqlc.narg(auth_jwt_add_to), auth_jwt_add_to),
    auth_jwt_name = COALESCE(sqlc.narg(auth_jwt_name), auth_jwt_name),
    auth_jwt_prefix = COALESCE(sqlc.narg(auth_jwt_prefix), auth_jwt_prefix),
    response_filter = COALESCE(sqlc.narg(response_filter), response_filter),
    pre_script = COALESCE(sqlc.narg(pre_script), pre_script),
    post_script = COALESCE(sqlc.narg(post_script), post_script),
    proxy_mode = COALESCE(sqlc.narg(proxy_mode), proxy_mode),
    proxy_id = CASE WHEN @set_proxy::boolean THEN sqlc.narg(proxy_id)::uuid ELSE proxy_id END,
    timeout_mode = COALESCE(sqlc.narg(timeout_mode), timeout_mode),
    timeout_ms = CASE WHEN @set_timeout::boolean THEN sqlc.narg(timeout_ms)::int ELSE timeout_ms END,
    updated_at = now()
WHERE id = @id
RETURNING *;

-- name: DeleteRequest :exec
DELETE FROM requests
WHERE id = $1;

-- name: ListRequestsByProject :many
-- Every request of the project in one flat list, without headers, query
-- parameters or body; the client places them in the folder tree.
-- example_count is one index lookup per request on
-- request_examples_request_id_idx, so the client can badge without fetching.
SELECT id, project_id, folder_id, name, method, url, follow_redirects,
       auth_type, auth_bearer_token, auth_basic_username, auth_basic_password,
       auth_api_key_name, auth_api_key_value, auth_api_key_in,
       auth_jwt_algorithm, auth_jwt_secret, auth_jwt_secret_base64, auth_jwt_payload,
       auth_jwt_add_to, auth_jwt_name, auth_jwt_prefix,
       response_filter, proxy_mode, proxy_id, timeout_mode, timeout_ms,
       sort_order, created_at, updated_at,
       (
           SELECT count(*)
           FROM request_examples
           WHERE request_examples.request_id = requests.id
       ) AS example_count
FROM requests
WHERE project_id = $1
ORDER BY folder_id NULLS FIRST, sort_order, created_at;

-- name: ListSiblingRequestIDs :many
-- Locked, so a reorder validates and writes against the same sibling set.
SELECT id
FROM requests
WHERE project_id = @project_id
  AND folder_id IS NOT DISTINCT FROM sqlc.narg(folder_id)
ORDER BY sort_order, created_at
FOR UPDATE;

-- name: UpdateRequestFolder :one
-- Without an explicit sort_order the request goes after its new siblings. The
-- request itself is excluded so that a move within the same folder does not
-- count its own position.
UPDATE requests
SET folder_id = sqlc.narg(folder_id),
    sort_order = COALESCE(
        sqlc.narg(sort_order)::int,
        (
            SELECT COALESCE(MAX(siblings.sort_order) + 1, 0)::int
            FROM requests AS siblings
            WHERE siblings.project_id = requests.project_id
              AND siblings.folder_id IS NOT DISTINCT FROM sqlc.narg(folder_id)
              AND siblings.id <> requests.id
        )
    ),
    updated_at = now()
WHERE requests.id = @id
RETURNING *;

-- name: BulkUpdateRequestOrder :exec
-- Position in the array becomes sort_order, 0-based, within one folder scope.
UPDATE requests
SET sort_order = (ordered.position - 1)::int
FROM unnest(@request_ids::uuid[]) WITH ORDINALITY AS ordered(id, position)
WHERE requests.id = ordered.id
  AND requests.project_id = @project_id
  AND requests.folder_id IS NOT DISTINCT FROM sqlc.narg(folder_id);
