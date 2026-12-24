package shell

import (
	"os"
	"path/filepath"
	"testing"

	nodev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"

	"github.com/brevdev/brev-cli/pkg/cmd/util"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func strPtr(s string) *string { return &s }

func TestResolveExternalNodeSSH_BuildsCorrectInfo(t *testing.T) {
	node := &nodev1.ExternalNode{
		Name: "My GPU Box",
		SshAccess: []*nodev1.SSHAccess{
			{UserId: "user_1", LinuxUser: "ec2-user", PortId: "port_1"},
		},
		Ports: []*nodev1.Port{
			{
				PortId:     "port_1",
				Protocol:   nodev1.PortProtocol_PORT_PROTOCOL_TCP,
				PortNumber: 41920,
				ServerPort: 22,
				Hostname:   strPtr("10.0.0.5"),
			},
		},
	}

	entry := util.ResolveNodeSSHEntry("user_1", node)
	if entry == nil {
		t.Fatal("expected non-nil entry")
	}

	// Build ExternalNodeSSHInfo the same way ResolveExternalNodeSSH does.
	info := &util.ExternalNodeSSHInfo{
		Node:      node,
		LinuxUser: entry.User,
		Hostname:  entry.Hostname,
		Port:      entry.Port,
	}

	// SSHTarget — used by copy/open/port-forward
	if got := info.SSHTarget(); got != "ec2-user@10.0.0.5" {
		t.Errorf("SSHTarget() = %q, want %q", got, "ec2-user@10.0.0.5")
	}

	// SSHAlias — used by SSH config-based commands (open, copy, port-forward)
	if got := info.SSHAlias(); got != "my-gpu-box" {
		t.Errorf("SSHAlias() = %q, want %q", got, "my-gpu-box")
	}

	// HomePath — used by open to set the remote directory
	if got := info.HomePath(); got != "/home/ec2-user" {
		t.Errorf("HomePath() = %q, want %q", got, "/home/ec2-user")
	}

	// Port — copy/open/port-forward resolve the remote endpoint with this
	if info.Port != 41920 {
		t.Errorf("Port = %d, want 41920", info.Port)
	}
}

func TestResolveExternalNodeSSH_NoAccess(t *testing.T) {
	node := &nodev1.ExternalNode{
		Name: "locked-box",
		SshAccess: []*nodev1.SSHAccess{
			{UserId: "other_user", LinuxUser: "root"},
		},
		Ports: []*nodev1.Port{
			{Protocol: nodev1.PortProtocol_PORT_PROTOCOL_SSH, ServerPort: 22, Hostname: strPtr("10.0.0.1")},
		},
	}

	entry := util.ResolveNodeSSHEntry("user_1", node)
	if entry != nil {
		t.Errorf("expected nil for user without access, got %+v", entry)
	}
}

func TestResolveExternalNodeSSH_NoPorts(t *testing.T) {
	node := &nodev1.ExternalNode{
		Name: "no-ports",
		SshAccess: []*nodev1.SSHAccess{
			{UserId: "user_1", LinuxUser: "ubuntu", PortId: "port_missing"},
		},
		Ports: nil,
	}

	entry := util.ResolveNodeSSHEntry("user_1", node)
	if entry != nil {
		t.Errorf("expected nil for node without ports, got %+v", entry)
	}
}

type keyOnlyShellStore struct {
	ShellStore
	privateKeyPath string
}

func (s keyOnlyShellStore) GetPrivateKeyPath() (string, error) { return s.privateKeyPath, nil }

func TestConnectWithExistingConfig_DoesNotConnectWithoutBrevEntry(t *testing.T) {
	dir := t.TempDir()
	connectionsFile := filepath.Join(dir, "connections")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-G\" ]; then\n" +
		"echo 'user localuser'; echo 'hostname nemotron'; echo 'port 22'; echo 'identityfile ~/.ssh/id_rsa'\n" +
		"exit 0\n" +
		"fi\n" +
		"echo connected >> " + connectionsFile + "\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	store := keyOnlyShellStore{privateKeyPath: filepath.Join(dir, ".brev", "brev.pem")}

	assert.False(t, newShellRunner(terminal.New(), store).connectWithExistingConfig("nemotron", false))
	assert.NoFileExists(t, connectionsFile, "a name with no Brev entry must not be connected to")
}
