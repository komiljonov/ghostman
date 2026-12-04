package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/komiljonov/ghostman/internal/authz"
	"github.com/komiljonov/ghostman/internal/db"
	"github.com/komiljonov/ghostman/internal/ratelimit"
	"github.com/komiljonov/ghostman/internal/testdb"
)

const testReleaseToken = "test-release-token-0123456789abcdef"

// releasesFixture is the router with releases configured over a fresh
// database and a temporary RELEASES_DIR.
type releasesFixture struct {
	api     *api
	handler http.Handler
	pool    *pgxpool.Pool
	dir     string
}

func newReleasesFixture(t *testing.T, configure func(*api)) releasesFixture {
	t.Helper()

	pool := testdb.New(t, "api")
	store := db.NewStore(pool)
	dir := t.TempDir()
	if err := PrepareReleasesDir(dir); err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256([]byte(testReleaseToken))
	a := &api{
		logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		pool:             pool,
		store:            store,
		authz:            authz.New(store),
		releasesDir:      dir,
		releaseTokenHash: hash[:],
	}
	if configure != nil {
		configure(a)
	}

	return releasesFixture{api: a, handler: a.routes(), pool: pool, dir: dir}
}

// releasePart is one multipart part of a publish request.
type releasePart struct {
	field    string
	filename string // set for files; written verbatim into Content-Disposition
	content  []byte
}

func fileField(osArch, filename string, content []byte) releasePart {
	return releasePart{field: "asset_" + osArch, filename: filename, content: content}
}

func sigField(osArch string) releasePart {
	sig := make([]byte, 64)
	_, _ = rand.Read(sig)
	return releasePart{field: "sig_" + osArch, content: []byte(base64.StdEncoding.EncodeToString(sig))}
}

func textField(field, value string) releasePart {
	return releasePart{field: field, content: []byte(value)}
}

// asset is the parts for one os/arch: file + signature.
func asset(osArch, filename string, content []byte) []releasePart {
	return []releasePart{fileField(osArch, filename, content), sigField(osArch)}
}

