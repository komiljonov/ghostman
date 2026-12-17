package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/komiljonov/ghostman/internal/authz"
	"github.com/komiljonov/ghostman/internal/db"
	"github.com/komiljonov/ghostman/internal/testdb"
)

const (
	adminTestEmail = "boss@example.com"
	adminTestTZ    = "Asia/Tashkent"
)

// newAdminFixture is a database-backed API with one admin email configured
// and activity tracking on, wired the way NewServer wires it.
func newAdminFixture(t *testing.T, adminEmails ...string) (teamsFixture, *activityTracker) {
	t.Helper()

	pool := testdb.New(t, "api")
	store := db.NewStore(pool)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	tracker, err := newActivityTracker(store, logger, adminTestTZ)
	if err != nil {
		t.Fatal(err)
	}

	a := &api{
		logger:      logger,
		pool:        pool,
		store:       store,
		authz:       authz.New(store),
		adminEmails: map[string]struct{}{},
		analyticsTZ: adminTestTZ,
		activity:    tracker,
	}
	for _, email := range adminEmails {
		a.adminEmails[email] = struct{}{}
	}
	a.authz.OnProjectAccess(tracker.touchProject)

	return teamsFixture{handler: a.routes(), store: store, pool: pool}, tracker
}

func (f teamsFixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}

func (f teamsFixture) queryTime(t *testing.T, sql string, args ...any) time.Time {
	t.Helper()
	var at time.Time
	if err := f.pool.QueryRow(t.Context(), sql, args...).Scan(&at); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return at
}

func decodeInto[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decoding %s: %v", body, err)
	}
	return v
}

func TestAdminAccess(t *testing.T) {
	f, _ := newAdminFixture(t, adminTestEmail)
	// Registration lowercases the email, so a mixed-case signup is still the
	// configured admin.
	admin := f.newUser(t, "Boss@Example.com")
	member := f.newUser(t, "member@example.com")

	for _, path := range []string{"/api/v1/admin/stats", "/api/v1/admin/users", "/api/v1/admin/projects"} {
		if rec := do(t, f.handler, http.MethodGet, path, "", ""); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without a session: status = %d, want 401", path, rec.Code)
		}

		rec := do(t, f.handler, http.MethodGet, path, "", member.Token)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s as a non-admin: status = %d, want 404", path, rec.Code)
		} else if msg := decodeEnvelope(t, rec).Error.Message; msg != "the requested resource was not found" {
			t.Errorf("%s as a non-admin: message = %q, want the catch-all 404", path, msg)
		}

		rec = do(t, f.handler, http.MethodGet, path, "", admin.Token)
		if rec.Code != http.StatusOK {
			t.Errorf("%s as the admin: status = %d, want 200 (body: %s)", path, rec.Code, rec.Body)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", path, got)
		}
	}
}

func TestAdminOffWithoutAdminEmails(t *testing.T) {
	f, _ := newAdminFixture(t)
	user := f.newUser(t, adminTestEmail)

	if rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/stats", "", user.Token); rec.Code != http.StatusNotFound {
		t.Errorf("stats with no admins configured: status = %d, want 404", rec.Code)
	}
	for _, path := range []string{"/dashboard", "/dashboard/", "/dashboard/app.js"} {
		if rec := do(t, f.handler, http.MethodGet, path, "", ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s with no admins configured: status = %d, want 404", path, rec.Code)
		}
	}
}

