package store

import (
	"context"
	"time"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"

	breverrors "github.com/brevdev/brev-cli/pkg/errors"
)

// Allow DevPlane's detached submission to finish before the client times out.
const workspaceMutationTimeout = 3 * time.Minute

func (s *AuthHTTPStore) StopWorkspace(ctx context.Context, workspaceID string) error {
	ctx, cancel := context.WithTimeout(ctx, workspaceMutationTimeout)
	defer cancel()
	_, err := s.DevPlane().Environments.StopEnvironmentInstance(ctx, connect.NewRequest(&devplanev1.StopEnvironmentInstanceRequest{
		EnvironmentId: workspaceID,
	}))
	return breverrors.WrapAndTrace(err)
}

func (s *AuthHTTPStore) DeleteWorkspace(ctx context.Context, workspaceID string) error {
	ctx, cancel := context.WithTimeout(ctx, workspaceMutationTimeout)
	defer cancel()
	_, err := s.DevPlane().Environments.DeleteEnvironment(ctx, connect.NewRequest(&devplanev1.DeleteEnvironmentRequest{
		EnvironmentId: workspaceID,
	}))
	return breverrors.WrapAndTrace(err)
}
