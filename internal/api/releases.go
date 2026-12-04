package api

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/komiljonov/ghostman/internal/db"
)

// App releases: version history and binaries for the desktop app's updater.
// Reads are public. Publishing and yanking take RELEASE_TOKEN, a shared
// secret for the release pipeline, not a user session.
//
// Files live at RELEASES_DIR/<version>/<os>-<arch>/<filename>, readable by
// the server's user only (directories 0750, files 0600): only the server
// serves them. Uploads are
// streamed into RELEASES_DIR/.tmp (same filesystem, so the final rename is
// atomic) and only renamed into place inside the database transaction that
// records them.

const (
	// maxReleaseUpload caps one publish request, all assets together.
	maxReleaseUpload = 300 << 20

	// maxReleaseNotes matches app_releases_notes_size.
	maxReleaseNotes = 65536

	// maxReleaseField caps the small multipart fields (version, signatures).
	maxReleaseField = 1024

	// maxReleaseFilename is a common filesystem limit for one name.
	maxReleaseFilename = 255

	// releaseTransferDeadline replaces the server's 15 s read / 30 s write
	// timeouts for a publish (after the token check) and for a download:
	// both move files of up to hundreds of MiB.
	releaseTransferDeadline = 30 * time.Minute

	// releasesTmpDir is the staging directory inside RELEASES_DIR.
	releasesTmpDir = ".tmp"

	// Admin routes: 5 a minute per client IP. Downloads: a light limit that
	// still allows resumed (Range) downloads.
	releaseAdminPerMinute    = 5
	releaseAdminBurst        = 5
	releaseDownloadPerMinute = 60
	releaseDownloadBurst     = 30

	messageReleasesNotConfigured = "releases are not configured"
	messageReleaseNotFound       = "release not found"
	messageInvalidReleaseToken   = "invalid release token"

	// releaseUploadPath is the one route exempt from the 2 MiB body limit.
	releaseUploadPath = "/api/v1/admin/releases"
)

// releaseVersion is strict MAJOR.MINOR.PATCH, the same as the
// app_releases_version_format CHECK.
var releaseVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

var (
	releaseOSes   = []string{"windows", "linux", "darwin"}
	releaseArches = []string{"amd64", "arm64", "universal"}
)

type releaseAssetResponse struct {
	OS        string `json:"os"`
	Arch      string `json:"arch"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature"`
	// URL is relative to the server: the client prefixes its base URL.
	URL string `json:"url"`
}

type releaseResponse struct {
	Version     string                 `json:"version"`
	PublishedAt time.Time              `json:"published_at"`
	Notes       string                 `json:"notes"`
	Yanked      bool                   `json:"yanked"`
	Assets      []releaseAssetResponse `json:"assets"`
}

func newReleaseResponse(release db.AppRelease, assets []db.AppReleaseAsset) releaseResponse {
	out := releaseResponse{
		Version:     release.Version,
		PublishedAt: release.PublishedAt,
		Notes:       release.Notes,
		Yanked:      release.Yanked,
		Assets:      make([]releaseAssetResponse, 0, len(assets)),
	}
	for _, asset := range assets {
		out.Assets = append(out.Assets, releaseAssetResponse{
			OS:        asset.Os,
			Arch:      asset.Arch,
			Size:      asset.Size,
			SHA256:    asset.Sha256,
			Signature: asset.Signature,
			URL:       "/api/v1/releases/" + release.Version + "/download/" + asset.Os + "/" + asset.Arch,
		})
	}
	return out
}

// PrepareReleasesDir creates RELEASES_DIR and its staging directory, and
// empties the staging directory of uploads a crash left behind.
func PrepareReleasesDir(dir string) error {
	tmp := filepath.Join(dir, releasesTmpDir)
	if err := os.MkdirAll(tmp, 0o750); err != nil {
		return fmt.Errorf("creating RELEASES_DIR: %w", err)
	}

	entries, err := os.ReadDir(tmp)
	if err != nil {
		return fmt.Errorf("reading %s: %w", tmp, err)
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(tmp, entry.Name())); err != nil {
			return fmt.Errorf("clearing stale upload %s: %w", entry.Name(), err)
		}
	}
	return nil
}

// releasesConfigured reports whether publishing is on.
func (a *api) releasesConfigured() bool {
	return a.releasesDir != "" && a.releaseTokenHash != nil
}