func TestDashboardAssets(t *testing.T) {
	f, _ := newAdminFixture(t, adminTestEmail)

	for path, wantType := range map[string]string{
		"/dashboard":         "text/html",
		"/dashboard/":        "text/html",
		"/dashboard/app.js":  "text/javascript",
		"/dashboard/app.css": "text/css",
	} {
		rec := do(t, f.handler, http.MethodGet, path, "", "")
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", path, rec.Code)
			continue
		}
		if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, wantType) {
			t.Errorf("%s: Content-Type = %q, want %s", path, got, wantType)
		}
		if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "script-src 'self'") || strings.Contains(got, "unsafe") {
			t.Errorf("%s: CSP = %q", path, got)
		}
		if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing framing/sniffing headers", path)
		}
	}

	for _, path := range []string{"/dashboard/index.htm", "/dashboard/admin.go", "/dashboard/x/app.js"} {
		if rec := do(t, f.handler, http.MethodGet, path, "", ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}

	// The page loads nothing from elsewhere, and its script never parses
	// server data as HTML (names and emails are user-supplied).
	for name := range dashboardAssets {
		body, err := dashboardFiles.ReadFile("dashboard/" + name)
		if err != nil {
			t.Fatal(err)
		}
		// The SVG namespace is an identifier, not something fetched.
		text := strings.ReplaceAll(string(body), "http://www.w3.org/2000/svg", "")
		if strings.Contains(text, "http://") || strings.Contains(text, "https://") {
			t.Errorf("%s references an absolute URL", name)
		}
		if strings.Contains(string(body), "innerHTML") || strings.Contains(string(body), "insertAdjacentHTML") {
			t.Errorf("%s writes HTML from strings", name)
		}
	}
}

func TestUserActivityTracking(t *testing.T) {
	f, tracker := newAdminFixture(t, adminTestEmail)
	user := f.newUser(t, "active@example.com")
	userID := user.User.ID

	lastActive := func() time.Time {
		return f.queryTime(t, `SELECT last_active_at FROM users WHERE id = $1`, userID)
	}
	backdate := func() {
		f.exec(t, `UPDATE users SET last_active_at = now() - interval '10 days' WHERE id = $1`, userID)
	}

	backdate()
	if rec := do(t, f.handler, http.MethodGet, "/api/v1/me", "", user.Token); rec.Code != http.StatusOK {
		t.Fatalf("GET /me: status = %d", rec.Code)
	}
	if since := time.Since(lastActive()); since > time.Minute {
		t.Errorf("after an authenticated call, last_active_at is %v old", since)
	}

	var recorded bool
	if err := f.pool.QueryRow(t.Context(), `
		SELECT EXISTS (
			SELECT 1 FROM user_activity_days
			WHERE user_id = $1 AND day = (now() AT TIME ZONE $2)::date
		)`, userID, adminTestTZ).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if !recorded {
		t.Error("today (in the analytics zone) is missing from user_activity_days")
	}

	// Within the interval the next call writes nothing.
	backdate()
	do(t, f.handler, http.MethodGet, "/api/v1/me", "", user.Token)
	if since := time.Since(lastActive()); since < 24*time.Hour {
		t.Errorf("a call within the throttle interval wrote last_active_at")
	}

	// Once the interval has passed it writes again.
	tracker.now = func() time.Time { return time.Now().Add(activityInterval + time.Second) }
	do(t, f.handler, http.MethodGet, "/api/v1/me", "", user.Token)
	if since := time.Since(lastActive()); since > time.Minute {
		t.Errorf("after the interval, last_active_at was not refreshed (%v old)", since)
	}

	// A failed authentication is not activity.
	other := f.newUser(t, "idle@example.com")
	f.exec(t, `UPDATE users SET last_active_at = now() - interval '10 days' WHERE id = $1`, other.User.ID)
	do(t, f.handler, http.MethodGet, "/api/v1/me", "", other.Token+"x")
	if since := time.Since(f.queryTime(t, `SELECT last_active_at FROM users WHERE id = $1`, other.User.ID)); since < 24*time.Hour {
		t.Error("a call with a bad token touched the user")
	}
}