func multipartBody(t *testing.T, parts []releasePart) (*bytes.Buffer, string) {
	t.Helper()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for _, part := range parts {
		header := textproto.MIMEHeader{}
		disposition := fmt.Sprintf(`form-data; name="%s"`, part.field)
		if part.filename != "" || strings.HasPrefix(part.field, "asset_") {
			disposition += fmt.Sprintf(`; filename="%s"`, strings.ReplaceAll(part.filename, `\`, `\\`))
		}
		header.Set("Content-Disposition", disposition)
		w, err := mw.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(part.content)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, mw.FormDataContentType()
}

func (f releasesFixture) publish(t *testing.T, token string, parts ...[]releasePart) *httptest.ResponseRecorder {
	t.Helper()

	var all []releasePart
	for _, p := range parts {
		all = append(all, p...)
	}
	body, contentType := multipartBody(t, all)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/admin/releases", body)
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f releasesFixture) mustPublish(t *testing.T, wantStatus int, parts ...[]releasePart) releaseResponse {
	t.Helper()

	rec := f.publish(t, testReleaseToken, parts...)
	if rec.Code != wantStatus {
		t.Fatalf("publish: status = %d, want %d (body: %s)", rec.Code, wantStatus, rec.Body)
	}
	var release releaseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &release); err != nil {
		t.Fatalf("decoding release: %v", err)
	}
	return release
}

func version(v string) []releasePart { return []releasePart{textField("version", v)} }

func (f releasesFixture) get(t *testing.T, path string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

func (f releasesFixture) list(t *testing.T) []releaseResponse {
	t.Helper()

	rec := f.get(t, "/api/v1/releases", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status = %d (body: %s)", rec.Code, rec.Body)
	}
	var releases []releaseResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &releases); err != nil {
		t.Fatal(err)
	}
	return releases
}

// latest returns the latest version for os/arch, or "" on 404.
func (f releasesFixture) latest(t *testing.T, osName, arch string) string {
	t.Helper()

	rec := f.get(t, "/api/v1/releases/latest?os="+osName+"&arch="+arch, nil)
	switch rec.Code {
	case http.StatusNotFound:
		return ""
	case http.StatusOK:
		var release releaseResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &release); err != nil {
			t.Fatal(err)
		}
		return release.Version
	default:
		t.Fatalf("latest %s/%s: status = %d (body: %s)", osName, arch, rec.Code, rec.Body)
		return ""
	}
}

func (f releasesFixture) yank(t *testing.T, v string) int {
	t.Helper()

	req := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/api/v1/admin/releases/"+v, nil)
	req.Header.Set("Authorization", "Bearer "+testReleaseToken)
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec.Code
}

// files lists every file under RELEASES_DIR, relative, staging included.
func (f releasesFixture) files(t *testing.T) []string {
	t.Helper()

	var files []string
	err := filepath.WalkDir(f.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(f.dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func (f releasesFixture) assetRows(t *testing.T) int {
	t.Helper()

	var n int
	if err := f.pool.QueryRow(t.Context(), `SELECT count(*) FROM app_release_assets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func TestReleasePublishAndAddPlatform(t *testing.T) {
	f := newReleasesFixture(t, nil)
	windows := randomBytes(64 << 10)
	linux := randomBytes(48 << 10)

	release := f.mustPublish(t, http.StatusCreated,
		version("1.4.0"), []releasePart{textField("notes", "## Fixes\n- things")},
		asset("windows_amd64", "Ghostman Setup 1.4.0.exe", windows))
	if release.Version != "1.4.0" || release.Notes != "## Fixes\n- things" || release.Yanked || len(release.Assets) != 1 {
		t.Fatalf("release = %+v", release)
	}
	got := release.Assets[0]
	if got.OS != "windows" || got.Arch != "amd64" || got.Size != int64(len(windows)) || got.SHA256 != sha256Hex(windows) ||
		got.URL != "/api/v1/releases/1.4.0/download/windows/amd64" || got.Signature == "" {
		t.Errorf("asset = %+v", got)
	}

	// The stored file is the upload, byte for byte, and its hash is the
	// recorded one.
	stored, err := os.ReadFile(filepath.Join(f.dir, "1.4.0", "windows-amd64", "Ghostman Setup 1.4.0.exe"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, windows) || sha256Hex(stored) != got.SHA256 {
		t.Error("the stored file differs from the upload or its recorded sha256")
	}

	// Adding another platform to the same version: 200, both assets, notes
	// may be repeated or left out.
	release = f.mustPublish(t, http.StatusOK, version("1.4.0"), []releasePart{textField("notes", "## Fixes\n- things")},
		asset("linux_amd64", "ghostman", linux))
	if len(release.Assets) != 2 {
		t.Fatalf("assets after adding linux = %+v", release.Assets)
	}
	f.mustPublish(t, http.StatusOK, version("1.4.0"), asset("darwin_universal", "Ghostman.dmg", []byte("dmg")))

	// Different notes on a re-publish are refused, not applied.
	if rec := f.publish(t, testReleaseToken, version("1.4.0"), []releasePart{textField("notes", "other")},
		asset("linux_arm64", "ghostman", []byte("arm"))); rec.Code != http.StatusConflict {
		t.Errorf("different notes: status = %d, want 409", rec.Code)
	}

	// No staging leftovers.
	for _, file := range f.files(t) {
		if strings.HasPrefix(file, ".tmp/") {
			t.Errorf("staging left behind %s", file)
		}
	}
}

func TestReleaseReplaceIsRefused(t *testing.T) {
	f := newReleasesFixture(t, nil)
	original := []byte("original build")
	f.mustPublish(t, http.StatusCreated, version("2.0.0"), asset("windows_amd64", "app.exe", original))

	// Replacing, even alongside a new platform: 409, and the whole call is
	// refused, so the new platform is not added either.
	rec := f.publish(t, testReleaseToken, version("2.0.0"),
		asset("windows_amd64", "app.exe", []byte("tampered")), asset("linux_amd64", "app", []byte("new")))
	if rec.Code != http.StatusConflict || !strings.Contains(decodeEnvelope(t, rec).Error.Message, "windows/amd64") {
		t.Fatalf("replace: status = %d (body: %s), want 409 naming windows/amd64", rec.Code, rec.Body)
	}

	stored, _ := os.ReadFile(filepath.Join(f.dir, "2.0.0", "windows-amd64", "app.exe"))
	if !bytes.Equal(stored, original) {
		t.Error("the original file was overwritten")
	}
	if files := f.files(t); len(files) != 1 {
		t.Errorf("files = %v, want only the original", files)
	}
	if n := f.assetRows(t); n != 1 {
		t.Errorf("%d asset rows, want 1", n)
	}
}

func TestReleaseFailedPublishLeavesNoFiles(t *testing.T) {
	f := newReleasesFixture(t, nil)

	// Block the second destination (sorted: darwin first, then windows)
	// with a non-empty directory, so its rename fails after the first file
	// is already in place.
	blocked := filepath.Join(f.dir, "3.0.0", "windows-amd64", "app.exe")
	if err := os.MkdirAll(filepath.Join(blocked, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}

	rec := f.publish(t, testReleaseToken, version("3.0.0"),
		asset("darwin_arm64", "app.dmg", []byte("mac")), asset("windows_amd64", "app.exe", []byte("win")))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body: %s)", rec.Code, rec.Body)
	}

	if _, err := os.Stat(filepath.Join(f.dir, "3.0.0", "darwin-arm64", "app.dmg")); !os.IsNotExist(err) {
		t.Error("the file placed before the failure was not removed")
	}
	for _, file := range f.files(t) {
		if strings.HasPrefix(file, ".tmp/") {
			t.Errorf("staging left behind %s", file)
		}
	}
	if n := f.assetRows(t); n != 0 {
		t.Errorf("%d asset rows, want none", n)
	}
	if releases := f.list(t); len(releases) != 0 {
		t.Errorf("releases = %+v, want none", releases)
	}

	// A rejected upload stages nothing either.
	if rec := f.publish(t, testReleaseToken, version("not-semver"), asset("linux_amd64", "app", []byte("x"))); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad version: status = %d", rec.Code)
	}
	for _, file := range f.files(t) {
		if strings.HasPrefix(file, ".tmp/") {
			t.Errorf("staging left behind %s", file)
		}
	}
}

func TestReleaseAuth(t *testing.T) {
	f := newReleasesFixture(t, nil)
	parts := [][]releasePart{version("1.0.0"), asset("linux_amd64", "app", []byte("x"))}

	for name, token := range map[string]string{"missing": "", "wrong": "wrong-token", "prefix": testReleaseToken[:10]} {
		if rec := f.publish(t, token, parts...); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s token: status = %d, want 401", name, rec.Code)
		}
	}
	// A user session is not a release token.
	if rec := do(t, f.handler, http.MethodDelete, "/api/v1/admin/releases/1.0.0", "", "some-session-token"); rec.Code != http.StatusUnauthorized {
		t.Errorf("yank with another token: status = %d, want 401", rec.Code)
	}
	if n := f.assetRows(t); n != 0 {
		t.Error("an unauthorised publish stored something")
	}
}

func TestReleasesUnconfigured(t *testing.T) {
	for name, configure := range map[string]func(*api){
		"no token": func(a *api) { a.releaseTokenHash = nil },
		"no dir":   func(a *api) { a.releasesDir = "" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newReleasesFixture(t, configure)

			rec := f.publish(t, testReleaseToken, version("1.0.0"), asset("linux_amd64", "app", []byte("x")))
			if rec.Code != http.StatusConflict || decodeEnvelope(t, rec).Error.Message != messageReleasesNotConfigured {
				t.Errorf("publish: status = %d (body: %s), want 409 %q", rec.Code, rec.Body, messageReleasesNotConfigured)
			}
			if code := f.yank(t, "1.0.0"); code != http.StatusConflict {
				t.Errorf("yank: status = %d, want 409", code)
			}
			// Public reads still work.
			if releases := f.list(t); len(releases) != 0 {
				t.Errorf("list = %+v, want []", releases)
			}
			if rec := f.get(t, "/api/v1/releases", nil); strings.TrimSpace(rec.Body.String()) != "[]" {
				t.Errorf("list body = %s, want []", rec.Body)
			}
			if v := f.latest(t, "linux", "amd64"); v != "" {
				t.Errorf("latest = %q, want 404", v)
			}
		})
	}
}

func TestReleaseSizeCap(t *testing.T) {
	f := newReleasesFixture(t, func(a *api) { a.releaseUploadLimit = 64 << 10 })

	// Streamed past the cap (no Content-Length): 413, nothing kept.
	body, contentType := multipartBody(t, append(version("1.0.0"), asset("linux_amd64", "app", randomBytes(100<<10))...))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/admin/releases", io.MultiReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+testReleaseToken)
	req.ContentLength = -1
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("streamed over the cap: status = %d (body: %s), want 413", rec.Code, rec.Body)
	}
	if files := f.files(t); len(files) != 0 {
		t.Errorf("files = %v, want none", files)
	}

	// Declared over the cap: refused before reading.
	if rec := f.publish(t, testReleaseToken, version("1.0.0"), asset("linux_amd64", "app", randomBytes(100<<10))); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared over the cap: status = %d, want 413", rec.Code)
	}

	// Under it: fine.
	f.mustPublish(t, http.StatusCreated, version("1.0.0"), asset("linux_amd64", "app", randomBytes(32<<10)))
}

