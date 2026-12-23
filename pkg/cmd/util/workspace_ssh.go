package util

import (
	"context"
	"fmt"
	"time"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"

	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
)

type WorkspaceSSHStore interface {
	DevPlane() *store.DevPlaneClient
}

// ResolveWorkspaceSSHTarget treats --host as a no-op when normal SSH already reaches the VM.
// The returned host mode also controls shell's container-specific command handling.
func ResolveWorkspaceSSHTarget(sstore WorkspaceSSHStore, workspace entity.Workspace, host bool) (string, bool, error) {
	alias := string(workspace.GetLocalIdentifier())
	if !host {
		return alias, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	response, err := sstore.DevPlane().Environments.GetEnvironment(ctx, connect.NewRequest(&devplanev1.GetEnvironmentRequest{
		EnvironmentId: workspace.ID,
		AttachedDataOptions: &devplanev1.GetEnvironmentAttachedDataOptions{
			InstanceType: true,
		},
	}))
	if err != nil {
		return "", false, breverrors.WrapAndTrace(err)
	}
	if response == nil || response.Msg == nil || response.Msg.GetEnvironment() == nil {
		return "", false, fmt.Errorf("cannot resolve --host for %s: empty environment response", workspace.Name)
	}
	environment := response.Msg.GetEnvironment()
	build := environment.GetBuild()
	if !environment.GetInstanceType().GetIsContainer() && build.GetContainer() == nil && build.GetVerb() == nil {
		return alias, false, nil
	}
	return string(workspace.GetHostIdentifier()), true, nil
}