func TestProjectActivityTracking(t *testing.T) {
	f, tracker := newAdminFixture(t, adminTestEmail)
	owner := f.newUser(t, "owner@example.com")
	outsider := f.newUser(t, "outsider@example.com")
	team := f.createTeam(t, owner.Token, "T")
	used := f.createProject(t, owner.Token, team.ID, "Used")
	untouched := f.createProject(t, owner.Token, team.ID, "Untouched")

	lastActive := func(id string) time.Time {
		return f.queryTime(t, `SELECT last_active_at FROM projects WHERE id = $1`, id)
	}
	f.exec(t, `UPDATE projects SET last_active_at = now() - interval '10 days'`)

	// A read inside the project counts.
	if rec := do(t, f.handler, http.MethodGet, "/api/v1/projects/"+used.ID+"/folders", "", owner.Token); rec.Code != http.StatusOK {
		t.Fatalf("listing folders: status = %d", rec.Code)
	}
	if since := time.Since(lastActive(used.ID)); since > time.Minute {
		t.Errorf("project read: last_active_at is %v old", since)
	}

	// A denied attempt does not.
	if rec := do(t, f.handler, http.MethodGet, "/api/v1/projects/"+untouched.ID+"/folders", "", outsider.Token); rec.Code != http.StatusNotFound {
		t.Fatalf("outsider: status = %d, want 404", rec.Code)
	}
	if since := time.Since(lastActive(untouched.ID)); since < 24*time.Hour {
		t.Error("a denied access touched the project")
	}

	// Access through a child resource (a request) counts for its project.
	request := f.createRequest(t, owner.Token, untouched.ID, map[string]any{"name": "R"})
	f.exec(t, `UPDATE projects SET last_active_at = now() - interval '10 days' WHERE id = $1`, untouched.ID)
	// The create above already marked the project; step past the interval.
	tracker.now = func() time.Time { return time.Now().Add(activityInterval + time.Second) }
	if rec := do(t, f.handler, http.MethodGet, "/api/v1/requests/"+request.ID, "", owner.Token); rec.Code != http.StatusOK {
		t.Fatalf("GET request: status = %d", rec.Code)
	}
	if since := time.Since(lastActive(untouched.ID)); since > time.Minute {
		t.Errorf("request read: project last_active_at is %v old", since)
	}
}

func TestThrottle(t *testing.T) {
	loc, err := time.LoadLocation(adminTestTZ)
	if err != nil {
		t.Fatal(err)
	}
	th := newThrottle()
	id := uuid.New()

	// 23:58 in Tashkent; the next day starts two minutes later.
	start := time.Date(2026, 12, 17, 23, 58, 0, 0, loc)
	if !th.due(id, start, loc) {
		t.Fatal("first sighting is not due")
	}
	if th.due(id, start.Add(time.Minute), loc) {
		t.Error("due again within the interval on the same day")
	}
	if !th.due(id, start.Add(3*time.Minute), loc) {
		t.Error("not due on a new day, though the interval has not passed")
	}
	if th.due(id, start.Add(4*time.Minute), loc) {
		t.Error("due again right after the day change")
	}
	if !th.due(id, start.Add(3*time.Minute+activityInterval), loc) {
		t.Error("not due after the interval")
	}

	th.forget(id)
	if !th.due(id, start.Add(3*time.Minute+activityInterval+time.Second), loc) {
		t.Error("not due after forget")
	}

	// A full map drops stale entries.
	stale := start.Add(-time.Hour)
	for range activitySweepAt {
		th.last[uuid.New()] = stale
	}
	th.due(uuid.New(), start, loc)
	if len(th.last) > 3 {
		t.Errorf("after the sweep %d entries remain, want only recent ones", len(th.last))
	}
}

// adminStats is the decoded GET /admin/stats body.
type adminStats = adminStatsResponse

