package util

import (
	"context"
	"errors"
	"testing"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/store"
)

type workspaceSSHTestClient struct {
	devplanev1connect.EnvironmentServiceClient
	environment *devplanev1.Environment
	err         error
	request     *devplanev1.GetEnvironmentRequest
}

func (s *workspaceSSHTestClient) GetEnvironment(ctx context.Context, req *connect.Request[devplanev1.GetEnvironmentRequest]) (*connect.Response[devplanev1.GetEnvironmentResponse], error) {
	s.request = req.Msg
	if _, ok := ctx.Deadline(); !ok {
		panic("host lookup must have a deadline")
	}
	return connect.NewResponse(&devplanev1.GetEnvironmentResponse{Environment: s.environment}), s.err
}

func (s *workspaceSSHTestClient) DevPlane() *store.DevPlaneClient {
	return &store.DevPlaneClient{Environments: s}
}

func TestResolveWorkspaceSSHTarget(t *testing.T) {
	workspace := entity.Workspace{ID: "env-1", Name: "my-vm"}
	for _, tc := range []struct {
		name        string
		build       *devplanev1.EnvironmentBuild
		isContainer bool
		wantHost    bool
	}{
		{name: "VM", build: &devplanev1.EnvironmentBuild{Vm: &devplanev1.VMBuild{}}},
		{name: "VM without build", build: nil},
		{name: "Compose", build: &devplanev1.EnvironmentBuild{DockerCompose: &devplanev1.DockerComposeBuild{}}},
		{name: "Docker on VM", build: &devplanev1.EnvironmentBuild{Container: &devplanev1.ContainerBuild{}}, wantHost: true},
		{name: "container provider", isContainer: true, wantHost: true},
		{name: "legacy Verb", build: &devplanev1.EnvironmentBuild{Verb: &devplanev1.VerbBuild{}}, wantHost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &workspaceSSHTestClient{environment: &devplanev1.Environment{
				Build: tc.build, InstanceType: &devplanev1.InstanceType{IsContainer: tc.isContainer},
			}}
			alias, host, err := ResolveWorkspaceSSHTarget(client, workspace, true)
			require.NoError(t, err)
			require.Equal(t, tc.wantHost, host)
			wantAlias := "my-vm"
			if tc.wantHost {
				wantAlias += "-host"
			}
			require.Equal(t, wantAlias, alias)
			require.Equal(t, "env-1", client.request.GetEnvironmentId())
			require.True(t, client.request.GetAttachedDataOptions().GetInstanceType())
		})
	}
}

func TestResolveWorkspaceSSHTargetWithoutHostSkipsLookup(t *testing.T) {
	alias, host, err := ResolveWorkspaceSSHTarget(nil, entity.Workspace{Name: "my-vm"}, false)
	require.NoError(t, err)
	require.Equal(t, "my-vm", alias)
	require.False(t, host)
}

func TestResolveWorkspaceSSHTargetLookupFailure(t *testing.T) {
	lookupErr := errors.New("environment unavailable")
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "RPC failure", err: lookupErr},
		{name: "missing environment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alias, _, err := ResolveWorkspaceSSHTarget(&workspaceSSHTestClient{err: tc.err}, entity.Workspace{ID: "env-1"}, true)
			require.Error(t, err)
			require.Empty(t, alias)
			if tc.err != nil {
				require.ErrorIs(t, err, lookupErr)
			}
		})
	}
}
