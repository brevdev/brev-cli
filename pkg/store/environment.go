package store

import (
	"context"
	"time"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"

	"github.com/brevdev/brev-cli/pkg/auth"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
)

const maxEnvironmentPageSize = 100

// Allow DevPlane's detached submission to finish before the client times out.
const workspaceMutationTimeout = 3 * time.Minute

func (s *AuthHTTPStore) StopWorkspace(ctx context.Context, workspaceID string) error {
	ctx, cancel := context.WithTimeout(ctx, workspaceMutationTimeout)
	defer cancel()
	_, err := s.DevPlane().Environments.StopEnvironmentInstance(ctx, connect.NewRequest(&devplanev1.StopEnvironmentInstanceRequest{
		EnvironmentId: workspaceID,
	}))
	return s.workspaceMutationError(err)
}

func (s *AuthHTTPStore) DeleteWorkspace(ctx context.Context, workspaceID string) error {
	ctx, cancel := context.WithTimeout(ctx, workspaceMutationTimeout)
	defer cancel()
	_, err := s.DevPlane().Environments.DeleteEnvironment(ctx, connect.NewRequest(&devplanev1.DeleteEnvironmentRequest{
		EnvironmentId: workspaceID,
	}))
	return s.workspaceMutationError(err)
}

func (s *AuthHTTPStore) workspaceMutationError(err error) error {
	switch connect.CodeOf(err) {
	case connect.CodePermissionDenied:
		if auth.IsAPIKeyAuthStore(s) {
			return breverrors.NewValidationError("Permission denied. Use an API key with write access to this instance.")
		}
		return breverrors.NewValidationError("Permission denied. Ask your organization admin for access to modify this instance.")
	case connect.CodeUnauthenticated:
		if auth.IsAPIKeyAuthStore(s) {
			return breverrors.NewValidationError("API key authentication failed. Check your Brev API key and try again.")
		}
		return breverrors.NewValidationError("Authentication failed. Run 'brev login' and try again.")
	default:
		return breverrors.WrapAndTrace(err)
	}
}

// GetEnvironment reads a single environment with its instance attached.
// Callers derive display state with environment.Display/FailureMessage.
func (s *AuthHTTPStore) GetEnvironment(ctx context.Context, environmentID string) (*devplanev1.Environment, error) {
	env, err := s.DevPlane().Environments.GetEnvironment(ctx, connect.NewRequest(&devplanev1.GetEnvironmentRequest{
		EnvironmentId:       environmentID,
		AttachedDataOptions: &devplanev1.GetEnvironmentAttachedDataOptions{Instance: true},
	}))
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}
	return env.Msg.GetEnvironment(), nil
}

// GetEnvironmentsByOrg reads every environment in the organization.
// Callers derive display state with environment.Display/FailureMessage.
func (s *AuthHTTPStore) GetEnvironmentsByOrg(ctx context.Context, orgID string) ([]*devplanev1.Environment, error) {
	var environments []*devplanev1.Environment
	pageToken := ""
	for {
		response, err := s.DevPlane().Organizations.ListOrganizationComputeResources(ctx, connect.NewRequest(&devplanev1.ListOrganizationComputeResourcesRequest{
			OrganizationId: orgID,
			PageParams:     &devplanev1.PageParams{PageSize: maxEnvironmentPageSize, PageToken: pageToken},
			Options: &devplanev1.ListOrganizationComputeResourcesOptions{
				Type:               devplanev1.ComputeResourceType_COMPUTE_RESOURCE_TYPE_ENVIRONMENT,
				EnvironmentOptions: &devplanev1.ListEnvironmentAttachedDataOptions{Instance: true, Tasks: true},
			},
		}))
		if err != nil {
			return nil, breverrors.WrapAndTrace(err)
		}
		for _, item := range response.Msg.GetItems() {
			if env := item.GetEnvironment(); env != nil {
				environments = append(environments, env)
			}
		}
		pageToken = response.Msg.GetNextPageToken()
		if pageToken == "" {
			return environments, nil
		}
	}
}
