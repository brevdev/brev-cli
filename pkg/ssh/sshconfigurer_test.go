package ssh

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/template"
	"time"

	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/google/go-cmp/cmp"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var somePlainWorkspaces = []entity.Workspace{
	{
		ID:               "test-id-1",
		Name:             "testName1",
		OrganizationID:   "oi",
		WorkspaceClassID: "wci",
		CreatedByUserID:  "cui",
		DNS:              "test1-dns-org.brev.sh",
		Status:           entity.Running,
		Password:         "sdfal",
		GitRepo:          "gitrepo",
		SSHUser:          "ubuntu",
	},
	{
		ID:               "test-id-2",
		Name:             "testName2",
		OrganizationID:   "oi",
		WorkspaceClassID: "wci",
		CreatedByUserID:  "cui",
		DNS:              "test2-dns-org.brev.sh",
		Status:           entity.Running,
		Password:         "sdfal",
		GitRepo:          "gitrepo",
		SSHUser:          "ubuntu",
	},
}

type DummyStore struct{}

type DummySSHConfigurerV2Store struct{}

type noHomeSSHConfigurerV2Store struct {
	DummySSHConfigurerV2Store
}

func (noHomeSSHConfigurerV2Store) GetPrivateKeyPath() (string, error) {
	return "/custom/brev-home/brev.pem", nil
}

func (noHomeSSHConfigurerV2Store) UserHomeDir() (string, error) {
	return "", errors.New("UserHomeDir should not be needed to locate Brev certificate files")
}

func (d DummySSHConfigurerV2Store) GetWSLHostUserSSHConfigPath() (string, error) {
	return "", nil
}

func (d DummySSHConfigurerV2Store) OverrideWriteSSHConfig(_ string) error {
	return nil
}

func (d DummySSHConfigurerV2Store) WriteBrevSSHConfig(_ string) error {
	return nil
}

func (d DummySSHConfigurerV2Store) GetUserSSHConfig() (string, error) {
	return "", nil
}

func (d DummySSHConfigurerV2Store) WriteUserSSHConfig(_ string) error {
	return nil
}

func (d DummySSHConfigurerV2Store) GetPrivateKeyPath() (string, error) {
	return "/my/priv/key.pem", nil
}

func (d DummySSHConfigurerV2Store) GetUserSSHConfigPath() (string, error) {
	return "/my/user/config", nil
}

func (d DummySSHConfigurerV2Store) GetBrevSSHConfigPath() (string, error) {
	return "/my/brev/config", nil
}

func (d DummySSHConfigurerV2Store) GetWindowsDir() (string, error) {
	return "", nil
}

func (d DummySSHConfigurerV2Store) WriteBrevSSHConfigWSL(_ string) error {
	return nil
}

func (d DummySSHConfigurerV2Store) FileExists(_ string) (bool, error) {
	return true, nil
}

func (d DummySSHConfigurerV2Store) GetFileAsString(_ string) (string, error) {
	return "", nil
}

// cannot use (DummySSHConfigurerV2Store literal) (value of type DummySSHConfigurerV2Store) as SSHConfigurerV2Store value in argument to NewSSHConfigurerV2: DummySSHConfigurerV2Store does not implement SSHConfigurerV2Store (missing method GetWSLHostBrevSSHConfigPath)
func (d DummySSHConfigurerV2Store) GetWSLHostBrevSSHConfigPath() (string, error) {
	return "", nil
}

// cannot use (DummySSHConfigurerV2Store literal) (value of type DummySSHConfigurerV2Store) as SSHConfigurerV2Store value in argument to NewSSHConfigurerV2: DummySSHConfigurerV2Store does not implement SSHConfigurerV2Store (missing method GetWSLUserSSHConfig)
func (d DummySSHConfigurerV2Store) GetWSLUserSSHConfig() (string, error) {
	return "", nil
}

// cannot use (DummySSHConfigurerV2Store literal) (value of type DummySSHConfigurerV2Store) as SSHConfigurerV2Store value in argument to NewSSHConfigurerV2: DummySSHConfigurerV2Store does not implement SSHConfigurerV2Store (missing method WriteWSLUserSSHConfig)
func (d DummySSHConfigurerV2Store) WriteWSLUserSSHConfig(_ string) error {
	return nil
}

func (d DummySSHConfigurerV2Store) GetBrevCloudflaredBinaryPath() (string, error) {
	return "", nil
}

func (d DummySSHConfigurerV2Store) UserHomeDir() (string, error) {
	return "/home/test-user", nil
}

func TestCreateNewSSHConfig(t *testing.T) {
	c := NewSSHConfigurerV2(DummySSHConfigurerV2Store{})
	cStr, err := c.CreateNewSSHConfig(somePlainWorkspaces, nil)

	assert.Nil(t, err)
	// sometimes vs code is not happy with the formatting
	// so if the formatting is not correct then the test will fail
	// if you run into this test failing b/c of the formatting
	// this might be why and you can try to fix it by reverting to the original
	// version of the test before vscode autoformats the config
	correct := fmt.Sprintf(`# included in /my/user/config
Host %s
  Hostname test1-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%%C
  ControlPersist 10m
  Port 22

Host %s-host
  Hostname test1-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%%C
  ControlPersist 10m
  Port 22

Host %s
  Hostname test2-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%%C
  ControlPersist 10m
  Port 22

Host %s-host
  Hostname test2-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%%C
  ControlPersist 10m
  Port 22

`, somePlainWorkspaces[0].GetLocalIdentifier(), somePlainWorkspaces[0].GetLocalIdentifier(),
		somePlainWorkspaces[1].GetLocalIdentifier(), somePlainWorkspaces[1].GetLocalIdentifier(),
	)
	assert.Equal(t, correct, cStr)

	cStr, err = c.CreateNewSSHConfig([]entity.Workspace{}, nil)
	assert.Nil(t, err)
	correct = `# included in /my/user/config
`
	assert.Equal(t, correct, cStr)
}

