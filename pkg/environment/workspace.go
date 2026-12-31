package environment

import (
	"time"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"

	"github.com/brevdev/brev-cli/pkg/entity"
)

const workspaceWithoutInstanceWindow = 24 * time.Hour

// IsWorkspace matches the single-workspace lookup's visibility for environments
// that have yet to acquire instance resources.
func IsWorkspace(env *devplanev1.Environment, now time.Time) bool {
	if env.GetEnvironmentId() == "" {
		return false
	}
	if _, launchable := env.GetLabels()["launchable"]; launchable {
		return false
	}
	if env.GetInstance() != nil {
		return true
	}
	for _, task := range env.GetTasks() {
		switch task.GetName() {
		case "environment-build", "environment-provision", "start-environment-instance":
			switch task.GetStatus() {
			case "waiting", "running", "failed":
				return true
			}
		}
	}
	created := env.GetCreateTime()
	return created != nil && now.Sub(created.AsTime()) <= workspaceWithoutInstanceWindow
}

// AsWorkspace maps the environment attachments used by the CLI's workspace commands.
//
// TODO(BRE2-1882): Migrate CLI commands to Environment and retire the Workspace model.
func AsWorkspace(env *devplanev1.Environment) entity.Workspace {
	labels := env.GetLabels()
	orgID := labels["organizationId"]
	if orgID == "" {
		orgID = env.GetNamespace()
	}
	instance := env.GetInstance()
	instanceType := env.GetInstanceType()
	if instanceType == nil {
		instanceType = instance.GetInstanceTypeInfo()
	}

	ws := entity.Workspace{
		ID:              env.GetEnvironmentId(),
		Name:            env.GetName(),
		OrganizationID:  orgID,
		CreatedByUserID: labels["userId"],
		Status:          Display(env),
		BuildStatus:     BuildStatusFromTasks(env.GetTasks()),
		StatusMessage:   FailureMessage(env),
		HealthStatus:    workspaceHealth(env.GetHealthChecks()),
		InstanceType:    instanceType.GetType(),
	}
	if instanceType != nil {
		ws.InstanceTypeInfo = &entity.InstanceTypeInfo{Stoppable: instanceType.GetStoppable()}
	}
	if ws.InstanceType == "" {
		ws.InstanceType = instance.GetInstanceType()
	}
	if ws.InstanceType == "" {
		ws.InstanceType = env.GetProvision().GetCreateInstanceRequest().GetInstanceType()
	}
	ws.WorkspaceClassID = workspaceClass(ws.InstanceType)

	seen := map[string]bool{ws.CreatedByUserID: true, "": true}
	for _, access := range env.GetSshAccess() {
		if id := access.GetUserId(); !seen[id] {
			ws.AdditionalUsers = append(ws.AdditionalUsers, id)
			seen[id] = true
		}
	}

	ws.DNS = instance.GetPublicDns()
	if ws.DNS == "" {
		ws.DNS = instance.GetHostname()
	}
	ws.HostSSHUser, ws.HostSSHPort = instance.GetSshUser(), int(instance.GetSshPort())
	for _, user := range env.GetSysUsers() {
		if user.GetUserType() == devplanev1.UserType_USER_TYPE_HOST {
			ws.HostSSHUser = user.GetUsername()
			ws.HostSSHPort = int(user.GetPort())
			ws.HostSSHProxyHostname = user.GetSshProxyHostname()
			break
		}
	}

	// VM SSH uses the host account. A container account overrides the normal
	// target while preserving the host alias.
	ws.SSHUser, ws.SSHPort, ws.SSHProxyHostname = ws.HostSSHUser, ws.HostSSHPort, ws.HostSSHProxyHostname
	for _, user := range env.GetSysUsers() {
		if user.GetUserType() == devplanev1.UserType_USER_TYPE_CONTAINER {
			ws.SSHUser = user.GetUsername()
			ws.SSHPort = int(user.GetPort())
			ws.SSHProxyHostname = user.GetSshProxyHostname()
			break
		}
	}

	return ws
}

func workspaceHealth(checks []*devplanev1.HealthCheck) string {
	health := entity.Unavailable
	for _, check := range checks {
		switch check.GetLabels()["name"] {
		case "host-ssh", "container-ssh", "gpu-driver", "docker-compose":
			switch check.GetStatus() {
			case "unhealthy":
				return entity.Unhealthy
			case "healthy":
				health = entity.Healthy
			}
		}
	}
	return health
}

func workspaceClass(instanceType string) string {
	switch instanceType {
	case "t2.micro":
		return "1x1"
	case "t3.small", "t3a.small":
		return "2x2"
	case "t3.medium", "t3a.medium", "t4g.small":
		return "2x4"
	case "t3.large", "t3a.large", "t4g.large":
		return "2x8"
	case "t3.xlarge", "t3a.xlarge", "t4g.xlarge":
		return "4x16"
	case "t3.2xlarge", "t3a.2xlarge", "t4g.2xlarge":
		return "8x32"
	case "c5.4xlarge", "a1.4xlarge":
		return "16x32"
	default:
		return ""
	}
}
