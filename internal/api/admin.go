package api

import (
	"embed"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/komiljonov/ghostman/internal/db"
)

// The admin dashboard: a static page at /dashboard plus JSON analytics under
// /api/v1/admin. Access is a normal user session whose email is listed in
// ADMIN_EMAILS; anyone else (and everyone, when the list is empty) gets the
// same 404 as an unknown route, so the dashboard's existence does not leak.
// The release routes under /api/v1/admin are separate: they take
// RELEASE_TOKEN, never a session.

// Query bounds for the analytics endpoints.
const (
	adminDefaultDays   = 30
	adminMinDays       = 7
	adminMaxDays       = 365
	adminDefaultMonths = 12
	adminMinMonths     = 3
	adminMaxMonths     = 36

	adminDefaultLimit = 50
	adminMaxLimit     = 200
	adminMaxSearch    = 200
)

// Sort keys for the admin lists. The first entry is the default.
var (
	adminUserSorts    = []string{"last_active", "created", "projects", "requests", "email"}
	adminProjectSorts = []string{"last_active", "created", "requests", "name"}
)

//go:embed dashboard
var dashboardFiles embed.FS

// dashboardAssets maps each servable file to its content type. Nothing else
// in the embedded directory is reachable.
var dashboardAssets = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"app.js":     "text/javascript; charset=utf-8",
	"app.css":    "text/css; charset=utf-8",
}

// dashboardCSP allows only the page's own script and style and same-origin
// API calls: no inline script, no third-party anything.
const dashboardCSP = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// isAdmin reports whether the email is listed in ADMIN_EMAILS. Stored emails
// are lowercase, as are the configured ones.
func (a *api) isAdmin(email string) bool {
	_, ok := a.adminEmails[email]
	return ok
}

// requireAdmin authenticates the session and then admits only admins.
// Everyone else gets the catch-all 404.
func (a *api) requireAdmin(next http.HandlerFunc) http.Handler {
	return a.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok || !a.isAdmin(user.Email) {
			a.handleNotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}))
}

// handleDashboard serves the dashboard's static files. The page itself holds
// no data; it logs in through the normal API and reads /api/v1/admin/*.
func (a *api) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if len(a.adminEmails) == 0 {
		a.handleNotFound(w, r)
		return
	}

	name := r.PathValue("file")
	if name == "" {
		name = "index.html"
	}
	contentType, ok := dashboardAssets[name]
	if !ok {
		a.handleNotFound(w, r)
		return
	}
	body, err := dashboardFiles.ReadFile("dashboard/" + name)
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Security-Policy", dashboardCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// --- stats ------------------------------------------------------------------

type adminStatsResponse struct {
	GeneratedAt time.Time           `json:"generated_at"`
	Timezone    string              `json:"timezone"`
	Totals      adminTotals         `json:"totals"`
	Users       adminUserStats      `json:"users"`
	Projects    adminProjectStats   `json:"projects"`
	Daily       []adminDailyPoint   `json:"daily"`
	Monthly     []adminMonthlyPoint `json:"monthly"`
}

type adminTotals struct {
	Users        int64 `json:"users"`
	Teams        int64 `json:"teams"`
	Projects     int64 `json:"projects"`
	Folders      int64 `json:"folders"`
	Requests     int64 `json:"requests"`
	Environments int64 `json:"environments"`
	Webhooks     int64 `json:"webhooks"`
	Captures     int64 `json:"captures"`
	Examples     int64 `json:"examples"`
	Proxies      int64 `json:"proxies"`
	LiveTunnels  int   `json:"live_tunnels"`
}

// adminUserStats: active = last_active_at within the window; new =
// registered within it; with_requests = owns a project holding a request.
type adminUserStats struct {
	Active1d     int64 `json:"active_1d"`
	Active7d     int64 `json:"active_7d"`
	Active30d    int64 `json:"active_30d"`
	New1d        int64 `json:"new_1d"`
	New7d        int64 `json:"new_7d"`
	New30d       int64 `json:"new_30d"`
	WithRequests int64 `json:"with_requests"`
}

type adminProjectStats struct {
	Active1d  int64 `json:"active_1d"`
	Active7d  int64 `json:"active_7d"`
	Active30d int64 `json:"active_30d"`
	New7d     int64 `json:"new_7d"`
	New30d    int64 `json:"new_30d"`
}

type adminDailyPoint struct {
	Day               string `json:"day"`
	Registrations     int64  `json:"registrations"`
	ActiveUsers       int64  `json:"active_users"`
	WeeklyActiveUsers int64  `json:"weekly_active_users"`
	NewProjects       int64  `json:"new_projects"`
	NewRequests       int64  `json:"new_requests"`
}

type adminMonthlyPoint struct {
	Month         string `json:"month"`
	Registrations int64  `json:"registrations"`
	TotalUsers    int64  `json:"total_users"`
	ActiveUsers   int64  `json:"active_users"`
	NewProjects   int64  `json:"new_projects"`
	TotalProjects int64  `json:"total_projects"`
}

