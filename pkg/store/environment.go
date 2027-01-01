package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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

// ErrCreateOutcomeUnknown means the request may have been accepted without a usable response.
var ErrCreateOutcomeUnknown = errors.New("create outcome unknown")

// CreateCloudWorkspace submits a workspace with an explicit instance type and
// cloud credential to DevPlane's public listener.
func (s *AuthHTTPStore) CreateCloudWorkspace(ctx context.Context, orgID string, options *CreateWorkspacesOptions) (*entity.Workspace, error) {
	request, err := workspaceCreateRequest(orgID, options)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	response, err := s.DevPlane().Environments.CreateEnvironment(ctx, connect.NewRequest(request))
	if err != nil {
		switch connect.CodeOf(err) {
		case connect.CodeCanceled, connect.CodeDeadlineExceeded, connect.CodeUnavailable, connect.CodeUnknown, connect.CodeInternal, connect.CodeDataLoss:
			return nil, fmt.Errorf("%w: %w", ErrCreateOutcomeUnknown, err)
		}
		return nil, breverrors.WrapAndTrace(err)
	}
	env := response.Msg.GetEnvironment()
	if env.GetEnvironmentId() == "" {
		return nil, fmt.Errorf("%w: DevPlane returned no environment ID", ErrCreateOutcomeUnknown)
	}

	instanceType := env.GetProvision().GetCreateInstanceRequest().GetInstanceType()
	if instanceType == "" {
		instanceType = options.InstanceType
	}
	return &entity.Workspace{
		ID:           env.GetEnvironmentId(),
		Name:         env.GetName(),
		InstanceType: instanceType,
		Status:       environment.Display(env),
	}, nil
}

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

func workspaceCreateRequest(orgID string, options *CreateWorkspacesOptions) (*devplanev1.CreateEnvironmentRequest, error) {
	if options == nil {
		return nil, fmt.Errorf("workspace options are required")
	}
	request := &devplanev1.CreateEnvironmentRequest{
		Name:            options.Name,
		Namespace:       orgID,
		ShouldProvision: proto.Bool(true),
		Provision: &devplanev1.EnvironmentProvision{
			Directive: &devplanev1.EnvironmentProvision_CreateInstanceRequest{
				CreateInstanceRequest: &devplanev1.CreateInstanceRequest{
					CloudCredId:  options.CloudCredID,
					InstanceType: options.InstanceType,
					Location:     options.Location,
					SubLocation:  options.SubLocation,
					DiskSize:     options.DiskStorage,
				},
			},
		},
		Build:             workspaceCreateBuild(options),
		ApplicationConfig: &devplanev1.EnvironmentApplicationConfig{},
	}
	for _, name := range slices.Sorted(maps.Keys(options.PortMappings)) {
		request.ApplicationConfig.Ports = append(request.ApplicationConfig.Ports, &devplanev1.EnvironmentApplicationPort{
			Name: name,
			Port: options.PortMappings[name],
		})
	}
	for _, rule := range options.FirewallRules {
		request.FirewallRules = append(request.FirewallRules, &devplanev1.EnvironmentFirewallRule{
			Port: rule.Port, AllowedIps: rule.AllowedIPs, ClientIps: rule.ClientIPs,
		})
	}

	if launchable := options.LaunchableConfig; launchable != nil {
		if launchable.ID == "" {
			return nil, fmt.Errorf("launchable ID is required")
		}
		// The public API accepts this label and derives the remaining Launchable
		// metadata and coupon from the stored definition.
		request.Labels = map[string]string{"launchableId": launchable.ID}
		for _, binding := range launchable.ParameterBindings {
			mapped := &devplanev1.ParameterBinding{Name: binding.Name}
			if secret := binding.ManagedSecret; secret != nil {
				if binding.Value != "" || secret.SecretID == "" {
					return nil, fmt.Errorf("invalid managed secret binding for %q", binding.Name)
				}
				ref := &devplanev1.ManagedSecretReference{}
				ref.SetSecretId(secret.SecretID)
				ref.SetVersionId(secret.VersionID)
				mapped.SetManagedSecret(ref)
			} else {
				mapped.SetValue(binding.Value)
			}
			request.ParameterBindings = append(request.ParameterBindings, mapped)
		}
	}
	if options.LaunchableConfig == nil {
		request.Provision.GetCreateInstanceRequest().ImageId = options.BaseImage
	}
	return request, nil
}

func workspaceCreateBuild(options *CreateWorkspacesOptions) *devplanev1.EnvironmentBuild {
	build := &devplanev1.EnvironmentBuild{}
	switch {
	case options.VMBuild != nil:
		vm := options.VMBuild
		build.Vm = &devplanev1.VMBuild{JupyterInstall: vm.ForceJupyterInstall}
		if vm.LifeCycleScriptAttr != nil {
			build.Vm.OnCreateScript = &devplanev1.LifecycleScriptAttrs{Script: vm.LifeCycleScriptAttr.Script}
		}
		if vm.K8s != nil {
			build.Vm.K8S = &devplanev1.K8SConfig{
				IsDisabled: vm.K8s.IsDisabled, IsDashboardEnabled: vm.K8s.IsDashboardEnabled,
			}
		}
	case options.CustomContainer != nil:
		container := options.CustomContainer
		build.Container = &devplanev1.ContainerBuild{
			BaseImage: container.ContainerURL, Entrypoint: strings.Fields(container.EntryPoint),
		}
		if container.Registry != nil {
			build.Container.Registry = workspaceRegistry(container.Registry)
		}
	case options.DockerCompose != nil:
		compose := options.DockerCompose
		build.DockerCompose = &devplanev1.DockerComposeBuild{
			FileUrl: compose.FileURL, YamlString: compose.YamlString, JupyterInstall: compose.JupyterInstall,
			EnvironmentVariables: compose.EnvironmentVariables,
		}
		for _, registry := range compose.Registries {
			if registry != nil {
				build.DockerCompose.Registries = append(build.DockerCompose.Registries, workspaceRegistry(registry))
			}
		}
	}
	for _, file := range options.Files {
		build.Files = append(build.Files, &devplanev1.AddFile{FileUrl: file.URL, FileDirectory: file.Path})
	}
	return build
}

func workspaceRegistry(registry *Registry) *devplanev1.Registry {
	return &devplanev1.Registry{Url: registry.Url, Username: registry.Username, Password: registry.Password}
}