func TestAdminStats(t *testing.T) {
	f, _ := newAdminFixture(t, adminTestEmail)
	admin := f.newUser(t, adminTestEmail)

	loc, err := time.LoadLocation(adminTestTZ)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()

	// Backdated users: created and last active N days ago, with activity
	// days recorded in the analytics zone.
	type seeded struct {
		email               string
		createdAgo, seenAgo time.Duration
	}
	seeds := []seeded{
		{"old@example.com", 40 * 24 * time.Hour, 40 * 24 * time.Hour},
		{"recent1@example.com", 3 * 24 * time.Hour, 3 * 24 * time.Hour},
		{"recent2@example.com", 3 * 24 * time.Hour, 2 * time.Hour},
	}
	for _, s := range seeds {
		f.exec(t, `
			INSERT INTO users (email, password_hash, created_at, last_active_at)
			VALUES ($1, 'x', now() - make_interval(secs => $2), now() - make_interval(secs => $3))`,
			s.email, s.createdAgo.Seconds(), s.seenAgo.Seconds())
		f.exec(t, `
			INSERT INTO user_activity_days (user_id, day)
			SELECT id, ((now() - make_interval(secs => $2)) AT TIME ZONE $3)::date FROM users WHERE email = $1`,
			s.email, s.seenAgo.Seconds(), adminTestTZ)
	}

	team := f.createTeam(t, admin.Token, "Ghostman")
	project := f.createProject(t, admin.Token, team.ID, "API")
	f.createRequest(t, admin.Token, project.ID, map[string]any{"name": "one"})
	f.createRequest(t, admin.Token, project.ID, map[string]any{"name": "two"})
	f.createProject(t, admin.Token, team.ID, "Empty")

	rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/stats?days=30&months=12", "", admin.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("stats: status = %d (body: %s)", rec.Code, rec.Body)
	}
	stats := decodeInto[adminStats](t, rec.Body.Bytes())

	if stats.Timezone != adminTestTZ {
		t.Errorf("timezone = %q", stats.Timezone)
	}
	tt := stats.Totals
	if tt.Users != 4 || tt.Teams != 1 || tt.Projects != 2 || tt.Requests != 2 || tt.LiveTunnels != 0 {
		t.Errorf("totals = %+v", tt)
	}
	// The admin (registered and active just now) plus recent2 are active today.
	want := adminUserStats{Active1d: 2, Active7d: 3, Active30d: 3, New1d: 1, New7d: 3, New30d: 3, WithRequests: 1}
	if stats.Users != want {
		t.Errorf("users = %+v, want %+v", stats.Users, want)
	}
	if stats.Projects.Active1d != 2 || stats.Projects.New7d != 2 || stats.Projects.New30d != 2 {
		t.Errorf("projects = %+v", stats.Projects)
	}

	// Daily: 30 points ending today in the analytics zone.
	localDay := func(ago time.Duration) string { return now.Add(-ago).In(loc).Format(time.DateOnly) }
	if len(stats.Daily) != 30 || stats.Daily[29].Day != localDay(0) {
		t.Fatalf("daily has %d points ending %q, want 30 ending %q", len(stats.Daily), stats.Daily[len(stats.Daily)-1].Day, localDay(0))
	}
	byDay := map[string]adminDailyPoint{}
	for _, p := range stats.Daily {
		byDay[p.Day] = p
	}
	today, threeAgo := byDay[localDay(0)], byDay[localDay(72*time.Hour)]
	if today.Registrations != 1 || threeAgo.Registrations != 2 {
		t.Errorf("registrations: today %d, 3 days ago %d; want 1 and 2", today.Registrations, threeAgo.Registrations)
	}
	// Today: the admin (touched by these calls) and recent2.
	if today.ActiveUsers != 2 || threeAgo.ActiveUsers != 1 {
		t.Errorf("active: today %d, 3 days ago %d; want 2 and 1", today.ActiveUsers, threeAgo.ActiveUsers)
	}
	if today.WeeklyActiveUsers != 3 {
		t.Errorf("weekly active today = %d, want 3 (recent1 three days ago counts)", today.WeeklyActiveUsers)
	}
	if today.NewProjects != 2 || today.NewRequests != 2 {
		t.Errorf("today: new projects %d, new requests %d; want 2 and 2", today.NewProjects, today.NewRequests)
	}
	var registrations int64
	for _, p := range stats.Daily {
		registrations += p.Registrations
	}
	if registrations != 3 {
		t.Errorf("registrations over 30 days = %d, want 3 (the 40-day-old user is outside)", registrations)
	}

	// Monthly: 12 months ending this one; computed independently here.
	if len(stats.Monthly) != 12 || stats.Monthly[11].Month != now.In(loc).Format("2006-01") {
		t.Fatalf("monthly has %d points ending %q", len(stats.Monthly), stats.Monthly[len(stats.Monthly)-1].Month)
	}
	wantReg := map[string]int64{}
	wantActive := map[string]map[string]bool{}
	month := func(ago time.Duration) string { return now.Add(-ago).In(loc).Format("2006-01") }
	addActive := func(m, who string) {
		if wantActive[m] == nil {
			wantActive[m] = map[string]bool{}
		}
		wantActive[m][who] = true
	}
	wantReg[month(0)]++
	addActive(month(0), adminTestEmail)
	for _, s := range seeds {
		wantReg[month(s.createdAgo)]++
		addActive(month(s.seenAgo), s.email)
	}
	var running int64
	for _, p := range stats.Monthly {
		running += wantReg[p.Month]
		if p.Registrations != wantReg[p.Month] || p.TotalUsers != running || p.ActiveUsers != int64(len(wantActive[p.Month])) {
			t.Errorf("month %s = %+v, want registrations %d, total %d, active %d",
				p.Month, p, wantReg[p.Month], running, len(wantActive[p.Month]))
		}
	}
	if last := stats.Monthly[11]; last.TotalProjects != 2 {
		t.Errorf("total projects this month = %d, want 2", last.TotalProjects)
	}

	if rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/stats?days=7&months=3", "", admin.Token); rec.Code != http.StatusOK {
		t.Errorf("smallest range: status = %d", rec.Code)
	} else if s := decodeInto[adminStats](t, rec.Body.Bytes()); len(s.Daily) != 7 || len(s.Monthly) != 3 {
		t.Errorf("smallest range: %d days, %d months", len(s.Daily), len(s.Monthly))
	}
	for _, q := range []string{"days=6", "days=366", "days=abc", "months=2", "months=37", "days=1.5"} {
		if rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/stats?"+q, "", admin.Token); rec.Code != http.StatusBadRequest {
			t.Errorf("?%s: status = %d, want 400", q, rec.Code)
		}
	}
}

