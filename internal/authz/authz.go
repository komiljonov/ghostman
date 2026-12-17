// Package authz answers "may this user do this?" for team-scoped resources.
// Handlers call these helpers instead of writing permission queries inline, so
// the rules live in exactly one place as more resources are added.
package authz

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/komiljonov/ghostman/internal/db"
)

var (
	// ErrNotMember means the user is not in the team. Callers must answer this
	// with 404, not 403: to a non-member, the team does not exist.
	ErrNotMember = errors.New("authz: user is not a member of the team")

	// ErrNotOwner means the user is in the team but does not own it. This is a
	// 403 — the team's existence is already known to a member.
	ErrNotOwner = errors.New("authz: user is not the owner of the team")

	// ErrNoProjectAccess means the user cannot reach the project, whether
	// because it does not exist, because they are not in its team, or because
	// their access does not extend to it. Callers answer all three with 404:
	// the three cases must not be distinguishable.
	ErrNoProjectAccess = errors.New("authz: user cannot access the project")

	// ErrNotProjectManager means the user can see the project but may not
	// change it. This is a 403 — they already know it exists.
	ErrNotProjectManager = errors.New("authz: user cannot manage the project")

	// ErrNoFolderAccess means the folder does not exist or its project is out
	// of the user's reach. Both are answered with 404 and must look the same.
	ErrNoFolderAccess = errors.New("authz: user cannot access the folder")

	// ErrNoEnvironmentAccess and ErrNoVariableAccess are the same rule for
	// environments and their variables: missing and unreachable look alike.
	ErrNoEnvironmentAccess = errors.New("authz: user cannot access the environment")
	ErrNoVariableAccess    = errors.New("authz: user cannot access the variable")

	// ErrNoRequestAccess is the same rule for requests.
	ErrNoRequestAccess = errors.New("authz: user cannot access the request")

	// ErrNoWebhookAccess is the same rule for webhook endpoints.
	ErrNoWebhookAccess = errors.New("authz: user cannot access the webhook endpoint")

	// ErrNoProxyAccess is the same rule for proxies.
	ErrNoProxyAccess = errors.New("authz: user cannot access the proxy")

	// ErrNoExampleAccess is the same rule for saved response examples, through
	// the request they belong to.
	ErrNoExampleAccess = errors.New("authz: user cannot access the example")
)

// Store is the query subset these checks need.
type Store interface {
	GetTeamByID(ctx context.Context, id uuid.UUID) (db.Team, error)
	GetTeamMember(ctx context.Context, arg db.GetTeamMemberParams) (db.TeamMember, error)
	GetProjectForUser(ctx context.Context, arg db.GetProjectForUserParams) (db.GetProjectForUserRow, error)
	GetFolderByID(ctx context.Context, id uuid.UUID) (db.Folder, error)
	GetEnvironmentByID(ctx context.Context, id uuid.UUID) (db.Environment, error)
	GetVariableByID(ctx context.Context, id uuid.UUID) (db.EnvironmentVariable, error)
	GetRequestByID(ctx context.Context, id uuid.UUID) (db.Request, error)
	GetWebhookEndpointByID(ctx context.Context, id uuid.UUID) (db.WebhookEndpoint, error)
	GetProxyByID(ctx context.Context, id uuid.UUID) (db.Proxy, error)
	GetRequestExampleByID(ctx context.Context, id uuid.UUID) (db.RequestExample, error)
}

// Checker performs permission checks against a Store.
type Checker struct {
	store Store

	// onProjectAccess, when set, is told about every successful project
	// access check. Every project-scoped call passes through
	// RequireProjectAccess, so this is where project activity is observed.
	onProjectAccess func(ctx context.Context, projectID uuid.UUID)
}

// OnProjectAccess registers fn to run after every successful project access
// check, with the project's id. fn must be quick and must not fail the
// request: it runs inline. Call it before the Checker is shared.
func (c *Checker) OnProjectAccess(fn func(ctx context.Context, projectID uuid.UUID)) {
	c.onProjectAccess = fn
}

// New returns a Checker backed by store.
func New(store Store) *Checker {
	return &Checker{store: store}
}

// RequireTeamMember returns the membership row, or ErrNotMember if the user is
// not in the team. A missing team is reported as ErrNotMember too, so callers
// cannot accidentally distinguish "no such team" from "not yours".
func (c *Checker) RequireTeamMember(ctx context.Context, teamID, userID uuid.UUID) (db.TeamMember, error) {
	member, err := c.store.GetTeamMember(ctx, db.GetTeamMemberParams{
		TeamID: teamID,
		UserID: userID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.TeamMember{}, ErrNotMember
		}
		return db.TeamMember{}, fmt.Errorf("looking up team membership: %w", err)
	}

	return member, nil
}

