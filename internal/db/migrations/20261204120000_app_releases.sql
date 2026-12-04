-- +goose Up
-- +goose StatementBegin
-- Desktop app releases: version history for the updater, and the binaries
-- published for each os/arch. Files live on disk under RELEASES_DIR; these
-- rows are what makes them visible.
CREATE TABLE app_releases (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- Strict MAJOR.MINOR.PATCH, no leading zeros, each part at most 9 digits
    -- so the semver sort (string_to_array(version, '.')::int[]) cannot
    -- overflow.
    version      text        NOT NULL,
    -- Markdown, at most 64 KiB.
    notes        text        NOT NULL DEFAULT '',
    published_at timestamptz NOT NULL DEFAULT now(),
    -- A yanked release stays in the history (and downloadable) but is never
    -- offered as the latest.
    yanked       boolean     NOT NULL DEFAULT false,

    CONSTRAINT app_releases_version_key UNIQUE (version),
    CONSTRAINT app_releases_version_format
        CHECK (version ~ '^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$'),
    CONSTRAINT app_releases_notes_size CHECK (octet_length(notes) <= 65536)
);

CREATE TABLE app_release_assets (
    release_id uuid   NOT NULL REFERENCES app_releases (id) ON DELETE CASCADE,
    os         text   NOT NULL,
    arch       text   NOT NULL,
    -- A bare file name: the file is RELEASES_DIR/<version>/<os>-<arch>/<filename>.
    filename   text   NOT NULL,
    size       bigint NOT NULL,
    -- Hex, computed by the server while the upload streamed in.
    sha256     text   NOT NULL,
    -- Base64 ed25519 signature over the file bytes, from the publisher; the
    -- server stores it for the updater to verify and never checks it itself.
    signature  text   NOT NULL,

    PRIMARY KEY (release_id, os, arch),
    CONSTRAINT app_release_assets_os CHECK (os IN ('windows', 'linux', 'darwin')),
    CONSTRAINT app_release_assets_arch CHECK (arch IN ('amd64', 'arm64', 'universal')),
    CONSTRAINT app_release_assets_filename
        CHECK (filename <> '' AND filename NOT IN ('.', '..') AND position('/' IN filename) = 0
               AND position(chr(92) IN filename) = 0),
    CONSTRAINT app_release_assets_size CHECK (size >= 0)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS app_release_assets;
DROP TABLE IF EXISTS app_releases;
-- +goose StatementEnd