// requireReleaseToken answers 409 when publishing is off and 401 for a
// missing or wrong token. The comparison is constant-time over SHA-256
// digests, so neither the token's content nor its length leaks.
func (a *api) requireReleaseToken(w http.ResponseWriter, r *http.Request) bool {
	if !a.releasesConfigured() {
		a.writeError(w, r, http.StatusConflict, codeConflict, messageReleasesNotConfigured)
		return false
	}

	token, ok := bearerToken(r)
	presented := sha256.Sum256([]byte(token))
	if !ok || subtle.ConstantTimeCompare(presented[:], a.releaseTokenHash) != 1 {
		a.writeError(w, r, http.StatusUnauthorized, codeUnauthorized, messageInvalidReleaseToken)
		return false
	}
	return true
}

// stagedAsset is one uploaded file waiting in the staging directory.
type stagedAsset struct {
	os, arch  string
	filename  string
	tmpPath   string
	size      int64
	sha256    string
	signature string
	hasFile   bool
}

// releaseUpload is a parsed publish request.
type releaseUpload struct {
	version   string
	notes     string
	hasNotes  bool
	assets    map[string]*stagedAsset // key "<os>_<arch>"
	stagedDir string
}

// handlePublishRelease is POST /admin/releases: multipart version, notes, and
// asset_<os>_<arch> files with sig_<os>_<arch> signatures. A new version is
// 201; adding assets to an existing one is 200.
func (a *api) handlePublishRelease(w http.ResponseWriter, r *http.Request) {
	if !a.requireReleaseToken(w, r) {
		return
	}

	limit := a.releaseUploadLimit
	if limit == 0 {
		limit = maxReleaseUpload
	}
	if r.ContentLength > limit {
		a.writeError(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, bodyTooLargeError{limit: limit}.Error())
		return
	}

	// Only now, with the token checked, may the request take long.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(releaseTransferDeadline))
	_ = rc.SetWriteDeadline(time.Now().Add(releaseTransferDeadline))
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	stagedDir, err := os.MkdirTemp(filepath.Join(a.releasesDir, releasesTmpDir), "publish-")
	if err != nil {
		a.serverError(w, r, fmt.Errorf("creating release staging directory: %w", err))
		return
	}
	// Whatever is still staged when the request ends (everything, on
	// failure) goes; files already moved into place are not in here.
	defer func() { _ = os.RemoveAll(stagedDir) }()

	upload, err := readReleaseUpload(r, stagedDir)
	if err != nil {
		a.writeReleaseUploadError(w, r, err)
		return
	}

	assets := make([]db.AppReleaseAsset, 0, len(upload.assets))
	for _, key := range slices.Sorted(maps.Keys(upload.assets)) {
		staged := upload.assets[key]
		assets = append(assets, db.AppReleaseAsset{
			Os:        staged.os,
			Arch:      staged.arch,
			Filename:  staged.filename,
			Size:      staged.size,
			Sha256:    staged.sha256,
			Signature: staged.signature,
		})
	}

	var placed []string
	release, created, err := a.store.PublishAppRelease(r.Context(), db.PublishAppReleaseParams{
		Version: upload.version,
		Notes:   upload.notes,
		Assets:  assets,
	}, func() error {
		for _, key := range slices.Sorted(maps.Keys(upload.assets)) {
			staged := upload.assets[key]
			dest := a.releaseFilePath(upload.version, staged.os, staged.arch, staged.filename)
			if mkErr := os.MkdirAll(filepath.Dir(dest), 0o750); mkErr != nil {
				return fmt.Errorf("creating release directory: %w", mkErr)
			}
			if mvErr := os.Rename(staged.tmpPath, dest); mvErr != nil {
				return fmt.Errorf("moving release asset into place: %w", mvErr)
			}
			placed = append(placed, dest)
		}
		return nil
	})
	if err != nil {
		// Nothing was committed: take back any file already moved.
		for _, path := range placed {
			_ = os.Remove(path)
			_ = os.Remove(filepath.Dir(path)) // only if now empty
		}
		_ = os.Remove(filepath.Join(a.releasesDir, upload.version)) // only if now empty
		a.writePublishError(w, r, err)
		return
	}

	all, err := a.store.ListAppReleaseAssetsByRelease(r.Context(), release.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	a.writeJSON(w, r, status, newReleaseResponse(release, all))
}

// releaseUploadError is a client mistake in the multipart body: 400.
type releaseUploadError struct{ msg string }

func (e releaseUploadError) Error() string { return e.msg }

func uploadErrorf(format string, args ...any) error {
	return releaseUploadError{msg: fmt.Sprintf(format, args...)}
}

// readReleaseUpload streams the multipart body: small fields into memory,
// asset files into stagedDir with their SHA-256 computed on the way. It then
// checks the whole upload is consistent.
func readReleaseUpload(r *http.Request, stagedDir string) (*releaseUpload, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, uploadErrorf("body must be multipart/form-data: %v", err)
	}

	upload := &releaseUpload{assets: map[string]*stagedAsset{}, stagedDir: stagedDir}
	seenVersion := false

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, readError(err)
		}

		err = upload.readPart(part, &seenVersion)
		_ = part.Close()
		if err != nil {
			return nil, err
		}
	}

	if !seenVersion {
		return nil, uploadErrorf("version is required")
	}
	if !releaseVersion.MatchString(upload.version) {
		return nil, uploadErrorf("version %q must be MAJOR.MINOR.PATCH, e.g. 1.4.0", upload.version)
	}
	if len(upload.assets) == 0 {
		return nil, uploadErrorf("at least one asset_<os>_<arch> file is required")
	}
	for key, asset := range upload.assets {
		if !asset.hasFile {
			return nil, uploadErrorf("sig_%s has no matching asset_%s file", key, key)
		}
		if asset.signature == "" {
			return nil, uploadErrorf("asset_%s needs a sig_%s signature", key, key)
		}
	}

	return upload, nil
}