// RequireTeamOwner returns the team when userID owns it. Non-members get
// ErrNotMember and members who are not the owner get ErrNotOwner, so the caller
// can answer 404 and 403 respectively.
func (c *Checker) RequireTeamOwner(ctx context.Context, teamID, userID uuid.UUID) (db.Team, error) {
	// Membership first: an outsider must not learn whether the team exists.
	if _, err := c.RequireTeamMember(ctx, teamID, userID); err != nil {
		return db.Team{}, err
	}

	team, err := c.store.GetTeamByID(ctx, teamID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// A membership row without its team should be impossible: the
			// foreign key cascades. Treat it as "not yours" rather than 500.
			return db.Team{}, ErrNotMember
		}
		return db.Team{}, fmt.Errorf("looking up team: %w", err)
	}

	if team.OwnerID != userID {
		return db.Team{}, ErrNotOwner
	}

	return team, nil
}

// ProjectAccess is the outcome of a successful project access check: the
// project itself, plus whether this user may modify it.
type ProjectAccess struct {
	Project db.Project

	// CanManage is true for the team's owner and the project's owner.
	CanManage bool
}

// RequireProjectAccess returns the project when the user may see it. The whole
// rule lives in one query: team membership, plus one of all_projects, team
// ownership, project ownership or an explicit grant.
//
// A project that does not exist and one the user simply cannot reach both come
// back as ErrNoProjectAccess, so no caller can tell them apart.
func (c *Checker) RequireProjectAccess(ctx context.Context, projectID, userID uuid.UUID) (ProjectAccess, error) {
	row, err := c.store.GetProjectForUser(ctx, db.GetProjectForUserParams{
		ProjectID: projectID,
		UserID:    userID,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ProjectAccess{}, ErrNoProjectAccess
		}
		return ProjectAccess{}, fmt.Errorf("looking up project access: %w", err)
	}

	if c.onProjectAccess != nil {
		c.onProjectAccess(ctx, projectID)
	}

	return ProjectAccess{
		Project:   row.Project,
		CanManage: row.TeamOwnerID == userID || row.Project.OwnerID == userID,
	}, nil
}

// RequireProjectManage returns the project when the user may modify it: the
// team's owner or the project's owner. Someone with access but no management
// right gets ErrNotProjectManager (403), while someone without access at all
// gets ErrNoProjectAccess (404).
func (c *Checker) RequireProjectManage(ctx context.Context, projectID, userID uuid.UUID) (db.Project, error) {
	access, err := c.RequireProjectAccess(ctx, projectID, userID)
	if err != nil {
		return db.Project{}, err
	}

	if !access.CanManage {
		return db.Project{}, ErrNotProjectManager
	}

	return access.Project, nil
}

// RequireFolderAccess returns the folder when the user may reach its project.
// Anyone with project access may work with its folders; there is no separate
// management right.
//
// A missing folder and one in an unreachable project both come back as
// ErrNoFolderAccess. Reporting the latter as ErrNoProjectAccess instead would
// tell the caller that the folder id exists.
func (c *Checker) RequireFolderAccess(ctx context.Context, folderID, userID uuid.UUID) (db.Folder, error) {
	folder, err := c.store.GetFolderByID(ctx, folderID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Folder{}, ErrNoFolderAccess
		}
		return db.Folder{}, fmt.Errorf("looking up folder: %w", err)
	}

	if _, err := c.RequireProjectAccess(ctx, folder.ProjectID, userID); err != nil {
		if errors.Is(err, ErrNoProjectAccess) {
			return db.Folder{}, ErrNoFolderAccess
		}
		return db.Folder{}, err
	}

	return folder, nil
}

// RequireEnvironmentAccess returns the environment when the user may reach its
// project. Like folders, environments are working material: project access is
// enough to change them.
//
// A missing environment and one in an unreachable project both come back as
// ErrNoEnvironmentAccess, so the environment id is not observable.
func (c *Checker) RequireEnvironmentAccess(ctx context.Context, environmentID, userID uuid.UUID) (db.Environment, error) {
	environment, err := c.store.GetEnvironmentByID(ctx, environmentID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Environment{}, ErrNoEnvironmentAccess
		}
		return db.Environment{}, fmt.Errorf("looking up environment: %w", err)
	}

	if _, err := c.RequireProjectAccess(ctx, environment.ProjectID, userID); err != nil {
		if errors.Is(err, ErrNoProjectAccess) {
			return db.Environment{}, ErrNoEnvironmentAccess
		}
		return db.Environment{}, err
	}

	return environment, nil
}