func TestCreateNewSSHConfig_DerivesCertPathFromBrevDirectory(t *testing.T) {
	w := entity.Workspace{
		ID:              "env-cert",
		Name:            "cert-env",
		Status:          entity.Running,
		SSHUser:         "ubuntu",
		SSHPort:         22,
		SSHHostname:     "10.0.0.1",
		SSHCertEligible: true,
		PortID:          "port-1",
	}

	c := NewSSHConfigurerV2(noHomeSSHConfigurerV2Store{})
	got, err := c.CreateNewSSHConfig([]entity.Workspace{w}, nil)
	if err != nil {
		t.Fatalf("CreateNewSSHConfig should not need UserHomeDir: %v", err)
	}
	if !strings.Contains(got, "/custom/brev-home/ssh-certs/env-cert") {
		t.Fatalf("certificate path should be rooted in the Brev directory: %s", got)
	}
}

func TestEnsureConfigHasInclude(t *testing.T) {
	c := NewSSHConfigurerV2(DummySSHConfigurerV2Store{})

	err := c.EnsureConfigHasInclude()
	assert.Nil(t, err)
	// test if ! then called
}

func TestDoesUserSSHConfigIncludeBrevConfig(t *testing.T) {
	const path = "/my/brev/config"
	const include = "Include \"/my/brev/config\""
	tests := []struct {
		name string
		conf string
		want bool
	}{
		{"missing", "", false},
		{"global", include + "\nHost unrelated\n", true},
		{"global without final newline", include, true},
		{"global with whitespace and comments", "# Host unrelated\n\n  " + include + "\r\n", true},
		{"commented include", "# " + include + "\n", false},
		{"host scoped", "Host unrelated\n  " + include + "\n", false},
		{"match scoped", "Match host unrelated\n  " + include + "\n", false},
		{"case insensitive host", "hOsT unrelated\n" + include + "\n", false},
		{"equals host", "Host=unrelated\n" + include + "\n", false},
		{"equals match", "Match=host unrelated\n" + include + "\n", false},
		{"different path", "Include \"/another/config\"\n", false},
		{"windows path", makeIncludeBrevStr(toWindowsPath(path)), true},
		{"scoped windows path", "Host unrelated\n" + makeIncludeBrevStr(toWindowsPath(path)), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, doesUserSSHConfigIncludeBrevConfig(tt.conf, path))
		})
	}
}

type includeSSHConfigurerStore struct {
	DummySSHConfigurerV2Store
	conf   string
	path   string
	writes int
}

func (s *includeSSHConfigurerStore) GetUserSSHConfig() (string, error) {
	return s.conf, nil
}

func (s *includeSSHConfigurerStore) WriteUserSSHConfig(conf string) error {
	s.conf = conf
	s.writes++
	return nil
}

func (s *includeSSHConfigurerStore) GetBrevSSHConfigPath() (string, error) {
	if s.path != "" {
		return s.path, nil
	}
	return s.DummySSHConfigurerV2Store.GetBrevSSHConfigPath()
}

func (s *includeSSHConfigurerStore) GetWSLHostBrevSSHConfigPath() (string, error) {
	return s.path, nil
}

func (s *includeSSHConfigurerStore) GetWSLUserSSHConfig() (string, error) {
	return s.conf, nil
}

func (s *includeSSHConfigurerStore) WriteWSLUserSSHConfig(conf string) error {
	return s.WriteUserSSHConfig(conf)
}

func TestEnsureWSLConfigHasInclude_RepairsScopedIncludeOnce(t *testing.T) {
	const path = "/mnt/c/Users/test/.brev/ssh_config"
	original := "Host unrelated\n  User custom\n" + makeIncludeBrevStr(toWindowsPath(path))
	s := &includeSSHConfigurerStore{conf: original, path: path}
	c := NewSSHConfigurerV2(s)
	assert.NoError(t, c.EnsureWSLConfigHasInclude())
	assert.Equal(t, makeIncludeBrevStr(toWindowsPath(path))+original, s.conf)
	assert.Equal(t, 1, s.writes)
	assert.NoError(t, c.EnsureWSLConfigHasInclude())
	assert.Equal(t, 1, s.writes)
}

