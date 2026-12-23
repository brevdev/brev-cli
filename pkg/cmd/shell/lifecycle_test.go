package shell

import (
	"context"
	"errors"
	"net/http"
	"testing"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	nodev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Embedding the interface makes an unexpected store operation fail immediately.
type shellTestStore struct {
	ShellStore
	events      *[]string
	workspace   entity.Workspace
	tokenErr    error
	lookupErr   error
	environment *nodev1.Environment
}

type shellEnvironmentClient struct {
	devplanev1connect.EnvironmentServiceClient
	environment *nodev1.Environment
}

func (s shellEnvironmentClient) GetEnvironment(context.Context, *connect.Request[nodev1.GetEnvironmentRequest]) (*connect.Response[nodev1.GetEnvironmentResponse], error) {
	return connect.NewResponse(&nodev1.GetEnvironmentResponse{Environment: s.environment}), nil
}

func (s *shellTestStore) DevPlane() *store.DevPlaneClient {
	return &store.DevPlaneClient{Environments: shellEnvironmentClient{environment: s.environment}}
}

func (s *shellTestStore) GetAccessToken() (string, error)            { return "token", s.tokenErr }
func (s *shellTestStore) GetAuthTokens() (*entity.AuthTokens, error) { return nil, nil }
func (s *shellTestStore) GetCurrentUser() (*entity.User, error) {
	return &entity.User{ID: "user-1"}, nil
}

func (s *shellTestStore) GetActiveOrganizationOrDefault() (*entity.Organization, error) {
	return &entity.Organization{ID: "org-1"}, nil
}

func (s *shellTestStore) GetWorkspace(id string) (*entity.Workspace, error) {
	*s.events = append(*s.events, "get:"+id)
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	if id != s.workspace.ID {
		return nil, store.NewHTTPResponseError(&resty.Response{
			RawResponse: &http.Response{StatusCode: http.StatusNotFound},
		})
	}
	return &s.workspace, nil
}

func (s *shellTestStore) GetWorkspaces(org string, options *store.GetWorkspacesOptions) ([]entity.Workspace, error) {
	if !options.Lite {
		panic("shell must use the lite workspace list")
	}
	*s.events = append(*s.events, "list:"+org+":"+options.Name+":lite")
	return []entity.Workspace{s.workspace}, nil
}

type shellSSHCall struct {
	alias  string
	host   bool
	advice bool
}

type shellTest struct {
	store      *shellTestStore
	runner     *shellRunner
	events     []string
	calls      []shellSSHCall
	sshErrors  []error
	refreshErr error
	waitErr    error
	tracked    []string
}

type testRefreshResult struct {
	test *shellTest
}

func (r testRefreshResult) Await() error {
	r.test.events = append(r.test.events, "await-refresh")
	return r.test.refreshErr
}

func newShellTest(t *testing.T) *shellTest {
	t.Helper()
	t.Setenv(auth.APIKeyEnvVar, "")
	f := &shellTest{}
	f.store = &shellTestStore{events: &f.events, workspace: entity.Workspace{
		ID: "ws-1", Name: "my-gpu", OrganizationID: "org-1", CreatedByUserID: "user-1", Status: entity.Running,
	}, environment: &nodev1.Environment{Build: &nodev1.EnvironmentBuild{Container: &nodev1.ContainerBuild{}}}}
	f.runner = &shellRunner{
		refreshWorkspace: func(workspace entity.Workspace) error {
			f.events = append(f.events, "refresh-workspace:"+workspace.ID)
			return f.refreshErr
		},
		store: f.store,
		connect: func(alias string, host, advice bool) error {
			f.events = append(f.events, "ssh:"+alias)
			f.calls = append(f.calls, shellSSHCall{alias, host, advice})
			if len(f.calls) <= len(f.sshErrors) {
				return f.sshErrors[len(f.calls)-1]
			}
			return nil
		},
		startRefresh: func() refreshResult {
			f.events = append(f.events, "refresh")
			return testRefreshResult{test: f}
		},
		waitForSSH: func(alias string, refresh func() error) error {
			f.events = append(f.events, "wait:"+alias)
			// Exercise the callback used when the address is not yet available.
			if err := refresh(); err != nil {
				return err
			}
			return f.waitErr
		},
		printTarget: func(alias string) { f.events = append(f.events, "target:"+alias) },
		track:       func(w *entity.Workspace) { f.tracked = append(f.tracked, w.ID) },
	}
	return f
}

func TestShellConnectsToWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name  string
		host  bool
		alias string
	}{
		{name: "container", alias: "my-gpu"},
		{name: "host", host: true, alias: "my-gpu-host"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newShellTest(t)
			err := f.runner.run("ws-1", tc.host)
			require.NoError(t, err)
			assert.Equal(t, []shellSSHCall{{tc.alias, tc.host, false}}, f.calls)
			assert.Equal(t, []string{"get:ws-1", "target:" + tc.alias, "ssh:" + tc.alias}, f.events)
			assert.Equal(t, []string{"ws-1"}, f.tracked)
		})
	}
}