func TestReleaseUploadExemptFromAPIBodyLimit(t *testing.T) {
	f := newReleasesFixture(t, nil)

	big := randomBytes(maxRequestBody + 1<<20)
	release := f.mustPublish(t, http.StatusCreated, version("1.0.0"), asset("linux_amd64", "app", big))
	if release.Assets[0].Size != int64(len(big)) {
		t.Errorf("size = %d, want %d", release.Assets[0].Size, len(big))
	}
}

func TestReleaseFilenameSanitising(t *testing.T) {
	f := newReleasesFixture(t, nil)

	for _, name := range []string{"../evil.exe", "../../etc/passwd", "dir/app.exe", `dir\app.exe`, `..\evil.exe`, "..", ".", "", "a\x01b", "c:app"} {
		rec := f.publish(t, testReleaseToken, version("1.0.0"), asset("linux_amd64", name, []byte("x")))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("filename %q: status = %d, want 400 (body: %s)", name, rec.Code, rec.Body)
		}
	}
	if files := f.files(t); len(files) != 0 {
		t.Errorf("files = %v, want none", files)
	}
	// Nothing escaped RELEASES_DIR either.
	if _, err := os.Stat(filepath.Join(filepath.Dir(f.dir), "evil.exe")); !os.IsNotExist(err) {
		t.Error("a file was written outside RELEASES_DIR")
	}

	// Spaces, dots and non-ASCII are fine.
	f.mustPublish(t, http.StatusCreated, version("1.0.0"), asset("linux_amd64", "ghostman-1.0.0 (x64) ✓.AppImage", []byte("x")))
}

