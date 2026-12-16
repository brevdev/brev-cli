package shell

import (
	"errors"
	"testing"

	nodev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Embedding the interface makes an unexpected store operation fail immediately.
type shellTestStore struct {
	ShellStore
	events    *[]string
	workspace entity.Workspace
	tokenErr  error
	lookupErr error
	retryErr  error
	retryStop bool
	lookups   int
}

func (s *shellTestStore) GetAccessToken() (string, error)            { return "token", s.tokenErr }
func (s *shellTestStore) GetAuthTokens() (*entity.AuthTokens, error) { return nil, nil }
func (s *shellTestStore) GetCurrentUser() (*entity.User, error) {
	return &entity.User{ID: "user-1"}, nil
}

func (s *shellTestStore) GetActiveOrganizationOrDefault() (*entity.Organization, error) {
	return &entity.Organization{ID: "org-1"}, nil
}

func (s *shellTestStore) GetWorkspaceByNameOrID(org, name string) ([]entity.Workspace, error) {
	*s.events = append(*s.events, "lookup:"+org+":"+name)
	s.lookups++
	if s.lookups > 1 {
		if s.retryErr != nil {
			return nil, s.retryErr
		}
		if s.retryStop {
			s.workspace.Status = entity.Stopped
		}
	}
	return []entity.Workspace{s.workspace}, s.lookupErr
}

type shellSSHCall struct {
	alias  string
	host   bool
	advice bool
}

type shellTest struct {
	store      *shellTestStore
	deps       shellDependencies
	events     []string
	calls      []shellSSHCall
	sshErrors  []error
	refreshErr error
	waitErr    error
	tracked    []string
}

func newShellTest(t *testing.T) *shellTest {
	t.Helper()
	t.Setenv(auth.APIKeyEnvVar, "")
	f := &shellTest{}
	f.store = &shellTestStore{events: &f.events, workspace: entity.Workspace{
		ID: "ws-1", Name: "my-gpu", CreatedByUserID: "user-1", Status: entity.Running,
	}}
	f.deps = shellDependencies{
		connect: func(alias string, host, advice bool) error {
			f.events = append(f.events, "ssh:"+alias)
			f.calls = append(f.calls, shellSSHCall{alias, host, advice})
			if len(f.calls) <= len(f.sshErrors) {
				return f.sshErrors[len(f.calls)-1]
			}
			return nil
		},
		refresh: func() func() error {
			f.events = append(f.events, "refresh")
			return func() error {
				f.events = append(f.events, "await-refresh")
				return f.refreshErr
			}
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
			err := runShellCommandWithDependencies(f.store, "ws-1", tc.host, f.deps)
			require.NoError(t, err)
			assert.Equal(t, []shellSSHCall{{tc.alias, tc.host, false}}, f.calls)
			assert.Equal(t, []string{"lookup:org-1:ws-1", "target:" + tc.alias, "ssh:" + tc.alias}, f.events)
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
			err := runShellCommandWithDependencies(f.store, "my-gpu", false, f.deps)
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
	err := runShellCommandWithDependencies(f.store, "my-gpu", true, f.deps)
	require.NoError(t, err)
	assert.Equal(t, []shellSSHCall{{"my-gpu-host", true, false}, {"my-gpu-host", true, true}}, f.calls)
	assert.Equal(t, []string{
		"lookup:org-1:my-gpu", "target:my-gpu-host", "ssh:my-gpu-host", "refresh",
		"lookup:org-1:my-gpu", "await-refresh", "target:my-gpu-host", "wait:my-gpu-host",
		"refresh", "await-refresh", "ssh:my-gpu-host",
	}, f.events)
	assert.Equal(t, []string{"ws-1"}, f.tracked)
}

func TestShellStopsOnRetryFailure(t *testing.T) {
	failure := errors.New("retry failed")
	for _, stage := range []string{"lookup", "stopped", "refresh", "readiness", "ssh"} {
		t.Run(stage, func(t *testing.T) {
			f := newShellTest(t)
			f.sshErrors = []error{errors.New("connection refused")}
			switch stage {
			case "lookup":
				f.store.retryErr = failure
			case "stopped":
				f.store.retryStop = true
			case "refresh":
				f.refreshErr = failure
			case "readiness":
				f.waitErr = failure
			case "ssh":
				f.sshErrors = append(f.sshErrors, failure)
			}
			err := runShellCommandWithDependencies(f.store, "my-gpu", false, f.deps)
			if stage == "stopped" {
				require.ErrorContains(t, err, "brev start my-gpu")
			} else {
				require.ErrorIs(t, err, failure)
			}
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
			err := shellIntoExternalNodeWithDependencies(f.store, testShellNode(), f.deps)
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
			require.Error(t, shellIntoExternalNodeWithDependencies(f.store, node, f.deps))
			assert.Empty(t, f.events)
			assert.Empty(t, f.calls)
		})
	}
}
