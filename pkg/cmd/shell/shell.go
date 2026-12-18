package shell

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"

	nodev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"

	"github.com/brevdev/brev-cli/pkg/analytics"
	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/cmd/completions"
	"github.com/brevdev/brev-cli/pkg/cmd/hello"
	"github.com/brevdev/brev-cli/pkg/cmd/refresh"
	"github.com/brevdev/brev-cli/pkg/cmd/util"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/spf13/cobra"
)

var (
	openLong    = "[command in beta] This will shell in to your instance"
	openExample = `  # SSH into an instance by name or ID
  brev shell instance_id_or_name
  brev shell my-instance

  # Create a GPU instance and SSH into it
  brev shell $(brev create my-instance)

  # Create with specific GPU and connect
  brev shell $(brev search --gpu-name A100 | brev create ml-box --stdin)

  # SSH into the host machine instead of the container
  brev shell my-instance --host

  # For non-interactive command execution, use 'brev exec':
  brev exec my-instance "nvidia-smi"`
)

type ShellStore interface {
	util.GetWorkspaceByNameOrIDErrStore
	refresh.RefreshStore
	GetOrganizations(options *store.GetOrganizationsOptions) ([]entity.Organization, error)
	GetWorkspaces(organizationID string, options *store.GetWorkspacesOptions) ([]entity.Workspace, error)
	GetWorkspace(workspaceID string) (*entity.Workspace, error)
	GetAccessToken() (string, error)
}