// readPart handles one multipart part.
func (u *releaseUpload) readPart(part *multipart.Part, seenVersion *bool) error {
	name := part.FormName()

	switch {
	case name == "version":
		if *seenVersion {
			return uploadErrorf("version is given twice")
		}
		value, err := readSmallField(part, maxReleaseField, name)
		if err != nil {
			return err
		}
		*seenVersion = true
		u.version = strings.TrimSpace(value)
		return nil

	case name == "notes":
		if u.hasNotes {
			return uploadErrorf("notes are given twice")
		}
		value, err := readSmallField(part, maxReleaseNotes, name)
		if err != nil {
			return err
		}
		u.hasNotes = true
		u.notes = value
		return nil

	case strings.HasPrefix(name, "asset_"):
		key, err := assetKey(strings.TrimPrefix(name, "asset_"), name)
		if err != nil {
			return err
		}
		asset := u.asset(key)
		if asset.hasFile {
			return uploadErrorf("%s is given twice", name)
		}
		return u.stageFile(part, asset, name)

	case strings.HasPrefix(name, "sig_"):
		key, err := assetKey(strings.TrimPrefix(name, "sig_"), name)
		if err != nil {
			return err
		}
		asset := u.asset(key)
		if asset.signature != "" {
			return uploadErrorf("%s is given twice", name)
		}
		value, err := readSmallField(part, maxReleaseField, name)
		if err != nil {
			return err
		}
		signature := strings.TrimSpace(value)
		decoded, err := base64.StdEncoding.DecodeString(signature)
		if err != nil || len(decoded) != ed25519.SignatureSize {
			return uploadErrorf("%s must be a base64 ed25519 signature (%d bytes)", name, ed25519.SignatureSize)
		}
		asset.signature = signature
		return nil

	default:
		return uploadErrorf("unknown field %q: want version, notes, asset_<os>_<arch> and sig_<os>_<arch>", name)
	}
}

// asset returns the entry for key, creating it.
func (u *releaseUpload) asset(key string) *stagedAsset {
	asset, ok := u.assets[key]
	if !ok {
		osName, arch, _ := strings.Cut(key, "_")
		asset = &stagedAsset{os: osName, arch: arch}
		u.assets[key] = asset
	}
	return asset
}