// handleAdminStats returns the overview: totals, active/new counts and the
// daily and monthly series. ?days= (7..365, default 30) and ?months= (3..36,
// default 12) size the series.
func (a *api) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	days, err := intParam(query.Get("days"), "days", adminDefaultDays, adminMinDays, adminMaxDays)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}
	months, err := intParam(query.Get("months"), "months", adminDefaultMonths, adminMinMonths, adminMaxMonths)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return
	}

	loc := a.analyticsLocation()
	now := time.Now()
	local := now.In(loc)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	thisMonth := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, time.UTC)

	totals, err := a.store.AdminTotals(r.Context())
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	daily, err := a.store.AdminDailySeries(r.Context(), db.AdminDailySeriesParams{
		FirstDay: pgDate(today.AddDate(0, 0, -(days - 1))),
		LastDay:  pgDate(today),
		Tz:       a.tz(),
	})
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	monthly, err := a.store.AdminMonthlySeries(r.Context(), db.AdminMonthlySeriesParams{
		FirstMonth: pgDate(thisMonth.AddDate(0, -(months - 1), 0)),
		LastMonth:  pgDate(thisMonth),
		Tz:         a.tz(),
	})
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	resp := adminStatsResponse{
		GeneratedAt: now.UTC(),
		Timezone:    a.tz(),
		Totals: adminTotals{
			Users:        totals.Users,
			Teams:        totals.Teams,
			Projects:     totals.Projects,
			Folders:      totals.Folders,
			Requests:     totals.Requests,
			Environments: totals.Environments,
			Webhooks:     totals.Webhooks,
			Captures:     totals.Captures,
			Examples:     totals.Examples,
			Proxies:      totals.Proxies,
			LiveTunnels:  a.tunnels.count(),
		},
		Users: adminUserStats{
			Active1d:     totals.UsersActive1d,
			Active7d:     totals.UsersActive7d,
			Active30d:    totals.UsersActive30d,
			New1d:        totals.UsersNew1d,
			New7d:        totals.UsersNew7d,
			New30d:       totals.UsersNew30d,
			WithRequests: totals.UsersWithRequests,
		},
		Projects: adminProjectStats{
			Active1d:  totals.ProjectsActive1d,
			Active7d:  totals.ProjectsActive7d,
			Active30d: totals.ProjectsActive30d,
			New7d:     totals.ProjectsNew7d,
			New30d:    totals.ProjectsNew30d,
		},
		Daily:   make([]adminDailyPoint, 0, len(daily)),
		Monthly: make([]adminMonthlyPoint, 0, len(monthly)),
	}
	for _, row := range daily {
		resp.Daily = append(resp.Daily, adminDailyPoint{
			Day:               row.Day.Time.Format(time.DateOnly),
			Registrations:     row.Registrations,
			ActiveUsers:       row.ActiveUsers,
			WeeklyActiveUsers: row.WeeklyActiveUsers,
			NewProjects:       row.NewProjects,
			NewRequests:       row.NewRequests,
		})
	}
	for _, row := range monthly {
		resp.Monthly = append(resp.Monthly, adminMonthlyPoint{
			Month:         row.Month.Time.Format("2006-01"),
			Registrations: row.Registrations,
			TotalUsers:    row.TotalUsers,
			ActiveUsers:   row.ActiveUsers,
			NewProjects:   row.NewProjects,
			TotalProjects: row.TotalProjects,
		})
	}

	a.writeJSON(w, r, http.StatusOK, resp)
}

// --- lists ------------------------------------------------------------------

type adminUser struct {
	ID           uuid.UUID `json:"id"`
	Email        string    `json:"email"`
	Name         string    `json:"name"`
	CreatedAt    time.Time `json:"created_at"`
	LastActiveAt time.Time `json:"last_active_at"`
	Teams        int64     `json:"teams"`
	Projects     int64     `json:"projects"`
	Requests     int64     `json:"requests"`
}

type adminUserList struct {
	Total  int64       `json:"total"`
	Limit  int         `json:"limit"`
	Offset int         `json:"offset"`
	Sort   string      `json:"sort"`
	Users  []adminUser `json:"users"`
}

// handleAdminUsers lists users with counts, never their projects: projects
// = owned, requests = inside owned projects, teams = memberships.
func (a *api) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	page, ok := a.adminPage(w, r, adminUserSorts)
	if !ok {
		return
	}

	total, err := a.store.AdminCountUsers(r.Context(), page.search)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	rows, err := a.store.AdminListUsers(r.Context(), db.AdminListUsersParams{
		Search:    page.search,
		Sort:      page.sort,
		RowLimit:  int32(page.limit),  //nolint:gosec // bounded by adminMaxLimit
		RowOffset: int32(page.offset), //nolint:gosec // bounded by adminPage
	})
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	resp := adminUserList{Total: total, Limit: page.limit, Offset: page.offset, Sort: page.sort, Users: make([]adminUser, 0, len(rows))}
	for _, row := range rows {
		resp.Users = append(resp.Users, adminUser{
			ID:           row.ID,
			Email:        row.Email,
			Name:         row.Name,
			CreatedAt:    row.CreatedAt,
			LastActiveAt: row.LastActiveAt,
			Teams:        row.Teams,
			Projects:     row.Projects,
			Requests:     row.Requests,
		})
	}
	a.writeJSON(w, r, http.StatusOK, resp)
}