func NewCmdShell(t *terminal.Terminal, store ShellStore, noLoginStartStore ShellStore) *cobra.Command {
	var host bool
	cmd := &cobra.Command{
		Annotations:           map[string]string{"access": ""},
		Use:                   "shell <instance>",
		Aliases:               []string{"ssh"},
		DisableFlagsInUseLine: true,
		Short:                 "[beta] Open a shell in your instance",
		Long:                  openLong,
		Example:               openExample,
		Args:                  cobra.ExactArgs(1),
		ValidArgsFunction:     completions.GetAllWorkspaceNameCompletionHandler(noLoginStartStore, t),
		RunE: func(cmd *cobra.Command, args []string) error {
			instanceName := args[0]
			err := runShellCommand(t, store, instanceName, host)
			if err != nil {
				return breverrors.WrapAndTrace(err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&host, "host", "", false, "ssh into the host machine instead of the container")

	return cmd
}

func runShellCommand(t *terminal.Terminal, sstore ShellStore, workspaceNameOrID string, host bool) error {
	return newShellRunner(t, sstore).run(workspaceNameOrID, host)
}

// refreshResult represents an already-started SSH configuration refresh.
type refreshResult interface {
	Await() error
}

// shellRunner owns the store and side effects used by a shell invocation.
type shellRunner struct {
	refreshWorkspace func(entity.Workspace) error
	store            ShellStore
	connect          func(alias string, host, printFailureAdvice bool) error
	startRefresh     func() refreshResult
	waitForSSH       func(alias string, refresh func() error) error
	printTarget      func(alias string)
	track            func(*entity.Workspace)
}

func newShellRunner(t *terminal.Terminal, sstore ShellStore) *shellRunner {
	return &shellRunner{
		refreshWorkspace: func(workspace entity.Workspace) error { return refresh.RunRefreshWorkspace(sstore, workspace) },
		store:            sstore,
		connect:          runSSHWithOptions,
		startRefresh:     func() refreshResult { return refresh.RunRefreshAsync(sstore) },
		waitForSSH: func(alias string, refreshConfig func() error) error {
			return util.WaitForSSHToBeAvailable(alias, t.NewSpinner(), refreshConfig)
		},
		printTarget: printResolvedSSHTarget,
		track:       func(w *entity.Workspace) { trackShellAnalytics(sstore, w) },
	}
}

func (r *shellRunner) run(workspaceNameOrID string, host bool) error {
	if _, err := r.store.GetAccessToken(); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	workspace, node, err := resolveShellTarget(r.store, workspaceNameOrID)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if node != nil {
		return r.shellIntoExternalNode(node)
	}

	if err := util.RequireRunning(workspace); err != nil {
		return err //nolint:wrapcheck // do not present stack trace for this error
	}

	localIdentifier := workspace.GetLocalIdentifier()
	if host {
		localIdentifier = workspace.GetHostIdentifier()
	}
	sshName := string(localIdentifier)

	r.printTarget(sshName)
	if sshErr := r.connect(sshName, host, false); sshErr == nil {
		r.track(workspace)
		return nil
	}
	_, _ = fmt.Fprintln(os.Stderr, "\nConnection failed, refreshing SSH config and retrying...")

	writeTargetConfig := func() error {
		return r.refreshWorkspace(*workspace)
	}
	if err := writeTargetConfig(); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	r.printTarget(sshName)
	if err := r.waitForSSH(sshName, writeTargetConfig); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if err := r.connect(sshName, host, true); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	r.track(workspace)

	return nil
}

func resolveShellTarget(sstore ShellStore, nameOrID string) (*entity.Workspace, *nodev1.ExternalNode, error) {
	if ws, idErr := sstore.GetWorkspace(nameOrID); idErr == nil {
		visible, err := shellWorkspaceVisible(sstore, ws)
		if err != nil {
			return nil, nil, breverrors.WrapAndTrace(err)
		}
		if visible {
			return ws, nil, nil
		}
	} else if !store.IsNetworkErrorWithStatus(idErr, []int{http.StatusNotFound}) {
		return nil, nil, breverrors.WrapAndTrace(idErr)
	}

	org, err := sstore.GetActiveOrganizationOrDefault()
	if err != nil {
		return nil, nil, breverrors.WrapAndTrace(err)
	}

	ws, found, err := findShellWorkspaceByNameLite(sstore, org.ID, nameOrID)
	if err != nil {
		return nil, nil, breverrors.WrapAndTrace(err)
	}
	if found {
		full, err := sstore.GetWorkspace(ws.ID)
		if err != nil {
			return nil, nil, breverrors.WrapAndTrace(err)
		}
		return full, nil, nil
	}

	nodeResult, err := util.FindExternalNode(sstore, nameOrID)
	if err != nil {
		return nil, nil, breverrors.WrapAndTrace(err)
	}
	if nodeResult == nil {
		return nil, nil, breverrors.NewValidationError(fmt.Sprintf(
			"instance or Brev Connect machine with id/name %q not found", nameOrID))
	}
	return nil, nodeResult, nil
}

func shellWorkspaceVisible(sstore ShellStore, workspace *entity.Workspace) (bool, error) {
	org, err := sstore.GetActiveOrganizationOrDefault()
	if err != nil {
		return false, breverrors.WrapAndTrace(err)
	}
	if workspace.OrganizationID != org.ID {
		return false, nil
	}
	if auth.IsAPIKeyAuthStore(sstore) {
		return true, nil
	}
	user, err := sstore.GetCurrentUser()
	if err != nil {
		return false, breverrors.WrapAndTrace(err)
	}
	return workspace.CanShow(user.ID), nil
}

func findShellWorkspaceByNameLite(sstore ShellStore, orgID, nameOrID string) (*entity.Workspace, bool, error) {
	options := &store.GetWorkspacesOptions{Name: nameOrID, Lite: true}
	if !auth.IsAPIKeyAuthStore(sstore) {
		user, err := sstore.GetCurrentUser()
		if err != nil {
			return nil, false, breverrors.WrapAndTrace(err)
		}
		options.UserID = user.ID
	}
	workspaces, err := sstore.GetWorkspaces(orgID, options)
	if err != nil {
		return nil, false, breverrors.WrapAndTrace(err)
	}
	if len(workspaces) == 0 {
		return nil, false, nil
	}
	if auth.IsAPIKeyAuthStore(sstore) && len(workspaces) > 1 {
		workspaces = store.FilterNonFailedWorkspaces(workspaces)
		if len(workspaces) == 0 {
			return nil, false, breverrors.NewValidationError(fmt.Sprintf("instance with id/name %s is a failed workspace", nameOrID))
		}
		if len(workspaces) > 1 {
			return nil, false, breverrors.NewValidationError(fmt.Sprintf("multiple instances found with name %s", nameOrID))
		}
	}
	return &workspaces[0], true, nil
}

func trackShellAnalytics(sstore ShellStore, workspace *entity.Workspace) {
	userID := ""
	user, err := sstore.GetCurrentUser()
	if err != nil {
		userID = workspace.CreatedByUserID
	} else {
		userID = user.ID
	}
	data := analytics.EventData{
		EventName: "Brev Shell",
		UserID:    userID,
		Properties: map[string]string{
			"instanceId": workspace.ID,
		},
	}
	_ = analytics.TrackEvent(data)
}

func (r *shellRunner) refreshSSHConfig() error {
	pendingRefresh := r.startRefresh()
	return breverrors.WrapAndTrace(pendingRefresh.Await())
}

func (r *shellRunner) shellIntoExternalNode(node *nodev1.ExternalNode) error {
	info, err := util.ResolveExternalNodeSSH(r.store, node)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	alias := info.SSHAlias()
	r.printTarget(alias)
	err = r.connect(alias, true, false)
	if err == nil {
		return nil
	}

	_, _ = fmt.Fprintln(os.Stderr, "\nConnection failed, refreshing SSH config and retrying...")
	if err := r.refreshSSHConfig(); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	r.printTarget(alias)
	return r.connect(alias, true, false)
}

func runSSHWithOptions(sshAlias string, host bool, printFailureAdvice bool) error {
	sshAgentEval := `if [ -z "$SSH_AUTH_SOCK" ]; then eval $(ssh-agent -s) > /dev/null; fi`
	var cmd string
	if host {
		cmd = fmt.Sprintf("%s && ssh -o ConnectTimeout=5 %s", sshAgentEval, sshAlias)
	} else {
		// SSH into VM and respect container WORKDIR if containerized, otherwise use default directory
		cmd = fmt.Sprintf("%s && ssh -t -o ConnectTimeout=5 %s 'DIR=$(readlink -f /proc/1/cwd 2>/dev/null || pwd); cd \"$DIR\" || echo \"Warning: Could not access container directory\" >&2; exec -l ${SHELL:-/bin/sh}'", sshAgentEval, sshAlias)
	}

	var stderrBuf bytes.Buffer
	sshCmd := exec.Command("bash", "-c", cmd) //nolint:gosec //cmd is user input
	sshCmd.Stderr = io.MultiWriter(os.Stderr, &stderrBuf)
	sshCmd.Stdout = os.Stdout
	sshCmd.Stdin = os.Stdin

	err := hello.SetHasRunShell(true)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	err = sshCmd.Run()
	if err != nil {
		if !printFailureAdvice {
			return breverrors.WrapAndTrace(err)
		}
		stderrStr := stderrBuf.String()
		if strings.Contains(stderrStr, "unix_listener") || strings.Contains(stderrStr, "path too long") {
			fmt.Fprintf(os.Stderr, "\nbrev shell failed: SSH ControlPath socket path is too long for this system.\n")
			fmt.Fprintf(os.Stderr, "Fix: run 'brev refresh' to regenerate your SSH config with the updated ControlPath.\n")
		} else {
			fmt.Fprintf(os.Stderr, "\nbrev shell failed. If the above SSH error is unclear, try running 'brev refresh' and reconnecting.\n")
		}
		return breverrors.WrapAndTrace(err)
	}
	return nil
}

func printResolvedSSHTarget(sshAlias string) {
	output, err := exec.Command("ssh", "-G", sshAlias).Output() //nolint:gosec // alias is the same internal SSH target passed to ssh
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "Resolved SSH target: unavailable:", err)
		return
	}

	var user, hostname, port, proxyCommand string
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		key, value, found := strings.Cut(scanner.Text(), " ")
		if !found {
			continue
		}
		switch key {
		case "user":
			user = value
		case "hostname":
			hostname = value
		case "port":
			port = value
		case "proxycommand":
			proxyCommand = value
		}
	}

	if hostname == "" {
		_, _ = fmt.Fprintln(os.Stderr, "Resolved SSH target: unavailable")
		return
	}

	target := hostname
	if user != "" {
		target = user + "@" + target
	}
	if port != "" {
		target += ":" + port
	}
	if proxyCommand != "" && proxyCommand != "none" {
		target += " via " + proxyCommand
	}
	_, _ = fmt.Fprintln(os.Stderr, "Resolved SSH target:", target)
}
