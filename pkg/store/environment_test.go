package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/entity"
)

type environmentReadService struct {
	devplanev1connect.UnimplementedOrganizationServiceHandler
	devplanev1connect.UnimplementedEnvironmentServiceHandler
	listRequests []*devplanev1.ListOrganizationComputeResourcesRequest
	getRequest   *devplanev1.GetEnvironmentRequest
}

func (s *environmentReadService) ListOrganizationComputeResources(_ context.Context, req *connect.Request[devplanev1.ListOrganizationComputeResourcesRequest]) (*connect.Response[devplanev1.ListOrganizationComputeResourcesResponse], error) {
	s.listRequests = append(s.listRequests, req.Msg)
	response := &devplanev1.ListOrganizationComputeResourcesResponse{}
	var env *devplanev1.Environment
	if req.Msg.GetPageParams().GetPageToken() == "" {
		response.NextPageToken = "second-page"
		env = &devplanev1.Environment{
			EnvironmentId: "env-1", Name: "other", Namespace: "org-1",
			Labels: map[string]string{"userId": "owner"}, Status: devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_RUNNING,
		}
	} else {
		env = &devplanev1.Environment{
			EnvironmentId: "env-2", Name: "shared", Namespace: "org-1",
			Labels:    map[string]string{"userId": "owner"},
			Status:    devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_BUILDING,
			SshAccess: []*devplanev1.SSHAccess{{UserId: "guest"}},
			Tasks:     []*devplanev1.Task{{Name: "environment-build", Status: "running"}},
		}
	}
	response.Items = []*devplanev1.ComputeResourceListItem{{
		Value: &devplanev1.ComputeResourceListItem_Environment{Environment: env},
	}}
	return connect.NewResponse(response), nil
}

func (s *environmentReadService) GetEnvironment(_ context.Context, req *connect.Request[devplanev1.GetEnvironmentRequest]) (*connect.Response[devplanev1.GetEnvironmentResponse], error) {
	s.getRequest = req.Msg
	env := &devplanev1.Environment{
		EnvironmentId: req.Msg.GetEnvironmentId(), Name: "legacy-compose", Namespace: "org-1",
		Instance: &devplanev1.Instance{Hostname: "instance.example", PublicDns: "public.example"},
		HealthChecks: []*devplanev1.HealthCheck{
			{Labels: map[string]string{"name": "host-ssh"}, Status: "healthy"},
			{Labels: map[string]string{"name": "verb-ssh"}, Status: "unhealthy"},
		},
		SysUsers: []*devplanev1.SysUser{
			{UserType: devplanev1.UserType_USER_TYPE_HOST, Username: "ubuntu", Port: 22, SshProxyHostname: "host-tunnel.example"},
			{UserType: devplanev1.UserType_USER_TYPE_CONTAINER, Username: "root", Port: 2222, SshProxyHostname: "compose-tunnel.example"},
		},
	}
	if req.Msg.GetEnvironmentId() == "launchable" {
		env.Labels = map[string]string{"launchable": "org-1"}
	}
	return connect.NewResponse(&devplanev1.GetEnvironmentResponse{Environment: env}), nil
}

func newEnvironmentReadStore(t *testing.T, service *environmentReadService) *AuthHTTPStore {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(devplanev1connect.NewOrganizationServiceHandler(service))
	mux.Handle(devplanev1connect.NewEnvironmentServiceHandler(service))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	token := "token"
	fileStore, _, _ := newAuthTokenTestStore(t)
	return fileStore.WithAuthHTTPClient(NewAuthHTTPClient(MockAuth{token: &token}, server.URL))
}

func TestListWorkspacesUsesDevPlanePaginationAndSharedAccess(t *testing.T) {
	service := &environmentReadService{}
	s := newEnvironmentReadStore(t, service)
	ws, err := s.ListWorkspaces(t.Context(), "org-1", &GetWorkspacesOptions{UserID: "guest", Name: "env-2", Lite: true})
	require.NoError(t, err)
	require.Len(t, ws, 1)
	assert.Equal(t, "shared", ws[0].Name)
	assert.Equal(t, "org-1", ws[0].OrganizationID)
	assert.Equal(t, entity.Deploying, ws[0].Status)
	assert.Equal(t, entity.BuildStatusBuilding, ws[0].BuildStatus)

	require.Len(t, service.listRequests, 2)
	for _, req := range service.listRequests {
		assert.Equal(t, "org-1", req.GetOrganizationId())
		assert.Equal(t, "desc", req.GetOptions().GetOrderOptions().GetOrdering())
		assert.Equal(t, devplanev1.ComputeResourceType_COMPUTE_RESOURCE_TYPE_ENVIRONMENT, req.GetOptions().GetType())
		attachments := req.GetOptions().GetEnvironmentOptions()
		assert.True(t, attachments.GetTasks() && attachments.GetInstance() && attachments.GetSshAccess())
		assert.False(t, attachments.GetSysUsers())
	}
	assert.Equal(t, "second-page", service.listRequests[1].GetPageParams().GetPageToken())

	ws, err = s.GetWorkspaces("org-1", nil)
	require.NoError(t, err)
	assert.Len(t, ws, 2)
	assert.True(t, service.listRequests[2].GetOptions().GetEnvironmentOptions().GetSysUsers())
}

func TestGetWorkspaceUsesDevPlaneLegacySSHFields(t *testing.T) {
	service := &environmentReadService{}
	s := newEnvironmentReadStore(t, service)
	ws, err := s.GetWorkspace("env-1")
	require.NoError(t, err)
	assert.Equal(t, "env-1", service.getRequest.GetEnvironmentId())
	attachments := service.getRequest.GetAttachedDataOptions()
	assert.True(t, attachments.GetInstance() && attachments.GetSysUsers() && attachments.GetSshAccess())
	assert.Equal(t, entity.Healthy, ws.HealthStatus)
	assert.Equal(t, "public.example", ws.GetSSHHostname())
	assert.Equal(t, "root", ws.GetSSHUser())
	assert.Equal(t, 2222, ws.GetSSHPort())
	assert.Equal(t, "compose-tunnel.example", ws.SSHProxyHostname)
	assert.Equal(t, "ubuntu", ws.GetHostSSHUser())
	assert.Equal(t, 22, ws.GetHostSSHPort())
	assert.Equal(t, "host-tunnel.example", ws.HostSSHProxyHostname)

	_, err = s.GetWorkspace("launchable")
	assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
}