type adminProject struct {
	ID           uuid.UUID `json:"id"`
	Name         string    `json:"name"`
	Team         string    `json:"team"`
	OwnerEmail   string    `json:"owner_email"`
	CreatedAt    time.Time `json:"created_at"`
	LastActiveAt time.Time `json:"last_active_at"`
	Members      int64     `json:"members"`
	Folders      int64     `json:"folders"`
	Requests     int64     `json:"requests"`
}

type adminProjectList struct {
	Total    int64          `json:"total"`
	Limit    int            `json:"limit"`
	Offset   int            `json:"offset"`
	Sort     string         `json:"sort"`
	Projects []adminProject `json:"projects"`
}

// handleAdminProjects lists projects with their activity and counts.
func (a *api) handleAdminProjects(w http.ResponseWriter, r *http.Request) {
	page, ok := a.adminPage(w, r, adminProjectSorts)
	if !ok {
		return
	}

	total, err := a.store.AdminCountProjects(r.Context(), page.search)
	if err != nil {
		a.serverError(w, r, err)
		return
	}
	rows, err := a.store.AdminListProjects(r.Context(), db.AdminListProjectsParams{
		Search:    page.search,
		Sort:      page.sort,
		RowLimit:  int32(page.limit),  //nolint:gosec // bounded by adminMaxLimit
		RowOffset: int32(page.offset), //nolint:gosec // bounded by adminPage
	})
	if err != nil {
		a.serverError(w, r, err)
		return
	}

	resp := adminProjectList{Total: total, Limit: page.limit, Offset: page.offset, Sort: page.sort, Projects: make([]adminProject, 0, len(rows))}
	for _, row := range rows {
		resp.Projects = append(resp.Projects, adminProject{
			ID:           row.ID,
			Name:         row.Name,
			Team:         row.TeamName,
			OwnerEmail:   row.OwnerEmail,
			CreatedAt:    row.CreatedAt,
			LastActiveAt: row.LastActiveAt,
			Members:      row.Members,
			Folders:      row.Folders,
			Requests:     row.Requests,
		})
	}
	a.writeJSON(w, r, http.StatusOK, resp)
}

// adminListPage is a validated ?q=&sort=&limit=&offset=.
type adminListPage struct {
	search        string // LIKE-escaped
	sort          string
	limit, offset int
}

func (a *api) adminPage(w http.ResponseWriter, r *http.Request, sorts []string) (adminListPage, bool) {
	query := r.URL.Query()

	limit, err := intParam(query.Get("limit"), "limit", adminDefaultLimit, 1, adminMaxLimit)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return adminListPage{}, false
	}
	offset, err := intParam(query.Get("offset"), "offset", 0, 0, 1_000_000)
	if err != nil {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest, err.Error())
		return adminListPage{}, false
	}

	sort := query.Get("sort")
	if sort == "" {
		sort = sorts[0]
	}
	valid := false
	for _, s := range sorts {
		valid = valid || s == sort
	}
	if !valid {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			"sort must be one of "+strings.Join(sorts, ", "))
		return adminListPage{}, false
	}

	search := strings.TrimSpace(query.Get("q"))
	if len(search) > adminMaxSearch {
		a.writeError(w, r, http.StatusBadRequest, codeBadRequest,
			fmt.Sprintf("q must be at most %d bytes", adminMaxSearch))
		return adminListPage{}, false
	}

	return adminListPage{search: escapeLike(search), sort: sort, limit: limit, offset: offset}, true
}

// escapeLike makes s match literally inside ILIKE '%' || s || '%' (backslash
// is Postgres's default LIKE escape).
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// intParam parses an optional integer query parameter within [lo, hi].
func intParam(raw, name string, def, lo, hi int) (int, error) {
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be an integer from %d to %d", name, lo, hi)
	}
	return n, nil
}

// tz is the analytics time zone name; unset (handler tests) is UTC.
func (a *api) tz() string {
	if a.analyticsTZ == "" {
		return "UTC"
	}
	return a.analyticsTZ
}

func (a *api) analyticsLocation() *time.Location {
	if a.activity != nil {
		return a.activity.loc
	}
	if loc, err := time.LoadLocation(a.tz()); err == nil {
		return loc
	}
	return time.UTC
}

func pgDate(t time.Time) pgtype.Date {
	return pgtype.Date{Time: t, Valid: true}
}
