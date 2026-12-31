// Package stop is for stopping Brev workspaces
package stop

import (
	"context"
	"fmt"

	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/cmd/completions"
	"github.com/brevdev/brev-cli/pkg/cmd/util"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/hashicorp/go-multierror"
	"github.com/spf13/cobra"
)

var (
	stopLong    = "Stop a Brev machine that's in a running state"
	stopExample = "brev stop <ws_name>...\nbrev stop --all\necho instance-name | brev stop"
)

type StopStore interface {
	completions.CompletionStore
	util.GetWorkspaceByNameOrIDErrStore
	StopWorkspace(ctx context.Context, workspaceID string) error
	GetCurrentUser() (*entity.User, error)
	IsWorkspace() (bool, error)
	GetWorkspaces(organizationID string, options *store.GetWorkspacesOptions) ([]entity.Workspace, error)
	GetCurrentWorkspaceID() (string, error)
}

func NewCmdStop(t *terminal.Terminal, loginStopStore StopStore, noLoginStopStore StopStore) *cobra.Command {
	var all bool

	cmd := &cobra.Command{
		Annotations:           map[string]string{"provider-dependent": ""},
		Use:                   "stop",
		DisableFlagsInUseLine: true,
		Short:                 "Stop an instance if it's running",
		Long:                  stopLong,
		Example:               stopExample,
		// Args:                  cmderrors.TransformToValidationError(cobra.ExactArgs()),
		ValidArgsFunction: completions.GetAllWorkspaceNameCompletionHandler(noLoginStopStore, t),
		RunE: func(cmd *cobra.Command, args []string) error {
			piped := util.IsStdoutPiped()
			if all {
				return stopAllWorkspaces(cmd.Context(), t, loginStopStore, piped)
			} else {
				names, err := util.GetInstanceNames(args)
				if err != nil {
					return breverrors.WrapAndTrace(err)
				}
				var allErr error
				var stoppedNames []string
				for _, name := range names {
					err := stopWorkspace(cmd.Context(), name, t, loginStopStore, piped)
					if err != nil {
						allErr = multierror.Append(allErr, err)
					} else {
						stoppedNames = append(stoppedNames, name)
					}
				}
				if allErr != nil {
					return breverrors.WrapAndTrace(allErr)
				}
				// Only output names for piping if all succeeded
				if piped {
					for _, name := range stoppedNames {
						fmt.Println(name)
					}
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "stop all instances")

	return cmd
}

func stopAllWorkspaces(ctx context.Context, t *terminal.Terminal, stopStore StopStore, piped bool) error {
	org, err := stopStore.GetActiveOrganizationOrDefault()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	var workspaces []entity.Workspace
	if auth.IsAPIKeyAuthStore(stopStore) {
		workspaces, err = stopStore.GetWorkspaces(org.ID, nil)
	} else {
		user, userErr := stopStore.GetCurrentUser()
		if userErr != nil {
			return breverrors.WrapAndTrace(userErr)
		}
		workspaces, err = stopStore.GetWorkspaces(org.ID, &store.GetWorkspacesOptions{UserID: user.ID})
	}
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if !piped {
		t.Vprintf("Turning off all of your instances")
	}
	var stoppedNames []string
	for _, v := range workspaces {
		if v.Status == entity.Running {
			if err := validateWorkspaceStoppable(&v); err != nil {
				if !piped {
					t.Vprintf("%s", t.Yellow("\n%s skipped (does not support stop)", v.Name))
				}
				continue
			}
			if err := stopStore.StopWorkspace(ctx, v.ID); err != nil {
				return breverrors.WrapAndTrace(err)
			}
			stoppedNames = append(stoppedNames, v.Name)
			if !piped {
				t.Vprintf("%s", t.Green("\nStopping %s", v.Name))
			}
		}
	}
	// Output names for piping to next command
	if piped {
		for _, name := range stoppedNames {
			fmt.Println(name)
		}
	}
	return nil
}

func stopWorkspace(ctx context.Context, workspaceName string, t *terminal.Terminal, stopStore StopStore, piped bool) error {
	var workspaceID string

	if workspaceName == "self" {
		wsID, err2 := stopStore.GetCurrentWorkspaceID()
		if err2 != nil {
			if !piped {
				t.Vprintf("\n Error: %s", t.Red(err2.Error()))
			}
			return breverrors.WrapAndTrace(err2)
		}
		workspaceID = wsID
	} else {
		workspace, err := util.GetUserWorkspaceByNameOrIDErr(stopStore, workspaceName)
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}
		if err = validateWorkspaceStoppable(workspace); err != nil {
			return err
		}
		// The status comes from the VM, so a stopped instance needs no stop request.
		// Sending one anyway fails on providers like Crusoe after a failed start.
		if workspace.Status == entity.Stopped {
			if !piped {
				t.Vprintf("%s", t.Yellow("Instance "+workspaceName+" is already stopped.\n"))
			}
			return nil
		}
		workspaceID = workspace.ID
	}

	if err := stopStore.StopWorkspace(ctx, workspaceID); err != nil {
		return breverrors.WrapAndTrace(err)
	} else if !piped {
		if workspaceName == "self" {
			t.Vprintf("%s", t.Green("Stopping this instance\n")+
				"Note: this can take a few seconds. Run 'brev ls' to check status\n")
		} else {
			t.Vprintf("%s", t.Green("Stopping instance "+workspaceName+".\n")+
				"Note: this can take a few seconds. Run 'brev ls' to check status\n")
		}
	}

	return nil
}

func validateWorkspaceStoppable(workspace *entity.Workspace) error {
	if workspace.InstanceTypeInfo != nil && workspace.InstanceTypeInfo.Stoppable {
		return nil
	}
	return breverrors.NewValidationError(fmt.Sprintf(
		"instance %q does not support stop.",
		workspace.Name))
}
