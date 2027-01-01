package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type createEnvironmentService struct {
	devplanev1connect.UnimplementedEnvironmentServiceHandler
	request *devplanev1.CreateEnvironmentRequest
}

func (s *createEnvironmentService) CreateEnvironment(_ context.Context, req *connect.Request[devplanev1.CreateEnvironmentRequest]) (*connect.Response[devplanev1.CreateEnvironmentResponse], error) {
	if req.Header().Get("Authorization") != "Bearer token" {
		return nil, connect.NewError(connect.CodeUnauthenticated, nil)
	}
	s.request = req.Msg
	return connect.NewResponse(&devplanev1.CreateEnvironmentResponse{
		Environment: &devplanev1.Environment{EnvironmentId: "env-1", Name: "new-box"},
	}), nil
}

func TestCreateCloudWorkspaceUsesDevPlane(t *testing.T) {
	service := &createEnvironmentService{}
	_, handler := devplanev1connect.NewEnvironmentServiceHandler(service)
	server := httptest.NewServer(handler)
	defer server.Close()
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	token := "token"
	fileStore, _, _ := newAuthTokenTestStore(t)
	s := fileStore.WithAuthHTTPClient(NewAuthHTTPClient(MockAuth{token: &token}, server.URL))

	options := &CreateWorkspacesOptions{
		Name: "new-box", CloudCredID: "cloud-1", InstanceType: "gpu-1", DiskStorage: "600Gi",
		Location: "region", SubLocation: "zone", BaseImage: "image-1",
		PortMappings:  map[string]string{"z": "8443", "a": "8080:80"},
		FirewallRules: []CreateFirewallRule{{Port: "8080", AllowedIPs: "user-ip", ClientIPs: []string{"192.0.2.10/32"}}},
		Files:         []LaunchableFile{{URL: "https://example.test/repo", Path: "/workspace"}},
		DockerCompose: &DockerCompose{
			YamlString: "services: {}", JupyterInstall: true,
			EnvironmentVariables: map[string]string{"MODEL": "example"},
			Registries:           []*Registry{{Url: "registry.example.test", Username: "user", Password: "test-password"}},
		},
		LaunchableConfig: &LaunchableConfig{
			ID: "launchable-1",
			ParameterBindings: []ParameterBinding{
				{Name: "MODE", Value: "fast"},
				{Name: "TOKEN", ManagedSecret: &ManagedSecretReference{SecretID: "sec-1", VersionID: "v-1"}},
			},
		},
	}

	ws, err := s.CreateCloudWorkspace(t.Context(), "org-1", options)
	require.NoError(t, err)
	assert.Equal(t, "env-1", ws.ID)
	assert.Equal(t, "new-box", ws.Name)
	assert.Equal(t, "gpu-1", ws.InstanceType)
	req := service.request
	require.NotNil(t, req)
	assert.Equal(t, "org-1", req.GetNamespace())
	assert.True(t, req.GetShouldProvision())
	assert.Equal(t, map[string]string{"launchableId": "launchable-1"}, req.GetLabels())
	provision := req.GetProvision().GetCreateInstanceRequest()
	assert.Equal(t, "cloud-1", provision.GetCloudCredId())
	assert.Equal(t, "gpu-1", provision.GetInstanceType())
	assert.Equal(t, "600Gi", provision.GetDiskSize())
	assert.Empty(t, provision.GetImageId())
	assert.Equal(t, "region", provision.GetLocation())
	assert.Equal(t, "zone", provision.GetSubLocation())
	ports := req.GetApplicationConfig().GetPorts()
	require.Len(t, ports, 2)
	assert.Equal(t, "a", ports[0].GetName())
	assert.Equal(t, "8080:80", ports[0].GetPort())
	assert.Equal(t, "z", ports[1].GetName())
	assert.Equal(t, []string{"192.0.2.10/32"}, req.GetFirewallRules()[0].GetClientIps())
	build := req.GetBuild()
	assert.Equal(t, "/workspace", build.GetFiles()[0].GetFileDirectory())
	assert.Equal(t, "services: {}", build.GetDockerCompose().GetYamlString())
	assert.Equal(t, "example", build.GetDockerCompose().GetEnvironmentVariables()["MODEL"])
	assert.True(t, build.GetDockerCompose().GetJupyterInstall())
	assert.Equal(t, "registry.example.test", build.GetDockerCompose().GetRegistries()[0].GetUrl())
	bindings := req.GetParameterBindings()
	require.Len(t, bindings, 2)
	assert.Equal(t, "fast", bindings[0].GetValue())
	assert.Equal(t, "sec-1", bindings[1].GetManagedSecret().GetSecretId())
	assert.Equal(t, "v-1", bindings[1].GetManagedSecret().GetVersionId())
}

func TestWorkspaceCreateRequestForwardsStandaloneImage(t *testing.T) {
	req, err := workspaceCreateRequest("org-1", &CreateWorkspacesOptions{BaseImage: "image-1"})
	require.NoError(t, err)
	assert.Equal(t, "image-1", req.GetProvision().GetCreateInstanceRequest().GetImageId())
}

func TestCreateCloudWorkspaceHonorsCallerCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(time.Second):
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	token := "token"
	fileStore, _, _ := newAuthTokenTestStore(t)
	s := fileStore.WithAuthHTTPClient(NewAuthHTTPClient(MockAuth{token: &token}, server.URL))

	_, err := s.CreateCloudWorkspace(ctx, "org-1", &CreateWorkspacesOptions{Name: "box"})
	require.ErrorIs(t, err, ErrCreateOutcomeUnknown)
	assert.Equal(t, connect.CodeCanceled, connect.CodeOf(err))
}

func TestWorkspaceCreateBuildModes(t *testing.T) {
	vm := workspaceCreateBuild(&CreateWorkspacesOptions{
		VMBuild: &VMBuild{ForceJupyterInstall: true, LifeCycleScriptAttr: &LifeCycleScriptAttr{Script: "echo ready"}},
	})
	assert.True(t, vm.GetVm().GetJupyterInstall())
	assert.Equal(t, "echo ready", vm.GetVm().GetOnCreateScript().GetScript())

	k8s := workspaceCreateBuild(&CreateWorkspacesOptions{VMBuild: &VMBuild{K8s: &K8sConfig{IsDashboardEnabled: true}}})
	assert.True(t, k8s.GetVm().GetK8S().GetIsDashboardEnabled())

	container := workspaceCreateBuild(&CreateWorkspacesOptions{
		CustomContainer: &CustomContainer{ContainerURL: "container:tag", EntryPoint: "python  app.py"},
	})
	assert.Equal(t, "container:tag", container.GetContainer().GetBaseImage())
	assert.Equal(t, []string{"python", "app.py"}, container.GetContainer().GetEntrypoint())
}
