package api

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/komiljonov/ghostman/internal/db"
)

// errStubbed is returned by every method of unimplementedTeamStore. A test that
// trips one of these is using the wrong fixture, not exercising a real path.
var errStubbed = errors.New("this store method is stubbed out; use the database-backed tests instead")

// unimplementedTeamStore fills in the non-auth half of Store for tests that
// only exercise auth. Team and invitation behaviour is covered by the
// database-backed tests, where transactions, cascades and partial unique
// indexes are real.
type unimplementedTeamStore struct{}

func (unimplementedTeamStore) CreateTeamWithOwner(_ context.Context, _ string, _ uuid.UUID) (db.Team, error) {
	return db.Team{}, errStubbed
}

func (unimplementedTeamStore) GetTeamByID(_ context.Context, _ uuid.UUID) (db.Team, error) {
	return db.Team{}, errStubbed
}

func (unimplementedTeamStore) UpdateTeamName(_ context.Context, _ db.UpdateTeamNameParams) (db.Team, error) {
	return db.Team{}, errStubbed
}

func (unimplementedTeamStore) DeleteTeam(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) GetTeamMember(_ context.Context, _ db.GetTeamMemberParams) (db.TeamMember, error) {
	return db.TeamMember{}, errStubbed
}

func (unimplementedTeamStore) ListTeamsForUser(_ context.Context, _ uuid.UUID) ([]db.ListTeamsForUserRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ListTeamMembers(_ context.Context, _ uuid.UUID) ([]db.ListTeamMembersRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) RemoveTeamMember(_ context.Context, _, _ uuid.UUID) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) CreateInvitation(_ context.Context, _ db.CreateInvitationParams) (db.TeamInvitation, error) {
	return db.TeamInvitation{}, errStubbed
}

func (unimplementedTeamStore) GetInvitationByID(_ context.Context, _ uuid.UUID) (db.TeamInvitation, error) {
	return db.TeamInvitation{}, errStubbed
}