// stageFile streams one asset into the staging directory, hashing it.
func (u *releaseUpload) stageFile(part *multipart.Part, asset *stagedAsset, field string) error {
	filename, err := partFilename(part, field)
	if err != nil {
		return err
	}

	file, err := os.CreateTemp(u.stagedDir, "asset-")
	if err != nil {
		return fmt.Errorf("staging %s: %w", field, err)
	}
	hash := sha256.New()
	size, copyErr := io.Copy(io.MultiWriter(file, hash), part)
	closeErr := file.Close()
	if copyErr != nil {
		return readError(copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("staging %s: %w", field, closeErr)
	}

	asset.hasFile = true
	asset.filename = filename
	asset.tmpPath = file.Name()
	asset.size = size
	asset.sha256 = hex.EncodeToString(hash.Sum(nil))
	return nil
}

// partFilename reads the filename straight from Content-Disposition:
// multipart.Part.FileName would silently strip a path, and a name with a
// path in it must be refused, not trimmed.
func partFilename(part *multipart.Part, field string) (string, error) {
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		return "", uploadErrorf("%s has a malformed Content-Disposition", field)
	}

	name, ok := params["filename"]
	if !ok {
		return "", uploadErrorf("%s must be a file upload with a filename", field)
	}
	if err := validateReleaseFilename(name); err != nil {
		return "", uploadErrorf("%s: %v", field, err)
	}
	return name, nil
}

// validateReleaseFilename accepts a bare file name only.
func validateReleaseFilename(name string) error {
	switch {
	case name == "" || name == "." || name == "..":
		return fmt.Errorf("filename %q is not a file name", name)
	case strings.ContainsAny(name, `/\`):
		return fmt.Errorf("filename %q must not contain a path separator", name)
	case len(name) > maxReleaseFilename:
		return fmt.Errorf("filename must be at most %d bytes", maxReleaseFilename)
	case strings.IndexFunc(name, unicode.IsControl) >= 0 || strings.ContainsAny(name, `:*?"<>|`):
		return fmt.Errorf("filename %q contains a character that is not allowed", name)
	}
	return nil
}

// assetKey checks "<os>_<arch>" from a field name.
func assetKey(key, field string) (string, error) {
	osName, arch, ok := strings.Cut(key, "_")
	if !ok || !slices.Contains(releaseOSes, osName) || !slices.Contains(releaseArches, arch) {
		return "", uploadErrorf("%s: want <os>_<arch> with os one of %s and arch one of %s",
			field, strings.Join(releaseOSes, ", "), strings.Join(releaseArches, ", "))
	}
	return key, nil
}

// readSmallField reads a non-file part of at most limit bytes.
func readSmallField(part *multipart.Part, limit int64, field string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(part, limit+1))
	if err != nil {
		return "", readError(err)
	}
	if int64(len(data)) > limit {
		return "", uploadErrorf("%s must be at most %d bytes", field, limit)
	}
	return string(data), nil
}

// readError turns the body cap into a 413 and other read failures into 400s.
func readError(err error) error {
	var maxBytes *http.MaxBytesError
	if errors.As(err, &maxBytes) {
		return bodyTooLargeError{limit: maxBytes.Limit}
	}
	return uploadErrorf("reading the upload: %v", err)
}

// writeReleaseUploadError answers a failed upload read.
func (a *api) writeReleaseUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge bodyTooLargeError
	var bad releaseUploadError
	switch {
	case errors.As(err, &tooLarge):
		a.writeError(w, r, http.StatusRequestEntityTooLarge, codeTooLarge, tooLarge.Error())
	case errors.As(err, &bad):
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, bad.Error())
	default:
		a.serverError(w, r, err)
	}
}

// writePublishError answers a failed publish transaction.
func (a *api) writePublishError(w http.ResponseWriter, r *http.Request, err error) {
	var exists db.ReleaseAssetExistsError
	switch {
	case errors.As(err, &exists):
		a.writeError(w, r, http.StatusConflict, codeConflict,
			fmt.Sprintf("version already has a %s/%s asset; assets are never replaced, publish a new version", exists.OS, exists.Arch))
	case errors.Is(err, db.ErrReleaseYanked):
		a.writeError(w, r, http.StatusConflict, codeConflict, "version is yanked; publish a new version")
	case errors.Is(err, db.ErrReleaseNotesDiffer):
		a.writeError(w, r, http.StatusConflict, codeConflict,
			"version already exists with different notes; re-publishing only adds assets (send the same notes, or none)")
	default:
		a.serverError(w, r, err)
	}
}