func TestReleaseUploadValidation(t *testing.T) {
	f := newReleasesFixture(t, nil)
	file := fileField("linux_amd64", "app", []byte("x"))

	cases := map[string][][]releasePart{
		"no version":          {asset("linux_amd64", "app", []byte("x"))},
		"bad version":         {version("1.4"), asset("linux_amd64", "app", []byte("x"))},
		"leading zero":        {version("1.04.0"), asset("linux_amd64", "app", []byte("x"))},
		"prefixed version":    {version("v1.4.0"), asset("linux_amd64", "app", []byte("x"))},
		"no assets":           {version("1.0.0")},
		"asset without sig":   {version("1.0.0"), {file}},
		"sig without asset":   {version("1.0.0"), asset("linux_amd64", "app", []byte("x")), {sigField("darwin_arm64")}},
		"sig not base64":      {version("1.0.0"), {file, textField("sig_linux_amd64", "%%%")}},
		"sig wrong length":    {version("1.0.0"), {file, textField("sig_linux_amd64", base64.StdEncoding.EncodeToString([]byte("short")))}},
		"unknown os":          {version("1.0.0"), asset("freebsd_amd64", "app", []byte("x"))},
		"unknown arch":        {version("1.0.0"), asset("linux_386", "app", []byte("x"))},
		"unknown field":       {version("1.0.0"), asset("linux_amd64", "app", []byte("x")), {textField("channel", "beta")}},
		"duplicate asset":     {version("1.0.0"), asset("linux_amd64", "app", []byte("x")), {fileField("linux_amd64", "app2", []byte("y"))}},
		"asset not a file":    {version("1.0.0"), {textField("sig_linux_amd64", ""), {field: "asset_linux_amd64x", content: []byte("x")}}},
		"notes over 64 KiB":   {version("1.0.0"), {textField("notes", strings.Repeat("n", maxReleaseNotes+1))}, asset("linux_amd64", "app", []byte("x"))},
		"version given twice": {version("1.0.0"), version("1.0.1"), asset("linux_amd64", "app", []byte("x"))},
	}
	for name, parts := range cases {
		if rec := f.publish(t, testReleaseToken, parts...); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400 (body: %s)", name, rec.Code, rec.Body)
		}
	}

	// Not multipart at all.
	if rec := do(t, f.handler, http.MethodPost, "/api/v1/admin/releases", `{"version":"1.0.0"}`, testReleaseToken); rec.Code != http.StatusBadRequest {
		t.Errorf("JSON body: status = %d, want 400", rec.Code)
	}
	if n := f.assetRows(t); n != 0 {
		t.Errorf("%d asset rows after only bad uploads", n)
	}
}