func (unimplementedTeamStore) ListPendingInvitationsForEmail(_ context.Context, _ string) ([]db.ListPendingInvitationsForEmailRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ListPendingInvitationsForTeam(_ context.Context, _ uuid.UUID) ([]db.ListPendingInvitationsForTeamRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) UpdateInvitationStatus(_ context.Context, _ db.UpdateInvitationStatusParams) (db.TeamInvitation, error) {
	return db.TeamInvitation{}, errStubbed
}

func (unimplementedTeamStore) DeleteInvitation(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) IsEmailTeamMember(_ context.Context, _ db.IsEmailTeamMemberParams) (bool, error) {
	return false, errStubbed
}

func (unimplementedTeamStore) AcceptInvitation(_ context.Context, _, _ uuid.UUID) (db.TeamInvitation, error) {
	return db.TeamInvitation{}, errStubbed
}

func (unimplementedTeamStore) CreateProject(_ context.Context, _ db.CreateProjectParams) (db.Project, error) {
	return db.Project{}, errStubbed
}

func (unimplementedTeamStore) GetProjectForUser(_ context.Context, _ db.GetProjectForUserParams) (db.GetProjectForUserRow, error) {
	return db.GetProjectForUserRow{}, errStubbed
}

func (unimplementedTeamStore) UpdateProjectName(_ context.Context, _ db.UpdateProjectNameParams) (db.Project, error) {
	return db.Project{}, errStubbed
}

func (unimplementedTeamStore) DeleteProject(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) ListAccessibleProjects(_ context.Context, _ db.ListAccessibleProjectsParams) ([]db.ListAccessibleProjectsRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ListTeamProjectIDs(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) BulkUpdateProjectOrder(_ context.Context, _ db.BulkUpdateProjectOrderParams) error {
	return errStubbed
}

func (unimplementedTeamStore) CountProjectsInTeam(_ context.Context, _ db.CountProjectsInTeamParams) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) CountTeamMembersInList(_ context.Context, _ db.CountTeamMembersInListParams) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) ListProjectAccessUsers(_ context.Context, _ uuid.UUID) ([]db.ListProjectAccessUsersRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ListUserAccessibleProjectIDs(_ context.Context, _ db.ListUserAccessibleProjectIDsParams) ([]uuid.UUID, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ReplaceProjectAccess(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) SetMemberProjectAccess(_ context.Context, _, _ uuid.UUID, _ bool, _ []uuid.UUID) (db.TeamMember, error) {
	return db.TeamMember{}, errStubbed
}

func (unimplementedTeamStore) GetFolderByID(_ context.Context, _ uuid.UUID) (db.Folder, error) {
	return db.Folder{}, errStubbed
}

func (unimplementedTeamStore) ListFoldersByProject(_ context.Context, _ uuid.UUID) ([]db.Folder, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) UpdateFolder(_ context.Context, _ db.UpdateFolderParams) (db.Folder, error) {
	return db.Folder{}, errStubbed
}

func (unimplementedTeamStore) DeleteFolder(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateFolderInProject(_ context.Context, _ db.CreateFolderParams) (db.Folder, error) {
	return db.Folder{}, errStubbed
}

func (unimplementedTeamStore) MoveFolder(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ *int32) (db.Folder, error) {
	return db.Folder{}, errStubbed
}

func (unimplementedTeamStore) ReorderFolders(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ []uuid.UUID, _ func([]uuid.UUID) error) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateEnvironment(_ context.Context, _ db.CreateEnvironmentParams) (db.Environment, error) {
	return db.Environment{}, errStubbed
}

func (unimplementedTeamStore) GetEnvironmentByID(_ context.Context, _ uuid.UUID) (db.Environment, error) {
	return db.Environment{}, errStubbed
}

func (unimplementedTeamStore) UpdateEnvironmentName(_ context.Context, _ db.UpdateEnvironmentNameParams) (db.Environment, error) {
	return db.Environment{}, errStubbed
}

func (unimplementedTeamStore) DeleteEnvironment(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) ListEnvironmentsByProject(_ context.Context, _ uuid.UUID) ([]db.Environment, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ReorderEnvironments(_ context.Context, _ uuid.UUID, _ []uuid.UUID, _ func([]uuid.UUID) error) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateVariable(_ context.Context, _ db.CreateVariableParams) (db.EnvironmentVariable, error) {
	return db.EnvironmentVariable{}, errStubbed
}

func (unimplementedTeamStore) GetVariableByID(_ context.Context, _ uuid.UUID) (db.EnvironmentVariable, error) {
	return db.EnvironmentVariable{}, errStubbed
}

func (unimplementedTeamStore) UpdateVariable(_ context.Context, _ db.UpdateVariableParams) (db.EnvironmentVariable, error) {
	return db.EnvironmentVariable{}, errStubbed
}

func (unimplementedTeamStore) DeleteVariable(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) ListVariablesByEnvironment(_ context.Context, _ uuid.UUID) ([]db.EnvironmentVariable, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ReorderVariables(_ context.Context, _ uuid.UUID, _ []uuid.UUID, _ func([]uuid.UUID) error) error {
	return errStubbed
}

func (unimplementedTeamStore) GetRequestByID(_ context.Context, _ uuid.UUID) (db.Request, error) {
	return db.Request{}, errStubbed
}

func (unimplementedTeamStore) ListRequestsByProject(_ context.Context, _ uuid.UUID) ([]db.ListRequestsByProjectRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) UpdateRequest(_ context.Context, _ db.UpdateRequestParams) (db.Request, error) {
	return db.Request{}, errStubbed
}

func (unimplementedTeamStore) DeleteRequest(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateRequestInProject(_ context.Context, _ db.CreateRequestParams) (db.Request, error) {
	return db.Request{}, errStubbed
}

func (unimplementedTeamStore) MoveRequest(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ *int32) (db.Request, error) {
	return db.Request{}, errStubbed
}

func (unimplementedTeamStore) ReorderRequests(_ context.Context, _ uuid.UUID, _ *uuid.UUID, _ []uuid.UUID, _ func([]uuid.UUID) error) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateWebhookEndpointWithQuota(_ context.Context, _ db.CreateWebhookEndpointParams, _ int64) (db.WebhookEndpoint, error) {
	return db.WebhookEndpoint{}, errStubbed
}

func (unimplementedTeamStore) GetWebhookEndpointByID(_ context.Context, _ uuid.UUID) (db.WebhookEndpoint, error) {
	return db.WebhookEndpoint{}, errStubbed
}

func (unimplementedTeamStore) GetWebhookEndpointBySlug(_ context.Context, _ string) (db.WebhookEndpoint, error) {
	return db.WebhookEndpoint{}, errStubbed
}

func (unimplementedTeamStore) ListWebhookEndpointsByProject(_ context.Context, _ uuid.UUID) ([]db.WebhookEndpoint, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) UpdateWebhookEndpoint(_ context.Context, _ db.UpdateWebhookEndpointParams) (db.WebhookEndpoint, error) {
	return db.WebhookEndpoint{}, errStubbed
}

func (unimplementedTeamStore) DeleteWebhookEndpoint(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) CaptureWebhook(_ context.Context, _ db.InsertWebhookCaptureParams, _ int32) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) ListWebhookCapturesAfter(_ context.Context, _ db.ListWebhookCapturesAfterParams) ([]db.ListWebhookCapturesAfterRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) GetWebhookCapture(_ context.Context, _ db.GetWebhookCaptureParams) (db.WebhookCapture, error) {
	return db.WebhookCapture{}, errStubbed
}

func (unimplementedTeamStore) RecordWebhookCaptureResponse(_ context.Context, _ db.RecordWebhookCaptureResponseParams) error {
	return errStubbed
}

func (unimplementedTeamStore) DeleteWebhookCaptures(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateProxy(_ context.Context, _ db.CreateProxyParams) (db.Proxy, error) {
	return db.Proxy{}, errStubbed
}

func (unimplementedTeamStore) GetProxyByID(_ context.Context, _ uuid.UUID) (db.Proxy, error) {
	return db.Proxy{}, errStubbed
}

func (unimplementedTeamStore) ListProxiesByProject(_ context.Context, _ uuid.UUID) ([]db.Proxy, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) UpdateProxy(_ context.Context, _ db.UpdateProxyParams) (db.Proxy, error) {
	return db.Proxy{}, errStubbed
}

func (unimplementedTeamStore) DeleteProxy(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) ReorderProxies(_ context.Context, _ uuid.UUID, _ []uuid.UUID, _ func([]uuid.UUID) error) error {
	return errStubbed
}

func (unimplementedTeamStore) CreateRequestExample(_ context.Context, _ db.CreateRequestExampleParams) (db.RequestExample, error) {
	return db.RequestExample{}, errStubbed
}

func (unimplementedTeamStore) GetRequestExampleByID(_ context.Context, _ uuid.UUID) (db.RequestExample, error) {
	return db.RequestExample{}, errStubbed
}

func (unimplementedTeamStore) ListRequestExampleSummaries(_ context.Context, _ uuid.UUID) ([]db.ListRequestExampleSummariesRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) CountRequestExamples(_ context.Context, _ uuid.UUID) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) UpdateRequestExample(_ context.Context, _ db.UpdateRequestExampleParams) (db.RequestExample, error) {
	return db.RequestExample{}, errStubbed
}

func (unimplementedTeamStore) DeleteRequestExample(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) ReorderRequestExamples(_ context.Context, _ uuid.UUID, _ []uuid.UUID, _ func([]uuid.UUID) error) error {
	return errStubbed
}

func (unimplementedTeamStore) ListProjectVariableSources(_ context.Context, _ uuid.UUID) ([]db.ListProjectVariableSourcesRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) PublishAppRelease(_ context.Context, _ db.PublishAppReleaseParams, _ func() error) (db.AppRelease, bool, error) {
	return db.AppRelease{}, false, errStubbed
}

func (unimplementedTeamStore) ListAppReleases(_ context.Context) ([]db.AppRelease, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ListAppReleaseAssets(_ context.Context) ([]db.AppReleaseAsset, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) ListAppReleaseAssetsByRelease(_ context.Context, _ uuid.UUID) ([]db.AppReleaseAsset, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) GetLatestAppRelease(_ context.Context, _ db.GetLatestAppReleaseParams) (db.AppRelease, error) {
	return db.AppRelease{}, errStubbed
}

func (unimplementedTeamStore) GetAppReleaseAssetForDownload(_ context.Context, _ db.GetAppReleaseAssetForDownloadParams) (db.GetAppReleaseAssetForDownloadRow, error) {
	return db.GetAppReleaseAssetForDownloadRow{}, errStubbed
}

func (unimplementedTeamStore) YankAppRelease(_ context.Context, _ string) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) TouchUserActivity(_ context.Context, _ db.TouchUserActivityParams) error {
	return errStubbed
}

func (unimplementedTeamStore) TouchProjectActivity(_ context.Context, _ uuid.UUID) error {
	return errStubbed
}

func (unimplementedTeamStore) AdminTotals(_ context.Context) (db.AdminTotalsRow, error) {
	return db.AdminTotalsRow{}, errStubbed
}

func (unimplementedTeamStore) AdminDailySeries(_ context.Context, _ db.AdminDailySeriesParams) ([]db.AdminDailySeriesRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) AdminMonthlySeries(_ context.Context, _ db.AdminMonthlySeriesParams) ([]db.AdminMonthlySeriesRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) AdminCountUsers(_ context.Context, _ string) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) AdminListUsers(_ context.Context, _ db.AdminListUsersParams) ([]db.AdminListUsersRow, error) {
	return nil, errStubbed
}

func (unimplementedTeamStore) AdminCountProjects(_ context.Context, _ string) (int64, error) {
	return 0, errStubbed
}

func (unimplementedTeamStore) AdminListProjects(_ context.Context, _ db.AdminListProjectsParams) ([]db.AdminListProjectsRow, error) {
	return nil, errStubbed
}