// RequireVariableAccess returns the variable when the user may reach the
// project its environment belongs to. A missing variable and an unreachable
// one both come back as ErrNoVariableAccess.
func (c *Checker) RequireVariableAccess(ctx context.Context, variableID, userID uuid.UUID) (db.EnvironmentVariable, error) {
	variable, err := c.store.GetVariableByID(ctx, variableID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.EnvironmentVariable{}, ErrNoVariableAccess
		}
		return db.EnvironmentVariable{}, fmt.Errorf("looking up variable: %w", err)
	}

	if _, err := c.RequireEnvironmentAccess(ctx, variable.EnvironmentID, userID); err != nil {
		if errors.Is(err, ErrNoEnvironmentAccess) {
			return db.EnvironmentVariable{}, ErrNoVariableAccess
		}
		return db.EnvironmentVariable{}, err
	}

	return variable, nil
}

// RequireRequestAccess returns the request when the user may reach its
// project. Requests are working material like folders: project access is
// enough to change them.
//
// A missing request and one in an unreachable project both come back as
// ErrNoRequestAccess, so the request id is not observable.
func (c *Checker) RequireRequestAccess(ctx context.Context, requestID, userID uuid.UUID) (db.Request, error) {
	request, err := c.store.GetRequestByID(ctx, requestID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Request{}, ErrNoRequestAccess
		}
		return db.Request{}, fmt.Errorf("looking up request: %w", err)
	}

	if _, err := c.RequireProjectAccess(ctx, request.ProjectID, userID); err != nil {
		if errors.Is(err, ErrNoProjectAccess) {
			return db.Request{}, ErrNoRequestAccess
		}
		return db.Request{}, err
	}

	return request, nil
}

// RequireWebhookAccess returns the webhook endpoint when the user may reach
// its project. Like folders, endpoints are working material: project access is
// enough to manage them and read their captures.
//
// A missing endpoint and one in an unreachable project both come back as
// ErrNoWebhookAccess, so the endpoint id is not observable.
func (c *Checker) RequireWebhookAccess(ctx context.Context, endpointID, userID uuid.UUID) (db.WebhookEndpoint, error) {
	endpoint, err := c.store.GetWebhookEndpointByID(ctx, endpointID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.WebhookEndpoint{}, ErrNoWebhookAccess
		}
		return db.WebhookEndpoint{}, fmt.Errorf("looking up webhook endpoint: %w", err)
	}

	if _, err := c.RequireProjectAccess(ctx, endpoint.ProjectID, userID); err != nil {
		if errors.Is(err, ErrNoProjectAccess) {
			return db.WebhookEndpoint{}, ErrNoWebhookAccess
		}
		return db.WebhookEndpoint{}, err
	}

	return endpoint, nil
}

// RequireProxyAccess returns the proxy when the user may reach its project.
// Like environments, proxies are working material: project access is enough
// to change them.
//
// A missing proxy and one in an unreachable project both come back as
// ErrNoProxyAccess, so the proxy id is not observable.
func (c *Checker) RequireProxyAccess(ctx context.Context, proxyID, userID uuid.UUID) (db.Proxy, error) {
	proxy, err := c.store.GetProxyByID(ctx, proxyID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Proxy{}, ErrNoProxyAccess
		}
		return db.Proxy{}, fmt.Errorf("looking up proxy: %w", err)
	}

	if _, err := c.RequireProjectAccess(ctx, proxy.ProjectID, userID); err != nil {
		if errors.Is(err, ErrNoProjectAccess) {
			return db.Proxy{}, ErrNoProxyAccess
		}
		return db.Proxy{}, err
	}

	return proxy, nil
}

// RequireExampleAccess returns the saved response example when the user may
// reach its request, and so the request's project.
//
// A missing example and one under an unreachable request both come back as
// ErrNoExampleAccess, so the example id is not observable.
func (c *Checker) RequireExampleAccess(ctx context.Context, exampleID, userID uuid.UUID) (db.RequestExample, error) {
	example, err := c.store.GetRequestExampleByID(ctx, exampleID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.RequestExample{}, ErrNoExampleAccess
		}
		return db.RequestExample{}, fmt.Errorf("looking up example: %w", err)
	}

	if _, err := c.RequireRequestAccess(ctx, example.RequestID, userID); err != nil {
		if errors.Is(err, ErrNoRequestAccess) {
			return db.RequestExample{}, ErrNoExampleAccess
		}
		return db.RequestExample{}, err
	}

	return example, nil
}