func TestShellRejectsUnavailableWorkspace(t *testing.T) {
	lookupErr := errors.New("lookup unavailable")
	for _, tc := range []struct {
		name      string
		tokenErr  error
		lookupErr error
		status    string
		want      string
	}{
		{name: "authentication", tokenErr: errors.New("authentication failed"), want: "authentication failed"},
		{name: "lookup", lookupErr: lookupErr, want: "lookup unavailable"},
		{name: "stopped", status: entity.Stopped, want: "brev start my-gpu"},
		{name: "provisioning", status: entity.Deploying, want: "not running"},
		{name: "failed", status: entity.Failure, want: "not running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newShellTest(t)
			f.store.tokenErr, f.store.lookupErr = tc.tokenErr, tc.lookupErr
			if tc.status != "" {
				f.store.workspace.Status = tc.status
			}
			err := f.runner.run("my-gpu", false)
			require.ErrorContains(t, err, tc.want)
			if tc.lookupErr != nil {
				assert.ErrorIs(t, err, lookupErr)
			}
			if tc.tokenErr != nil {
				assert.Empty(t, f.events)
			}
			assert.Empty(t, f.calls)
			assert.Empty(t, f.tracked)
			assert.NotContains(t, f.events, "refresh")
		})
	}
}

func TestShellRefreshesBeforeRetry(t *testing.T) {
	f := newShellTest(t)
	f.sshErrors = []error{errors.New("connection refused")}
	err := f.runner.run("my-gpu", true)
	require.NoError(t, err)
	assert.Equal(t, []shellSSHCall{{"my-gpu-host", true, false}, {"my-gpu-host", true, true}}, f.calls)
	assert.Equal(t, []string{
		"get:my-gpu", "list:org-1:my-gpu:lite", "get:ws-1", "target:my-gpu-host", "ssh:my-gpu-host",
		"refresh-workspace:ws-1", "target:my-gpu-host", "wait:my-gpu-host",
		"refresh-workspace:ws-1", "ssh:my-gpu-host",
	}, f.events)
	assert.Equal(t, []string{"ws-1"}, f.tracked)
}

func TestShellVMHostPassthrough(t *testing.T) {
	for _, build := range []*nodev1.EnvironmentBuild{
		{Vm: &nodev1.VMBuild{}},
		{DockerCompose: &nodev1.DockerComposeBuild{}},
	} {
		t.Run(build.String(), func(t *testing.T) {
			f := newShellTest(t)
			f.store.environment = &nodev1.Environment{Build: build, InstanceType: &nodev1.InstanceType{}}
			f.sshErrors = []error{errors.New("connection refused")}
			require.NoError(t, f.runner.run("ws-1", true))
			assert.Equal(t, []shellSSHCall{{"my-gpu", false, false}, {"my-gpu", false, true}}, f.calls)
			assert.Contains(t, f.events, "wait:my-gpu")
			assert.Equal(t, []string{"ws-1"}, f.tracked)
		})
	}
}

func TestShellStopsOnRetryFailure(t *testing.T) {
	failure := errors.New("retry failed")
	for _, stage := range []string{"refresh", "readiness", "ssh"} {
		t.Run(stage, func(t *testing.T) {
			f := newShellTest(t)
			f.sshErrors = []error{errors.New("connection refused")}
			switch stage {
			case "refresh":
				f.refreshErr = failure
			case "readiness":
				f.waitErr = failure
			case "ssh":
				f.sshErrors = append(f.sshErrors, failure)
			}
			err := f.runner.run("my-gpu", false)
			require.ErrorIs(t, err, failure)
			wantCalls := 1
			if stage == "ssh" {
				wantCalls = 2
			}
			assert.Len(t, f.calls, wantCalls)
			assert.Empty(t, f.tracked)
		})
	}
}

func testShellNode() *nodev1.ExternalNode {
	return &nodev1.ExternalNode{
		Name:      "My GPU Box",
		SshAccess: []*nodev1.SSHAccess{{UserId: "user-1", LinuxUser: "ubuntu", PortId: "ssh-port"}},
		Ports:     []*nodev1.Port{{PortId: "ssh-port", Hostname: strPtr("127.0.0.1"), PortNumber: 2222}},
	}
}

func TestShellExternalNodeConnectsAndRetries(t *testing.T) {
	failure := errors.New("connection failed")
	for _, tc := range []struct {
		name       string
		sshErrors  []error
		refreshErr error
		wantErr    error
		wantCalls  int
	}{
		{name: "first connection", wantCalls: 1},
		{name: "refresh then reconnect", sshErrors: []error{failure}, wantCalls: 2},
		{name: "refresh failure", sshErrors: []error{failure}, refreshErr: failure, wantErr: failure, wantCalls: 1},
		{name: "retry failure", sshErrors: []error{failure, failure}, wantErr: failure, wantCalls: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newShellTest(t)
			f.sshErrors, f.refreshErr = tc.sshErrors, tc.refreshErr
			err := f.runner.shellIntoExternalNode(testShellNode())
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Len(t, f.calls, tc.wantCalls)
			for _, call := range f.calls {
				assert.Equal(t, shellSSHCall{"my-gpu-box", true, false}, call)
			}
			if len(tc.sshErrors) == 0 {
				assert.NotContains(t, f.events, "refresh")
			} else {
				assert.Equal(t, []string{"target:my-gpu-box", "ssh:my-gpu-box", "refresh", "await-refresh"}, f.events[:4])
			}
			assert.NotContains(t, f.events, "wait:my-gpu-box")
			assert.Empty(t, f.tracked)
		})
	}
}

func TestShellExternalNodeRequiresSSHAccess(t *testing.T) {
	for _, missing := range []string{"access", "port", "hostname"} {
		t.Run(missing, func(t *testing.T) {
			f := newShellTest(t)
			node := testShellNode()
			switch missing {
			case "access":
				node.SshAccess = nil
			case "port":
				node.Ports = nil
			case "hostname":
				node.Ports[0].Hostname = nil
			}
			require.Error(t, f.runner.shellIntoExternalNode(node))
			assert.Empty(t, f.events)
			assert.Empty(t, f.calls)
		})
	}
}
