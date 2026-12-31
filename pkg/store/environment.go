package store

import (
	"context"
	"errors"
	"time"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/environment"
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
	case connect.CodeFailedPrecondition:
		var connectErr *connect.Error
		if errors.As(err, &connectErr) {
			return breverrors.NewValidationError(connectErr.Message())
		}
		return breverrors.WrapAndTrace(err)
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

// ListWorkspaces reads the organization's environments and preserves workspace
// name, ID, and shared-user filtering for existing callers.
func (s *AuthHTTPStore) ListWorkspaces(ctx context.Context, orgID string, options *GetWorkspacesOptions) ([]entity.Workspace, error) {
	if options == nil {
		options = &GetWorkspacesOptions{}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	var workspaces []entity.Workspace
	pageToken := ""
	for {
		response, err := s.DevPlane().Organizations.ListOrganizationComputeResources(ctx, connect.NewRequest(&devplanev1.ListOrganizationComputeResourcesRequest{
			OrganizationId: orgID,
			PageParams:     &devplanev1.PageParams{PageSize: maxEnvironmentPageSize, PageToken: pageToken},
			Options: &devplanev1.ListOrganizationComputeResourcesOptions{
				Type:         devplanev1.ComputeResourceType_COMPUTE_RESOURCE_TYPE_ENVIRONMENT,
				OrderOptions: &devplanev1.OrderOptions{Ordering: proto.String("desc")},
				EnvironmentOptions: &devplanev1.ListEnvironmentAttachedDataOptions{
					Instance: true, InstanceType: true, Tasks: true, HealthChecks: true, SshAccess: true,
					SysUsers: !options.Lite,
				},
			},
		}))
		if err != nil {
			return nil, breverrors.WrapAndTrace(err)
		}
		for _, item := range response.Msg.GetItems() {
			env := item.GetEnvironment()
			if env == nil || options.Name != "" && env.GetName() != options.Name && env.GetEnvironmentId() != options.Name {
				continue
			}
			ws := environment.AsWorkspace(env)
			if options.UserID == "" || ws.CanShow(options.UserID) {
				workspaces = append(workspaces, ws)
			}
		}
		pageToken = response.Msg.GetNextPageToken()
		if pageToken == "" {
			return workspaces, nil
		}
	}
}

// GetWorkspace reads the environment and the fields needed by shell and open.
func (s *AuthHTTPStore) GetWorkspace(workspaceID string) (*entity.Workspace, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := s.DevPlane().Environments.GetEnvironment(ctx, connect.NewRequest(&devplanev1.GetEnvironmentRequest{
		EnvironmentId: workspaceID,
		AttachedDataOptions: &devplanev1.GetEnvironmentAttachedDataOptions{
			Instance: true, InstanceType: true, Tasks: true, HealthChecks: true, SshAccess: true, SysUsers: true,
		},
	}))
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}
	env := res.Msg.GetEnvironment()
	if !environment.IsWorkspace(env, time.Now()) {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("instance not found"))
	}
	ws := environment.AsWorkspace(env)
	return &ws, nil
}