func TestReleaseLatestAndSemver(t *testing.T) {
	f := newReleasesFixture(t, nil)
	small := []byte("bin")

	// Published out of order on purpose: semver decides, not publish time.
	f.mustPublish(t, http.StatusCreated, version("1.9.0"), asset("windows_amd64", "a.exe", small), asset("linux_amd64", "a", small))
	f.mustPublish(t, http.StatusCreated, version("1.10.0"), asset("windows_amd64", "a.exe", small))
	f.mustPublish(t, http.StatusCreated, version("1.2.0"), asset("windows_amd64", "a.exe", small), asset("linux_amd64", "a", small),
		asset("darwin_arm64", "a.dmg", small))

	var order []string
	for _, r := range f.list(t) {
		order = append(order, r.Version)
	}
	if strings.Join(order, " ") != "1.10.0 1.9.0 1.2.0" {
		t.Errorf("list order = %v, want 1.10.0 1.9.0 1.2.0", order)
	}

	for _, c := range []struct{ os, arch, want string }{
		{"windows", "amd64", "1.10.0"},
		{"linux", "amd64", "1.9.0"},  // the newest has no linux build
		{"darwin", "arm64", "1.2.0"}, // only the oldest has a mac build
		{"darwin", "universal", ""},
		{"linux", "arm64", ""},
	} {
		if got := f.latest(t, c.os, c.arch); got != c.want {
			t.Errorf("latest %s/%s = %q, want %q", c.os, c.arch, got, c.want)
		}
	}

	for _, query := range []string{"", "?os=linux", "?os=plan9&arch=amd64", "?os=linux&arch=x86"} {
		if rec := f.get(t, "/api/v1/releases/latest"+query, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("latest%s: status = %d, want 400", query, rec.Code)
		}
	}
}

func TestReleaseYank(t *testing.T) {
	f := newReleasesFixture(t, nil)
	content := []byte("build")
	f.mustPublish(t, http.StatusCreated, version("1.0.0"), asset("linux_amd64", "a", content))
	f.mustPublish(t, http.StatusCreated, version("1.1.0"), asset("linux_amd64", "a", content))

	if code := f.yank(t, "1.1.0"); code != http.StatusNoContent {
		t.Fatalf("yank: status = %d, want 204", code)
	}
	if code := f.yank(t, "1.1.0"); code != http.StatusNoContent {
		t.Errorf("yank again: status = %d, want 204", code)
	}
	if got := f.latest(t, "linux", "amd64"); got != "1.0.0" {
		t.Errorf("latest after yank = %q, want 1.0.0", got)
	}

	releases := f.list(t)
	if len(releases) != 2 || releases[0].Version != "1.1.0" || !releases[0].Yanked || releases[1].Yanked {
		t.Errorf("history = %+v, want 1.1.0 kept and marked yanked", releases)
	}
	// Files are kept: the yanked build still downloads.
	if rec := f.get(t, "/api/v1/releases/1.1.0/download/linux/amd64", nil); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), content) {
		t.Errorf("yanked download: status = %d", rec.Code)
	}
	// No new assets on a yanked version.
	if rec := f.publish(t, testReleaseToken, version("1.1.0"), asset("windows_amd64", "a.exe", content)); rec.Code != http.StatusConflict {
		t.Errorf("publishing to a yanked version: status = %d, want 409", rec.Code)
	}

	for _, v := range []string{"9.9.9", "nope"} {
		if code := f.yank(t, v); code != http.StatusNotFound {
			t.Errorf("yank %s: status = %d, want 404", v, code)
		}
	}

	// Yanking everything leaves no latest.
	f.yank(t, "1.0.0")
	if got := f.latest(t, "linux", "amd64"); got != "" {
		t.Errorf("latest with everything yanked = %q, want 404", got)
	}
}

