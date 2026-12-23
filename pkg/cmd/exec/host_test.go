package exec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/brevdev/brev-cli/pkg/terminal"
)

type hostExecStore struct {
	ExecStore
	devplanev1connect.EnvironmentServiceClient
	environment *devplanev1.Environment
	err         error
}

func (s *hostExecStore) GetEnvironment(context.Context, *connect.Request[devplanev1.GetEnvironmentRequest]) (*connect.Response[devplanev1.GetEnvironmentResponse], error) {
	return connect.NewResponse(&devplanev1.GetEnvironmentResponse{Environment: s.environment}), s.err
}

func (s *hostExecStore) DevPlane() *store.DevPlaneClient {
	return &store.DevPlaneClient{Environments: s}
}

func (s *hostExecStore) GetAuthTokens() (*entity.AuthTokens, error) { return nil, nil }
func (s *hostExecStore) GetCurrentUser() (*entity.User, error) {
	return &entity.User{ID: "user-1"}, nil
}

func (s *hostExecStore) GetActiveOrganizationOrDefault() (*entity.Organization, error) {
	return &entity.Organization{ID: "org-1"}, nil
}

func (s *hostExecStore) GetWorkspaceByNameOrID(string, string) ([]entity.Workspace, error) {
	return []entity.Workspace{{ID: "env-1", Name: "my-vm", CreatedByUserID: "user-1"}}, nil
}

func TestExecHostResolvesBeforeFirstSSHAttempt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build *devplanev1.EnvironmentBuild
		alias string
		err   error
	}{
		{name: "VM", build: &devplanev1.EnvironmentBuild{Vm: &devplanev1.VMBuild{}}, alias: "my-vm"},
		{name: "Compose", build: &devplanev1.EnvironmentBuild{DockerCompose: &devplanev1.DockerComposeBuild{}}, alias: "my-vm"},
		{name: "Docker", build: &devplanev1.EnvironmentBuild{Container: &devplanev1.ContainerBuild{}}, alias: "my-vm-host"},
		{name: "lookup failure", err: errors.New("environment unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			arguments := filepath.Join(dir, "arguments")
			require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$SSH_ARGUMENTS\"\nexit 7\n"), 0o700))
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("SSH_AUTH_SOCK", "unused-test-agent")
			t.Setenv("SSH_ARGUMENTS", arguments)
			t.Setenv(auth.APIKeyEnvVar, "")
			sstore := &hostExecStore{environment: &devplanev1.Environment{Build: tc.build, InstanceType: &devplanev1.InstanceType{}}, err: tc.err}
			err := runExecCommand(terminal.New(), sstore, "env-1", true, "exit 7")
			if tc.err != nil {
				require.ErrorIs(t, err, tc.err)
				require.NoFileExists(t, arguments)
				return
			}
			var remoteErr breverrors.RemoteExitError
			require.ErrorAs(t, err, &remoteErr)
			require.Equal(t, 7, remoteErr.Code)
			args, err := os.ReadFile(arguments)
			require.NoError(t, err)
			require.Equal(t, []string{"-T", "-o", "ConnectTimeout=5", "-o", "LogLevel=ERROR", tc.alias, "exit 7"}, strings.Split(strings.TrimSpace(string(args)), "\n"))
		})
	}
}