// handleYankRelease is DELETE /admin/releases/{version}: the release leaves
// "latest" but stays in the history, files included. Repeating it is fine.
func (a *api) handleYankRelease(w http.ResponseWriter, r *http.Request) {
	if !a.requireReleaseToken(w, r) {
		return
	}

	version := r.PathValue("version")
	if !releaseVersion.MatchString(version) {
		a.writeError(w, r, http.StatusNotFound, codeNotFound, messageReleaseNotFound)
		return
	}

	rows, err := a.store.YankAppRelease(r.Context(), version)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	if rows == 0 {
		a.writeError(w, r, http.StatusNotFound, codeNotFound, messageReleaseNotFound)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleListReleases is the public history, newest first in semver order,
// yanked releases included and marked.
func (a *api) handleListReleases(w http.ResponseWriter, r *http.Request) {
	releases, err := a.store.ListAppReleases(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	assets, err := a.store.ListAppReleaseAssets(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	byRelease := map[string][]db.AppReleaseAsset{}
	for _, asset := range assets {
		id := asset.ReleaseID.String()
		byRelease[id] = append(byRelease[id], asset)
	}

	out := make([]releaseResponse, 0, len(releases))
	for _, release := range releases {
		out = append(out, newReleaseResponse(release, byRelease[release.ID.String()]))
	}
	a.writeJSON(w, r, http.StatusOK, out)
}

// handleLatestRelease is GET /releases/latest?os=&arch=: the newest
// non-yanked release with an asset for that platform, or 404.
func (a *api) handleLatestRelease(w http.ResponseWriter, r *http.Request) {
	osName, arch := r.URL.Query().Get("os"), r.URL.Query().Get("arch")
	if !slices.Contains(releaseOSes, osName) || !slices.Contains(releaseArches, arch) {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			fmt.Sprintf("os must be one of %s and arch one of %s",
				strings.Join(releaseOSes, ", "), strings.Join(releaseArches, ", ")))
		return
	}

	release, err := a.store.GetLatestAppRelease(r.Context(), db.GetLatestAppReleaseParams{Os: osName, Arch: arch})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.writeError(w, r, http.StatusNotFound, codeNotFound,
				fmt.Sprintf("no release for %s/%s", osName, arch))
			return
		}
		a.serverError(w, r, err)
		return
	}

	assets, err := a.store.ListAppReleaseAssetsByRelease(r.Context(), release.ID)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	a.writeJSON(w, r, http.StatusOK, newReleaseResponse(release, assets))
}

// handleDownloadRelease serves one asset with http.ServeContent: Range
// requests, Content-Length, and an ETag of its SHA-256 so a resumed download
// (If-Range) cannot splice two different files.
func (a *api) handleDownloadRelease(w http.ResponseWriter, r *http.Request) {
	version, osName, arch := r.PathValue("version"), r.PathValue("os"), r.PathValue("arch")
	if a.releasesDir == "" || !releaseVersion.MatchString(version) ||
		!slices.Contains(releaseOSes, osName) || !slices.Contains(releaseArches, arch) {
		a.writeError(w, r, http.StatusNotFound, codeNotFound, messageReleaseNotFound)
		return
	}

	asset, err := a.store.GetAppReleaseAssetForDownload(r.Context(), db.GetAppReleaseAssetForDownloadParams{
		Version: version, Os: osName, Arch: arch,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			a.writeError(w, r, http.StatusNotFound, codeNotFound, messageReleaseNotFound)
			return
		}
		a.serverError(w, r, err)
		return
	}

	file, err := os.Open(a.releaseFilePath(version, osName, arch, asset.Filename))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			a.logger.ErrorContext(r.Context(), "release asset recorded but missing on disk",
				slog.String("version", version), slog.String("os", osName), slog.String("arch", arch))
			a.writeError(w, r, http.StatusNotFound, codeNotFound, messageReleaseNotFound)
			return
		}
		a.serverError(w, r, err)
		return
	}
	defer file.Close()

	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(releaseTransferDeadline))

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": asset.Filename}))
	w.Header().Set("ETag", `"`+asset.Sha256+`"`)
	http.ServeContent(w, r, asset.Filename, asset.PublishedAt, file)
}

// releaseFilePath is where an asset lives. Every part is validated before it
// gets here (version format, os/arch lists, bare filename).
func (a *api) releaseFilePath(version, osName, arch, filename string) string {
	return filepath.Join(a.releasesDir, version, osName+"-"+arch, filename)
}