func TestAdminUserList(t *testing.T) {
	f, _ := newAdminFixture(t, adminTestEmail)
	admin := f.newUser(t, adminTestEmail)
	member := f.newUser(t, "member@example.com")
	f.newUser(t, "zed_100%@example.com")

	team := f.createTeam(t, admin.Token, "Ghostman")
	f.addMember(t, uuid.MustParse(team.ID), uuid.MustParse(member.User.ID))
	main := f.createProject(t, admin.Token, team.ID, "API")
	for _, name := range []string{"a", "b", "c"} {
		f.createRequest(t, admin.Token, main.ID, map[string]any{"name": name})
	}
	f.createProject(t, admin.Token, team.ID, "Empty")

	own := f.createTeam(t, member.Token, "Side")
	side := f.createProject(t, member.Token, own.ID, "Side")
	f.createRequest(t, member.Token, side.ID, map[string]any{"name": "x"})

	list := func(t *testing.T, query string) adminUserList {
		t.Helper()
		rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/users?"+query, "", admin.Token)
		if rec.Code != http.StatusOK {
			t.Fatalf("?%s: status = %d (body: %s)", query, rec.Code, rec.Body)
		}
		// Counts only: no nested project list in any entry.
		var raw struct {
			Users []map[string]json.RawMessage `json:"users"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &raw)
		for _, u := range raw.Users {
			if p := strings.TrimSpace(string(u["projects"])); strings.HasPrefix(p, "[") || strings.HasPrefix(p, "{") {
				t.Errorf("a user entry carries a project list: %s", p)
			}
		}
		return decodeInto[adminUserList](t, rec.Body.Bytes())
	}

	byRequests := list(t, "sort=requests")
	if byRequests.Total != 3 || len(byRequests.Users) != 3 || byRequests.Sort != "requests" {
		t.Fatalf("list = %+v", byRequests)
	}
	first, second := byRequests.Users[0], byRequests.Users[1]
	if first.Email != adminTestEmail || first.Teams != 1 || first.Projects != 2 || first.Requests != 3 {
		t.Errorf("admin row = %+v, want teams 1, projects 2, requests 3", first)
	}
	if second.Email != "member@example.com" || second.Teams != 2 || second.Projects != 1 || second.Requests != 1 {
		t.Errorf("member row = %+v, want teams 2, projects 1, requests 1", second)
	}

	if got := list(t, "sort=email"); got.Users[0].Email != adminTestEmail || got.Users[2].Email != "zed_100%@example.com" {
		t.Errorf("email sort: %s, …, %s", got.Users[0].Email, got.Users[2].Email)
	}
	if got := list(t, "q=MEMBER"); got.Total != 1 || got.Users[0].Email != "member@example.com" {
		t.Errorf("search is case-insensitive: %+v", got)
	}
	// Wildcards match literally.
	if got := list(t, "q=%25"); got.Total != 1 || got.Users[0].Email != "zed_100%@example.com" {
		t.Errorf("q=%%: %+v", got)
	}
	if got := list(t, "q=r_"); got.Total != 0 {
		t.Errorf("q=r_ matched %d users; _ must not be a wildcard", got.Total)
	}

	page := list(t, "sort=email&limit=1&offset=1")
	if page.Total != 3 || len(page.Users) != 1 || page.Users[0].Email != "member@example.com" || page.Limit != 1 || page.Offset != 1 {
		t.Errorf("page = %+v", page)
	}
	if past := list(t, "offset=50"); past.Total != 3 || len(past.Users) != 0 {
		t.Errorf("past the end: %+v", past)
	}

	for _, q := range []string{"sort=projects_desc", "limit=0", "limit=201", "offset=-1", "q=" + strings.Repeat("a", 201)} {
		if rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/users?"+q, "", admin.Token); rec.Code != http.StatusBadRequest {
			t.Errorf("?%.30s: status = %d, want 400", q, rec.Code)
		}
	}
}

func TestAdminProjectList(t *testing.T) {
	f, _ := newAdminFixture(t, adminTestEmail)
	admin := f.newUser(t, adminTestEmail)
	member := f.newUser(t, "member@example.com")

	team := f.createTeam(t, admin.Token, "Ghostman")
	f.addMember(t, uuid.MustParse(team.ID), uuid.MustParse(member.User.ID))
	main := f.createProject(t, admin.Token, team.ID, "API")
	f.createFolder(t, admin.Token, main.ID, "Auth", nil)
	for _, name := range []string{"a", "b"} {
		f.createRequest(t, admin.Token, main.ID, map[string]any{"name": name})
	}
	f.createProject(t, member.Token, team.ID, "billing")

	rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/projects?sort=requests", "", admin.Token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body: %s)", rec.Code, rec.Body)
	}
	got := decodeInto[adminProjectList](t, rec.Body.Bytes())
	if got.Total != 2 || len(got.Projects) != 2 {
		t.Fatalf("list = %+v", got)
	}
	top := got.Projects[0]
	if top.Name != "API" || top.Team != "Ghostman" || top.OwnerEmail != adminTestEmail ||
		top.Members != 2 || top.Folders != 1 || top.Requests != 2 {
		t.Errorf("top project = %+v", top)
	}

	rec = do(t, f.handler, http.MethodGet, "/api/v1/admin/projects?q=member@", "", admin.Token)
	if bySearch := decodeInto[adminProjectList](t, rec.Body.Bytes()); bySearch.Total != 1 || bySearch.Projects[0].Name != "billing" {
		t.Errorf("search by owner email = %+v", bySearch)
	}
	rec = do(t, f.handler, http.MethodGet, "/api/v1/admin/projects?sort=name", "", admin.Token)
	if byName := decodeInto[adminProjectList](t, rec.Body.Bytes()); byName.Projects[0].Name != "API" || byName.Projects[1].Name != "billing" {
		t.Errorf("name sort is case-insensitive: %s, %s", byName.Projects[0].Name, byName.Projects[1].Name)
	}
	if rec := do(t, f.handler, http.MethodGet, "/api/v1/admin/projects?sort=email", "", admin.Token); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown project sort: status = %d, want 400", rec.Code)
	}
}