func TestEnsureConfigHasInclude_RestoresSSHResolution(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is required to verify Include scope")
	}
	dir := t.TempDir()
	brevPath := filepath.Join(dir, "brev-config")
	configPath := filepath.Join(dir, "user-config")
	const alias = "brev-include-fixture"
	brevConfig := "Host " + alias + "\n  HostName gateway.example.invalid\n  Port 24361\n  User ubuntu\n  IdentitiesOnly yes\n  PasswordAuthentication no\n"
	if err := os.WriteFile(brevPath, []byte(brevConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	original := "ServerAliveInterval 7\nHost unrelated\n  User custom\n" + makeIncludeBrevStr(brevPath)
	s := &includeSSHConfigurerStore{conf: original, path: brevPath}
	c := NewSSHConfigurerV2(s)
	if err := os.WriteFile(configPath, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := exec.Command(ssh, "-F", configPath, "-G", alias).Output()
	if err != nil {
		t.Fatal(err)
	}
	assert.Contains(t, string(before), "hostname "+alias+"\n")
	assert.NoError(t, c.EnsureConfigHasInclude())
	if err := os.WriteFile(configPath, []byte(s.conf), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := exec.Command(ssh, "-F", configPath, "-G", alias).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"hostname gateway.example.invalid\n", "port 24361\n", "user ubuntu\n", "identitiesonly yes\n", "passwordauthentication no\n"} {
		assert.Contains(t, string(after), want)
	}
	other, err := exec.Command(ssh, "-F", configPath, "-G", "unrelated").Output()
	if err != nil {
		t.Fatal(err)
	}
	assert.Contains(t, string(other), "user custom\n")
	assert.Contains(t, string(other), "serveraliveinterval 7\n")
	assert.Equal(t, makeIncludeBrevStr(brevPath)+original, s.conf)
}

func TestEnsureConfigHasInclude_RepairsScopedIncludeOnce(t *testing.T) {
	const original = "# Keep custom settings\nHost unrelated\n  User custom\n  Include \"/my/brev/config\"\n"
	s := &includeSSHConfigurerStore{conf: original}
	c := NewSSHConfigurerV2(s)
	assert.NoError(t, c.EnsureConfigHasInclude())
	assert.Equal(t, makeIncludeBrevStr("/my/brev/config")+original, s.conf)
	assert.Equal(t, 1, s.writes)
	assert.NoError(t, c.EnsureConfigHasInclude())
	assert.Equal(t, 1, s.writes, "refresh must not repeatedly rewrite the user's config")
}

func TestAddIncludeToUserConfig(t *testing.T) {
	c := NewSSHConfigurerV2(DummySSHConfigurerV2Store{})
	bscp, err := c.store.GetBrevSSHConfigPath()
	if !assert.Nil(t, err) {
		return
	}

	userConf := ``
	newConf, err := AddIncludeToUserConfig(userConf, bscp)
	if !assert.Nil(t, err) {
		return
	}
	correct := `Include "/my/brev/config"
`
	assert.Equal(t, correct, newConf)

	userConf = `b;kasdfa;dsl;afd;kl
blaksdf;asdf;
`
	newConf, err = AddIncludeToUserConfig(userConf, bscp)
	if !assert.Nil(t, err) {
		return
	}
	correct = `Include "/my/brev/config"
` + userConf
	assert.Equal(t, correct, newConf)
}

func Test_makeSSHConfigEntryV2(t *testing.T) { //nolint:funlen // test
	type args struct {
		workspace             entity.Workspace
		privateKeyPath        string
		cloudflaredBinaryPath string
		runRemoteCMD          bool
	}
	tests := []struct {
		name    string
		args    args
		want    string
		wantErr bool
	}{
		// TODO: Add test cases.
		{
			name: "test separate workload and host endpoints",
			args: args{
				workspace: entity.Workspace{
					ID:               "test-id-2",
					Name:             "testName2",
					OrganizationID:   "oi",
					WorkspaceClassID: "wci",
					CreatedByUserID:  "cui",
					DNS:              "test2-dns-org.brev.sh",
					Status:           entity.Running,
					Password:         "sdfal",
					GitRepo:          "gitrepo",
					SSHPort:          20,
					SSHUser:          "ubuntu-wk",
					SSHHostname:      "skybridge.example.com",
					HostSSHPort:      2022,
					HostSSHUser:      "ubuntu-host",
					HostSSHHostname:  "203.0.113.10",
				},
				privateKeyPath: "/my/priv/key.pem",
				runRemoteCMD:   true,
			},
			want: `Host testName2
  Hostname skybridge.example.com
  IdentityFile "/my/priv/key.pem"
  User ubuntu-wk
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 20

Host testName2-host
  Hostname 203.0.113.10
  IdentityFile "/my/priv/key.pem"
  User ubuntu-host
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 2022

`,
		},
		{
			name: "test by default we use devplane user",
			args: args{
				workspace: entity.Workspace{
					ID:               "test-id-2",
					Name:             "testName2",
					OrganizationID:   "oi",
					WorkspaceClassID: "wci",
					CreatedByUserID:  "cui",
					DNS:              "test2-dns-org.brev.sh",
					Status:           entity.Running,
					Password:         "sdfal",
					GitRepo:          "gitrepo",
					SSHUser:          "ubuntu",
				},
				privateKeyPath: "/my/priv/key.pem",
				runRemoteCMD:   true,
			},
			want: `Host testName2
  Hostname test2-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

Host testName2-host
  Hostname test2-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

`,
		},
		{
			name: "test SSH port is 2022",
			args: args{
				workspace: entity.Workspace{
					ID:               "test-id-2",
					Name:             "testName2",
					OrganizationID:   "oi",
					WorkspaceClassID: "wci",
					CreatedByUserID:  "cui",
					DNS:              "test2-dns-org.brev.sh",
					Status:           entity.Running,
					Password:         "sdfal",
					GitRepo:          "gitrepo",
					SSHPort:          2022,
					SSHUser:          "ubuntu",
				},
				privateKeyPath: "/my/priv/key.pem",
				runRemoteCMD:   true,
			},
			want: `Host testName2
  Hostname test2-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 2022

Host testName2-host
  Hostname test2-dns-org.brev.sh
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

`,
		},
		{
			name: "test default ssh proxy",
			args: args{
				workspace: entity.Workspace{
					ID:                   "test-id-2",
					Name:                 "testName2",
					OrganizationID:       "oi",
					WorkspaceClassID:     "wci",
					CreatedByUserID:      "cui",
					DNS:                  "test2-dns-org.brev.sh",
					Status:               entity.Running,
					Password:             "sdfal",
					GitRepo:              "gitrepo",
					SSHProxyHostname:     "test-ssh-proxy.com",
					HostSSHProxyHostname: "test-host-proxy.com",
					SSHUser:              "ubuntu",
				},
				privateKeyPath:        "/my/priv/key.pem",
				cloudflaredBinaryPath: "/Users/tmontfort/.brev/cloudflared",
				runRemoteCMD:          true,
			},
			want: `Host testName2
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ProxyCommand /Users/tmontfort/.brev/cloudflared access ssh --hostname test-ssh-proxy.com
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m

Host testName2-host
  IdentityFile "/my/priv/key.pem"
  User ubuntu
  ProxyCommand /Users/tmontfort/.brev/cloudflared access ssh --hostname test-host-proxy.com
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m

`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := makeSSHConfigEntryV2(tt.args.workspace, tt.args.privateKeyPath, tt.args.cloudflaredBinaryPath, true, false)
			if (err != nil) != tt.wantErr {
				t.Errorf("makeSSHConfigEntryV2() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			diff := cmp.Diff(tt.want, got)
			if diff != "" {
				t.Fatalf("%s", diff)
			}
		})
	}
}

func TestSanitizeNodeName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"My GPU Box", "my-gpu-box"},
		{"my-ec2", "my-ec2"},
		{"already-clean", "already-clean"},
		{"UPPER CASE", "upper-case"},
		{"special!@#chars", "special-chars"},
		{"  leading/trailing  ", "leading-trailing"},
		{"multiple   spaces", "multiple-spaces"},
		{"", "node"},
		{"!!!!", "node"},
		{"a", "a"},
		{"node-with--double-dash", "node-with-double-dash"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := SanitizeNodeName(tt.input)
			if got != tt.want {
				t.Errorf("SanitizeNodeName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestMakeSSHConfigEntryForNode(t *testing.T) {
	entry := ExternalNodeSSHEntry{
		Alias:    "my-gpu-box",
		Hostname: "10.0.0.5",
		Port:     41920,
		User:     "ec2-user",
	}

	got, err := makeSSHConfigEntryForNode(entry, "/home/test/.brev/brev.pem", false, "/home/test/.brev")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `Host my-gpu-box
  HostName 10.0.0.5
  User ec2-user
  Port 41920
  IdentityFile "/home/test/.brev/brev.pem"
  StrictHostKeyChecking no
  UserKnownHostsFile /dev/null
  ServerAliveInterval 30
  ForwardAgent yes

`
	if got != want {
		t.Errorf("makeSSHConfigEntryForNode() mismatch:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestMakeSSHConfigEntryForNode_CertRequired(t *testing.T) {
	entry := ExternalNodeSSHEntry{
		Alias:    "my-gpu-box",
		NodeID:   "node-abc",
		PortID:   "port-xyz",
		Hostname: "10.0.0.5",
		Port:     41920,
		User:     "ec2-user",
	}

	got, err := makeSSHConfigEntryForNode(entry, "/home/test/.brev/brev.pem", true, "/home/test/.brev")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(got, "Match host my-gpu-box exec ") {
		t.Fatalf("expected Match block, got:\n%s", got)
	}
	if !strings.Contains(got, "--node node-abc") {
		t.Errorf("Match exec must use --node flag: %s", got)
	}
	if !strings.Contains(got, "/home/test/.brev/ssh-certs/node-abc-ec2-user") {
		t.Errorf("cert key path must scope to node ID and Linux user: %s", got)
	}
	// The Match block must be followed by a Host block carrying the static key
	// as the fallback, so a failed Match exec still lets ssh connect with the key.
	if !strings.Contains(got, "Host my-gpu-box\n") {
		t.Errorf("cert-required mode must keep a Host fallback block: %s", got)
	}
	matchIdx := strings.Index(got, "Match host my-gpu-box exec ")
	hostIdx := strings.Index(got, "Host my-gpu-box\n")
	if matchIdx < 0 || hostIdx < 0 || matchIdx >= hostIdx {
		t.Errorf("Match block must precede Host fallback (match=%d host=%d): %s", matchIdx, hostIdx, got)
	}
	if !strings.Contains(got, "IdentityFile \"/home/test/.brev/brev.pem\"") {
		t.Errorf("Host fallback must carry the static key: %s", got)
	}
}

func TestCreateNewSSHConfig_WithNodes(t *testing.T) {
	c := NewSSHConfigurerV2(DummySSHConfigurerV2Store{})

	nodes := []ExternalNodeSSHEntry{
		{Alias: "gpu-box", Hostname: "10.0.0.5", Port: 41920, User: "ec2-user"},
	}

	cStr, err := c.CreateNewSSHConfig([]entity.Workspace{}, nodes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := `# included in /my/user/config
Host gpu-box
  HostName 10.0.0.5
  User ec2-user
  Port 41920
  IdentityFile "/my/priv/key.pem"
  StrictHostKeyChecking no
  UserKnownHostsFile /dev/null
  ServerAliveInterval 30
  ForwardAgent yes

`
	if cStr != want {
		t.Errorf("CreateNewSSHConfig with nodes mismatch:\ngot:\n%s\nwant:\n%s", cStr, want)
	}
}

func TestCreateNewSSHConfig_WorkspacesAndNodes(t *testing.T) {
	c := NewSSHConfigurerV2(DummySSHConfigurerV2Store{})

	nodes := []ExternalNodeSSHEntry{
		{Alias: "my-node", Hostname: "192.168.1.100", Port: 33000, User: "ubuntu"},
	}

	cStr, err := c.CreateNewSSHConfig(somePlainWorkspaces[:1], nodes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should contain both workspace entry and node entry
	if !assert.Contains(t, cStr, "Host testName1\n") {
		return
	}
	if !assert.Contains(t, cStr, "Host my-node\n") {
		return
	}
	if !assert.Contains(t, cStr, "Port 33000\n") {
		return
	}
}

func useTempBrevSSHConfigLock(t *testing.T) {
	t.Helper()
	orig := brevSSHConfigLockPath
	lockPath := filepath.Join(t.TempDir(), "ssh_config.lock")
	brevSSHConfigLockPath = func(string) string { return lockPath }
	t.Cleanup(func() { brevSSHConfigLockPath = orig })
}

func makeMockFS() SSHConfigurerV2Store {
	bs := store.NewBasicStore().WithEnvGetter(
		func(s string) string {
			return "test"
		},
	)
	fs := bs.WithFileSystem(afero.NewMemMapFs())

	return fs.WithUserHomeDirGetter(
		func() (string, error) {
			return "/home/test", nil
		},
	)
}

func makeMockWSLFS() SSHConfigurerV2Store {
	bs := store.NewBasicStore().WithEnvGetter(
		func(s string) string {
			return "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/games:/usr/local/games:/usr/lib/wsl/lib:/mnt/c/WINDOWS/system32:/mnt/c/WINDOWS:/mnt/c/WINDOWS/System32/Wbem:/mnt/c/WINDOWS/System32/WindowsPowerShell/v1.0/:/mnt/c/WINDOWS/System32/OpenSSH/:/mnt/c/Users/15854/AppData/Local/Microsoft/WindowsApps:/mnt/c/Users/15854/AppData/Local/Programs/Microsoft VS Code/bin:/snap/bin"
		},
	)
	f := afero.NewMemMapFs()
	fs := bs.WithFileSystem(f)
	dir, err := fs.GetWindowsDir()
	if err != nil {
		panic(err)
	}
	err = f.MkdirAll(dir, 0o755)
	if err != nil {
		panic(err)
	}
	return fs.WithUserHomeDirGetter(
		func() (string, error) {
			return "/home/test", nil
		},
	)
}

func TestSSHConfigurerV2_Update(t *testing.T) { //nolint  // this is a test
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return false }
	t.Cleanup(func() { isSSHCertRequired = orig })
	useTempBrevSSHConfigLock(t)

	type fields struct {
		store        SSHConfigurerV2Store
		runRemoteCMD bool
	}
	type args struct {
		workspaces []entity.Workspace
	}
	tests := []struct {
		name                   string
		fields                 fields
		args                   args
		wantErr                bool
		linuxSSHConfig         string
		linuxBrevSSHConfig     string
		windowsSSHConfig       string
		windowsBrevSSHConfig   string
		windowsSSHConfigExists bool
		skip                   bool
	}{
		// TODO: Add test cases.
		{
			name: "test update",
			fields: fields{
				store:        makeMockFS(),
				runRemoteCMD: false,
			},
			args: args{
				workspaces: []entity.Workspace{
					{
						ID:               "test-id-1",
						Name:             "testName1",
						OrganizationID:   "oi",
						WorkspaceClassID: "wci",
						CreatedByUserID:  "cui",
						DNS:              "test1-dns-org.brev.sh",
						Status:           entity.Running,
						Password:         "sdfal",
						GitRepo:          "gitrepo",
						SSHUser:          "ubuntu",
					},
				},
			},
			wantErr:        false,
			linuxSSHConfig: "Include \"/home/test/.brev/ssh_config\"\n",
			linuxBrevSSHConfig: `# included in /home/test/.ssh/config
Host testName1
  Hostname test1-dns-org.brev.sh
  IdentityFile "/home/test/.brev/brev.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

Host testName1-host
  Hostname test1-dns-org.brev.sh
  IdentityFile "/home/test/.brev/brev.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

`,

			windowsSSHConfig:       ``,
			windowsBrevSSHConfig:   ``,
			windowsSSHConfigExists: false,
		},
		{
			name: "test update with windows",
			fields: fields{
				store:        makeMockWSLFS(),
				runRemoteCMD: false,
			},
			args: args{
				workspaces: []entity.Workspace{
					{
						ID:               "test-id-1",
						Name:             "testName1",
						OrganizationID:   "oi",
						WorkspaceClassID: "wci",
						CreatedByUserID:  "cui",
						DNS:              "test1-dns-org.brev.sh",
						Status:           entity.Running,
						Password:         "sdfal",
						GitRepo:          "gitrepo",
						SSHUser:          "ubuntu",
					},
				},
			},
			wantErr:        false,
			linuxSSHConfig: "Include \"/home/test/.brev/ssh_config\"\n",
			linuxBrevSSHConfig: `# included in /home/test/.ssh/config
Host testName1
  Hostname test1-dns-org.brev.sh
  IdentityFile "/home/test/.brev/brev.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

Host testName1-host
  Hostname test1-dns-org.brev.sh
  IdentityFile "/home/test/.brev/brev.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

`,
			windowsSSHConfig: "Include \"C:\\Users\\15854\\.brev\\ssh_config\"\n",
			windowsBrevSSHConfig: `# included in C:\Users\15854\.brev\ssh_config
Host testName1
  Hostname test1-dns-org.brev.sh
  IdentityFile "C:\Users\15854\.brev\brev.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

Host testName1-host
  Hostname test1-dns-org.brev.sh
  IdentityFile "C:\Users\15854\.brev\brev.pem"
  User ubuntu
  ServerAliveInterval 30
  UserKnownHostsFile /dev/null
  IdentitiesOnly yes
  StrictHostKeyChecking no
  PasswordAuthentication no
  AddKeysToAgent yes
  ForwardAgent yes
  RequestTTY yes
  ControlMaster auto
  ControlPath ~/.ssh/brev-control-%C
  ControlPersist 10m
  Port 22

`,
			windowsSSHConfigExists: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.skip {
				t.Skip()
			}
			s := SSHConfigurerV2{
				store: tt.fields.store,
			}
			if err := s.Update(tt.args.workspaces, nil); (err != nil) != tt.wantErr {
				t.Errorf("SSHConfigurerV2.Update() error = %v, wantErr %v", err, tt.wantErr)
			}
			// make sure the linux config is correct
			linuxConfig, err := s.store.GetFileAsString("/home/test/.ssh/config")
			if err != nil {
				t.Fatal(err)
			}
			diff := cmp.Diff(tt.linuxSSHConfig, linuxConfig)
			if diff != "" {
				t.Fatalf("%s", diff)
			}

			linuxBrevSSHConfig, err := s.store.GetFileAsString("/home/test/.brev/ssh_config")
			if err != nil {
				t.Fatal(err)
			}
			diff = cmp.Diff(tt.linuxBrevSSHConfig, linuxBrevSSHConfig)
			if diff != "" {
				t.Fatalf("%s", diff)
			}

			if tt.windowsSSHConfigExists {
				// make sure the windows config is correct
				windowsConfig, err := tt.fields.store.GetFileAsString("/mnt/c/Users/15854/.ssh/config")
				if err != nil {
					t.Fatal(err)
				}
				diff = cmp.Diff(tt.windowsSSHConfig, windowsConfig)
				if diff != "" {
					t.Fatalf("%s", diff)
				}

				windowsBrevSSHConfig, err := s.store.GetFileAsString("/mnt/c/Users/15854/.brev/ssh_config")
				if err != nil {
					t.Fatal(err)
				}
				diff = cmp.Diff(tt.windowsBrevSSHConfig, windowsBrevSSHConfig)
				if diff != "" {
					t.Fatalf("%s", diff)
				}
			}
		})
	}
}

func TestMakeCertMatchEntry_IneligibleWorkspace(t *testing.T) {
	// No SSHCertEligible flag -> no Match block.
	w := entity.Workspace{ID: "env-1", Name: "n", SSHUser: "u", PortID: "p"}
	if got := makeCertMatchEntry(w, string(w.GetLocalIdentifier()), "/home/u/.brev", true); got != "" {
		t.Errorf("ineligible workspace should produce no Match block, got: %s", got)
	}
	// Eligible but no PortID -> no Match block (can't mint without port_id).
	w2 := entity.Workspace{ID: "env-1", Name: "n", SSHUser: "u", SSHCertEligible: true}
	if got := makeCertMatchEntry(w2, string(w2.GetLocalIdentifier()), "/home/u/.brev", true); got != "" {
		t.Errorf("eligible without PortID should produce no Match block, got: %s", got)
	}
	// supportsCertHook=false (WSL/Windows config) -> no Match block even when eligible.
	// The Windows config is consumed by Windows ssh, but the Match exec would
	// invoke the WSL-Linux brev binary that Windows can't run; certs are deferred
	// there and work via the POSIX config path inside WSL instead.
	w3 := entity.Workspace{ID: "env-1", Name: "n", SSHUser: "u", SSHCertEligible: true, PortID: "p"}
	if got := makeCertMatchEntry(w3, string(w3.GetLocalIdentifier()), "/home/u/.brev", false); got != "" {
		t.Errorf("WSL/Windows config should produce no Match block, got: %s", got)
	}
}

func TestMakeSSHConfigEntryV2_EligibleWorkspaceIncludesCertMatch(t *testing.T) {
	w := entity.Workspace{
		ID:              "env-cert",
		Name:            "cert-env",
		Status:          entity.Running,
		SSHUser:         "ubuntu",
		SSHPort:         22,
		SSHHostname:     "10.0.0.1",
		SSHCertEligible: true,
		PortID:          "port-1",
	}
	got, err := makeSSHConfigEntryV2(w, "/home/u/.brev/brev.pem", "/tmp/cf", true, false)
	if err != nil {
		t.Fatalf("makeSSHConfigEntryV2: %v", err)
	}
	// The Match block must precede the Host block.
	matchIdx := strings.Index(got, "Match host cert-env exec")
	hostIdx := strings.Index(got, "Host cert-env")
	if matchIdx < 0 {
		t.Fatal("expected Match block for cert-eligible workspace")
	}
	if hostIdx < 0 {
		t.Fatal("expected Host block")
	}
	if matchIdx >= hostIdx {
		t.Errorf("Match block must precede Host block (match=%d host=%d)", matchIdx, hostIdx)
	}
	if !strings.Contains(got, "/home/u/.brev/ssh-certs/env-cert") {
		t.Error("missing cert key path in Match block")
	}
	if !strings.Contains(got, "/home/u/.brev/brev.pem") {
		t.Error("missing static key path in Host block")
	}
}

func TestRefreshVMHostAliasUsesDefaultCertificateSettings(t *testing.T) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is required to verify alias resolution")
	}
	w := entity.Workspace{
		ID: "env-vm", Name: "my-vm", SSHUser: "ubuntu", SSHPort: 41234,
		SSHHostname: "skybridge.example.invalid", PortID: "port-1", SSHCertEligible: true,
		HostSSHHostname: "legacy.example.invalid", HostSSHUser: "root", HostSSHPort: 22,
	}
	for _, certRequired := range []bool{false, true} {
		t.Run(fmt.Sprintf("certRequired=%t", certRequired), func(t *testing.T) {
			dir := t.TempDir()
			key := filepath.Join(dir, "brev.pem")
			oldConfig, err := makeSSHConfigEntryV2(w, key, "cloudflared", true, certRequired)
			require.NoError(t, err)
			require.Contains(t, oldConfig, "Hostname legacy.example.invalid")
			vm := w
			vm.HostSSHUsesDefault = true
			entry, err := makeSSHConfigEntryV2(vm, key, "cloudflared", true, certRequired)
			require.NoError(t, err)
			aliases := []string{"my-vm", "my-vm-host"}
			config := upsertSSHEntry(oldConfig, entry, aliases)
			require.NotContains(t, config, "legacy.example.invalid")
			require.Equal(t, config, upsertSSHEntry(config, entry, aliases))

			certKey := filepath.Join(dir, "ssh-certs", w.ID)
			// Check the generated hook for each alias, then stub it so ssh -G can run offline.
			mint := strconv.Quote(makeMintCertExecCommand(w.ID, w.PortID, w.SSHUser, certKey))
			for _, alias := range aliases {
				require.Contains(t, config, "Match host "+alias+" exec "+mint+"\n")
			}
			path := filepath.Join(dir, "config")
			require.NoError(t, os.WriteFile(path, []byte(strings.ReplaceAll(config, mint, `"true"`)), 0o600))
			var defaultSettings string
			for _, alias := range aliases {
				out, err := exec.Command(ssh, "-F", path, "-G", alias).Output()
				require.NoError(t, err)
				// Some OpenSSH versions omit the alias header and start with the user.
				settings := strings.TrimPrefix(string(out), "host "+alias+"\n")
				require.Contains(t, settings, "hostname skybridge.example.invalid\n")
				require.Contains(t, settings, "port 41234\n")
				require.Contains(t, settings, "user ubuntu\n")
				require.Contains(t, settings, "identityfile "+certKey+"\n")
				if certRequired {
					require.NotContains(t, settings, key)
				}
				if alias == aliases[0] {
					defaultSettings = settings
				} else {
					require.Equal(t, defaultSettings, settings)
				}
			}
		})
	}
}

func TestMakeCertMatchEntry_UsesAbsoluteBrevPath(t *testing.T) {
	// The Match exec must invoke the absolute path to the running brev binary,
	// not a bare `brev` that could resolve to a stale PATH binary.
	w := entity.Workspace{
		ID: "env-abc", Name: "n", SSHUser: "ubuntu",
		SSHCertEligible: true, PortID: "port-1",
	}
	got := makeCertMatchEntry(w, string(w.GetLocalIdentifier()), "/home/u/.brev", true)
	exe, err := os.Executable()
	if err != nil {
		t.Skip("os.Executable unavailable; cannot assert path")
	}
	want := fmt.Sprintf("%s mint-cert --env env-abc", exe)
	if !strings.Contains(got, want) {
		t.Errorf("expected Match exec to use absolute brev path %q; got: %s", want, got)
	}
	if strings.Contains(got, " exec \"brev mint-cert") {
		t.Errorf("Match exec must not use bare `brev`: %s", got)
	}
}

func TestSSHCertRequiredTemplateV3_MergesCertIntoMatchBlock(t *testing.T) {
	rawExec := `'/path/to/brev' mint-cert --env env-1 --port p --linux-user ubuntu --out-key /home/u/.brev/ssh-certs/env-1`
	entry := SSHConfigEntryV2{
		Alias:        "my-env",
		IdentityFile: `"/home/u/.brev/ssh-certs/env-1"`,
		User:         "ubuntu",
		HostName:     "10.0.0.5",
		Port:         34828,
		ExecCommand:  strconv.Quote(rawExec),
	}
	tmpl, err := template.New("m").Parse(SSHCertRequiredTemplateV3)
	if err != nil {
		t.Fatal(err)
	}
	got, err := tmplAndValToString(tmpl, entry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "Match host my-env exec ") {
		t.Errorf("expected Match block, got: %s", got)
	}
	// The exec value must be a single quoted token; OpenSSH rejects bare
	// whitespace-separated commands in Match exec.
	execLine := "Match host my-env exec " + strconv.Quote(rawExec)
	if !strings.Contains(got, execLine) {
		t.Errorf("Match exec must quote the full command:\nwant: %s\ngot:  %s", execLine, got)
	}
	if strings.Contains(got, "Host my-env\n") {
		t.Errorf("cert-required mode must not emit a Host block: %s", got)
	}
	if !strings.Contains(got, "10.0.0.5") || !strings.Contains(got, "34828") {
		t.Errorf("host settings must be in the Match block: %s", got)
	}
	if !strings.Contains(got, "/home/u/.brev/ssh-certs/env-1") {
		t.Errorf("cert IdentityFile must be present: %s", got)
	}
	if strings.Contains(got, "brev.pem") {
		t.Errorf("static key must be absent in cert-required mode: %s", got)
	}
}

type recordingWSLStore struct {
	DummySSHConfigurerV2Store
	wslWritten bool
}

func (r *recordingWSLStore) WriteBrevSSHConfigWSL(_ string) error {
	r.wslWritten = true
	return nil
}

func TestUpdate_SkipsWSLConfigWhenCertRequired(t *testing.T) {
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return true }
	t.Cleanup(func() { isSSHCertRequired = orig })
	useTempBrevSSHConfigLock(t)

	store := &recordingWSLStore{}
	s := SSHConfigurerV2{store: store}
	if err := s.Update(nil, nil); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if store.wslWritten {
		t.Error("WriteBrevSSHConfigWSL must not be called when certs are required")
	}
}

func TestUpdate_WritesWSLConfigWhenCertNotRequired(t *testing.T) {
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return false }
	t.Cleanup(func() { isSSHCertRequired = orig })
	useTempBrevSSHConfigLock(t)

	store := &recordingWSLStore{}
	s := SSHConfigurerV2{store: store}
	if err := s.Update(nil, nil); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if !store.wslWritten {
		t.Error("WriteBrevSSHConfigWSL should be called when certs are not required")
	}
}

const existingBrevSSHConfigForUpsert = `# included in /home/user/.ssh/config
Host alpha
  IdentityFile "/k"
  User ubuntu
  HostName a.example.com
  Port 2201
Host alpha-host
  IdentityFile "/k"
  User ubuntu
  HostName a-host.example.com
  Port 2202
Match host beta exec "mint beta"
  IdentityFile "/c"
  User ubuntu
  HostName b.example.com
  Port 2203
Host beta-host
  IdentityFile "/k"
  User ubuntu
  HostName b-host.example.com
  Port 2204
Host gamma
  IdentityFile "/k"
  User ubuntu
  HostName g.example.com
  Port 2205
Host gamma-host
  IdentityFile "/k"
  User ubuntu
  HostName g-host.example.com
  Port 2206
`

func TestUpsertSSHEntry_ReplacesOneWorkspaceKeepsOthers(t *testing.T) {
	newBeta := `Host beta
  IdentityFile "/k"
  User ubuntu
  HostName b-new.example.com
  Port 9999
Host beta-host
  IdentityFile "/k"
  User ubuntu
  HostName b-host-new.example.com
  Port 9998
`
	got := upsertSSHEntry(existingBrevSSHConfigForUpsert, newBeta, []string{"beta", "beta-host"})

	if !strings.HasPrefix(got, "# included in") {
		t.Errorf("header should be kept:\n%s", got)
	}
	for _, keep := range []string{"Host alpha\n", "Host alpha-host\n", "Host gamma\n", "Host gamma-host\n"} {
		if !strings.Contains(got, keep) {
			t.Errorf("expected %q kept:\n%s", keep, got)
		}
	}
	for _, keep := range []string{"a.example.com", "a-host.example.com", "g.example.com", "g-host.example.com"} {
		if !strings.Contains(got, keep) {
			t.Errorf("expected other workspace endpoint %q kept:\n%s", keep, got)
		}
	}

	if strings.Contains(got, "Match host beta exec") {
		t.Errorf("old cert Match block for beta should be replaced:\n%s", got)
	}
	if strings.Contains(got, "b.example.com") || strings.Contains(got, "b-host.example.com") {
		t.Errorf("old beta endpoints should be removed:\n%s", got)
	}

	if !strings.Contains(got, "b-new.example.com") || !strings.Contains(got, "b-host-new.example.com") {
		t.Errorf("new beta endpoints should be present:\n%s", got)
	}
	if n := strings.Count(got, "Host beta\n"); n != 1 {
		t.Errorf("expected exactly 1 'Host beta', got %d:\n%s", n, got)
	}
	if n := strings.Count(got, "Host beta-host\n"); n != 1 {
		t.Errorf("expected exactly 1 'Host beta-host', got %d:\n%s", n, got)
	}
}

func TestUpsertSSHEntry_AppendsNewAlias(t *testing.T) {
	entry := `Host delta
  IdentityFile "/k"
  User ubuntu
  HostName d.example.com
  Port 3001
Host delta-host
  IdentityFile "/k"
  User ubuntu
  HostName d-host.example.com
  Port 3002
`
	got := upsertSSHEntry(existingBrevSSHConfigForUpsert, entry, []string{"delta", "delta-host"})

	for _, keep := range []string{"Host alpha\n", "Match host beta exec", "Host gamma\n"} {
		if !strings.Contains(got, keep) {
			t.Errorf("expected existing block %q kept:\n%s", keep, got)
		}
	}
	if !strings.Contains(got, "Host delta\n") || !strings.Contains(got, "Host delta-host\n") {
		t.Errorf("new delta entry should be appended:\n%s", got)
	}
}

func TestUpsertSSHEntry_RemovesWithoutReappendingWhenEntryEmpty(t *testing.T) {
	got := upsertSSHEntry(existingBrevSSHConfigForUpsert, "", []string{"alpha"})
	if strings.Contains(got, "Host alpha\n") {
		t.Errorf("Host alpha block should be removed:\n%s", got)
	}
	if !strings.Contains(got, "Host alpha-host\n") {
		t.Errorf("Host alpha-host must remain when only 'alpha' is dropped:\n%s", got)
	}
}

func TestSSHEntryAlias(t *testing.T) {
	cases := map[string]string{
		"Host alpha":                  "alpha",
		"Host alpha-host":             "alpha-host",
		`Match host beta exec "mint"`: "beta",
		"  IdentityFile /k":           "",
		"# included in /x":            "",
	}
	for line, want := range cases {
		if isSSHEntryHeader(line) {
			if got := sshEntryAlias(line); got != want {
				t.Errorf("sshEntryAlias(%q) = %q, want %q", line, got, want)
			}
		} else if want != "" {
			t.Errorf("isSSHEntryHeader(%q) = false, expected a header with alias %q", line, want)
		}
	}
}

type upsertRecordingStore struct {
	DummySSHConfigurerV2Store
	brevConfig string
}

func (s *upsertRecordingStore) GetFileAsString(_ string) (string, error) {
	return s.brevConfig, nil
}

func (s *upsertRecordingStore) WriteBrevSSHConfig(config string) error {
	s.brevConfig = config
	return nil
}

func upsertTestWorkspace(name string, port int, certEligible bool) entity.Workspace {
	w := entity.Workspace{
		ID:              "env-" + name,
		Name:            name,
		SSHUser:         "ubuntu",
		SSHHostname:     name + ".example.com",
		SSHPort:         port,
		HostSSHHostname: name + "-host.example.com",
	}
	if certEligible {
		w.SSHCertEligible = true
		w.PortID = "port-" + name
	}
	return w
}

func sshEntryHeaderCount(config string) int {
	n := 0
	for _, line := range strings.Split(config, "\n") {
		if isSSHEntryHeader(line) {
			n++
		}
	}
	return n
}

func TestUpsertWorkspace_RewritesOnlyTargetAcrossRetries(t *testing.T) {
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return false }
	t.Cleanup(func() { isSSHCertRequired = orig })
	useTempBrevSSHConfigLock(t)

	alpha := upsertTestWorkspace("alpha", 2201, true)
	beta := upsertTestWorkspace("beta", 2202, true)
	gamma := upsertTestWorkspace("gamma", 2203, false)
	node := ExternalNodeSSHEntry{Alias: "lab-node", Hostname: "node.example.com", Port: 22, User: "ubuntu"}

	store := &upsertRecordingStore{}
	c := NewSSHConfigurerV2(store)
	before, err := c.CreateNewSSHConfig([]entity.Workspace{alpha, beta, gamma}, []ExternalNodeSSHEntry{node})
	if err != nil {
		t.Fatalf("CreateNewSSHConfig: %v", err)
	}
	store.brevConfig = before

	pkPath, err := store.GetPrivateKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	block := func(w entity.Workspace) string {
		entry, err := makeSSHConfigEntryV2(w, pkPath, "", true, false)
		if err != nil {
			t.Fatalf("makeSSHConfigEntryV2(%s): %v", w.Name, err)
		}
		return strings.TrimRight(entry, "\n")
	}
	nodeEntry, err := makeSSHConfigEntryForNode(node, pkPath, false, filepath.Dir(pkPath))
	if err != nil {
		t.Fatal(err)
	}
	oldBeta := block(beta)
	beta.SSHHostname = "beta-moved.example.com"
	beta.SSHPort = 2299
	newBeta := block(beta)

	var afterFirst string
	for attempt := 1; attempt <= 3; attempt++ {
		if err := c.UpsertWorkspace(beta); err != nil {
			t.Fatalf("UpsertWorkspace attempt %d: %v", attempt, err)
		}
		if attempt == 1 {
			afterFirst = store.brevConfig
		}
	}
	got := store.brevConfig

	assert.Equal(t, afterFirst, got, "retries must leave the file as the first upsert wrote it")
	assert.True(t, strings.HasPrefix(got, "# included in "), "header must be kept")
	for name, kept := range map[string]string{
		"alpha":    block(alpha),
		"gamma":    block(gamma),
		"lab-node": strings.TrimRight(nodeEntry, "\n"),
	} {
		assert.Contains(t, got, kept, "%s entry must be kept unchanged", name)
	}
	assert.NotContains(t, got, oldBeta)
	assert.Equal(t, 1, strings.Count(got, newBeta), "the new beta entry must appear exactly once")
	assert.Equal(t, sshEntryHeaderCount(before), sshEntryHeaderCount(got), "no entry may be lost or duplicated")
}

type slowReadStore struct {
	*store.FileStore
}

func (s slowReadStore) GetFileAsString(path string) (string, error) {
	content, err := s.FileStore.GetFileAsString(path)
	time.Sleep(20 * time.Millisecond)
	return content, breverrors.WrapAndTrace(err)
}

func TestUpsertWorkspace_ConcurrentUpsertsKeepEveryEntry(t *testing.T) {
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return false }
	t.Cleanup(func() { isSSHCertRequired = orig })

	home := t.TempDir()
	fileStore := store.NewBasicStore().
		WithFileSystem(afero.NewOsFs()).
		WithUserHomeDirGetter(func() (string, error) { return home, nil })
	c := NewSSHConfigurerV2(slowReadStore{FileStore: fileStore})

	workspaces := make([]entity.Workspace, 10)
	for i := range workspaces {
		workspaces[i] = upsertTestWorkspace(fmt.Sprintf("ws%d", i), 2200+i, false)
	}

	errs := make([]error, len(workspaces))
	var wg sync.WaitGroup
	for i, w := range workspaces {
		wg.Go(func() { errs[i] = c.UpsertWorkspace(w) })
	}
	wg.Wait()

	path, err := fileStore.GetBrevSSHConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	got, err := fileStore.GetFileAsString(path)
	if err != nil {
		t.Fatal(err)
	}
	pkPath, err := fileStore.GetPrivateKeyPath()
	if err != nil {
		t.Fatal(err)
	}
	cloudflaredPath, err := fileStore.GetBrevCloudflaredBinaryPath()
	if err != nil {
		t.Fatal(err)
	}
	for i, w := range workspaces {
		assert.NoError(t, errs[i], "UpsertWorkspace(%s)", w.Name)
		entry, err := makeSSHConfigEntryV2(w, pkPath, cloudflaredPath, true, false)
		if err != nil {
			t.Fatal(err)
		}
		assert.Equal(t, 1, strings.Count(got, strings.TrimRight(entry, "\n")), "%s entry must be in ssh_config exactly once", w.Name)
	}
}
