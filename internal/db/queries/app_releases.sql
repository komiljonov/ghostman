-- name: InsertAppReleaseIfAbsent :one
-- No row when the version already exists; the caller then locks it.
INSERT INTO app_releases (version, notes)
VALUES (@version, @notes)
ON CONFLICT (version) DO NOTHING
RETURNING *;

-- name: GetAppReleaseForUpdate :one
-- Serialises publishes of the same version.
SELECT *
FROM app_releases
WHERE version = $1
FOR UPDATE;

-- name: InsertAppReleaseAsset :exec
INSERT INTO app_release_assets (release_id, os, arch, filename, size, sha256, signature)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: ListAppReleases :many
-- Newest first in semver order (1.10.0 above 1.9.0); the CHECK on version
-- guarantees the cast.
SELECT *
FROM app_releases
ORDER BY string_to_array(version, '.')::int[] DESC;

-- name: ListAppReleaseAssets :many
-- Every asset, for assembling the release list; few releases, few assets.
SELECT *
FROM app_release_assets
ORDER BY release_id, os, arch;

-- name: ListAppReleaseAssetsByRelease :many
SELECT *
FROM app_release_assets
WHERE release_id = $1
ORDER BY os, arch;

-- name: GetLatestAppRelease :one
-- The newest non-yanked release, in semver order, that has an asset for the
-- os/arch.
SELECT r.*
FROM app_releases AS r
WHERE NOT r.yanked
  AND EXISTS (
      SELECT 1
      FROM app_release_assets AS a
      WHERE a.release_id = r.id
        AND a.os = @os
        AND a.arch = @arch
  )
ORDER BY string_to_array(r.version, '.')::int[] DESC
LIMIT 1;

-- name: GetAppReleaseAssetForDownload :one
SELECT a.filename, a.size, a.sha256, r.published_at
FROM app_release_assets AS a
JOIN app_releases AS r ON r.id = a.release_id
WHERE r.version = @version
  AND a.os = @os
  AND a.arch = @arch;

-- name: YankAppRelease :execrows
UPDATE app_releases
SET yanked = true
WHERE version = $1;