func TestReleaseDownload(t *testing.T) {
	f := newReleasesFixture(t, nil)
	content := randomBytes(200 << 10)
	release := f.mustPublish(t, http.StatusCreated, version("1.0.0"), asset("windows_arm64", "Ghostman Setup.exe", content))

	rec := f.get(t, release.Assets[0].URL, nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), content) {
		t.Fatalf("download: status = %d, %d bytes, want the exact %d", rec.Code, rec.Body.Len(), len(content))
	}
	if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprint(len(content)) {
		t.Errorf("Content-Length = %q", cl)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="Ghostman Setup.exe"` {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Header().Get("Accept-Ranges") != "bytes" || rec.Header().Get("ETag") != `"`+sha256Hex(content)+`"` {
		t.Errorf("Accept-Ranges %q, ETag %q", rec.Header().Get("Accept-Ranges"), rec.Header().Get("ETag"))
	}

	// Range, as a resumed download sends it.
	rec = f.get(t, release.Assets[0].URL, http.Header{"Range": {"bytes=1000-1999"}, "If-Range": {`"` + sha256Hex(content) + `"`}})
	if rec.Code != http.StatusPartialContent || !bytes.Equal(rec.Body.Bytes(), content[1000:2000]) {
		t.Fatalf("range: status = %d, %d bytes", rec.Code, rec.Body.Len())
	}
	if cr := rec.Header().Get("Content-Range"); cr != fmt.Sprintf("bytes 1000-1999/%d", len(content)) {
		t.Errorf("Content-Range = %q", cr)
	}
	// A stale If-Range (another file) gets the whole new file, not a splice.
	rec = f.get(t, release.Assets[0].URL, http.Header{"Range": {"bytes=1000-1999"}, "If-Range": {`"stale"`}})
	if rec.Code != http.StatusOK || rec.Body.Len() != len(content) {
		t.Errorf("stale If-Range: status = %d, %d bytes, want the full file", rec.Code, rec.Body.Len())
	}

	for _, path := range []string{
		"/api/v1/releases/1.0.0/download/linux/amd64",   // no such asset
		"/api/v1/releases/2.0.0/download/windows/arm64", // no such version
		"/api/v1/releases/1.0/download/windows/arm64",   // malformed version
		"/api/v1/releases/1.0.0/download/plan9/arm64",
	} {
		if rec := f.get(t, path, nil); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
}

func TestReleaseRateLimits(t *testing.T) {
	f := newReleasesFixture(t, func(a *api) {
		a.releaseAdminLimiter = ratelimit.PerMinute(releaseAdminPerMinute, releaseAdminBurst)
		a.releaseDownloadLimiter = ratelimit.PerMinute(0.01, 2)
	})

	// Admin: 5 a minute per IP, bad tokens included.
	for i := range releaseAdminBurst {
		if rec := f.publish(t, "wrong", version("1.0.0")); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i+1, rec.Code)
		}
	}
	if rec := f.publish(t, testReleaseToken, version("1.0.0")); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("past the limit: status = %d, want 429 with Retry-After", rec.Code)
	}
	if code := f.yank(t, "1.0.0"); code != http.StatusTooManyRequests {
		t.Errorf("yank past the shared admin limit: status = %d, want 429", code)
	}

	// Downloads have their own budget; the public list has none.
	for range 2 {
		f.get(t, "/api/v1/releases/1.0.0/download/linux/amd64", nil)
	}
	if rec := f.get(t, "/api/v1/releases/1.0.0/download/linux/amd64", nil); rec.Code != http.StatusTooManyRequests {
		t.Errorf("download past the limit: status = %d, want 429", rec.Code)
	}
	if rec := f.get(t, "/api/v1/releases", nil); rec.Code != http.StatusOK {
		t.Errorf("list: status = %d, want 200", rec.Code)
	}
}

func TestPrepareReleasesDirClearsStaging(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "releases")
	if err := PrepareReleasesDir(dir); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, releasesTmpDir, "publish-123", "asset-1")
	if err := os.MkdirAll(filepath.Dir(stale), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(dir, "1.0.0", "linux-amd64", "app")
	_ = os.MkdirAll(filepath.Dir(kept), 0o755)
	_ = os.WriteFile(kept, []byte("published"), 0o644)

	if err := PrepareReleasesDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("a stale staged upload survived startup")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error("startup removed a published file")
	}
}
