package ssh

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"

	"github.com/alessio/shellescape"
	"github.com/brevdev/brev-cli/pkg/analytics"
	"github.com/brevdev/brev-cli/pkg/autostartconf"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/files"
	"github.com/brevdev/brev-cli/pkg/sshcert"
	"github.com/brevdev/brev-cli/pkg/tasks"
	"github.com/hashicorp/go-multierror"
)

// ExternalNodeSSHEntry holds pre-resolved SSH details for an external node.
type ExternalNodeSSHEntry struct {
	Alias    string
	NodeID   string
	PortID   string
	Hostname string
	Port     int32
	User     string
}

var (
	sanitizeNodeNameRe = regexp.MustCompile(`[^a-z0-9-]+`)
	collapseHyphensRe  = regexp.MustCompile(`-{2,}`)
)

const (
	WindowsSupport = false // cannot execute mint-cert on Windows
)

// SanitizeNodeName converts a node display name into a valid SSH Host alias.
func SanitizeNodeName(name string) string {
	s := strings.ToLower(name)
	s = sanitizeNodeNameRe.ReplaceAllString(s, "-")
	s = collapseHyphensRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "node"
	}
	return s
}

const SSHConfigEntryTemplateNode = `Host {{ .Alias }}
  HostName {{ .Hostname }}
  User {{ .User }}
  Port {{ .Port }}
  IdentityFile {{ .IdentityFile }}
  StrictHostKeyChecking no
  UserKnownHostsFile /dev/null
  ServerAliveInterval 30
  ForwardAgent yes

`

const SSHCertRequiredTemplateNode = `Match host {{ .Alias }} exec {{ .ExecCommand }}
  HostName {{ .Hostname }}
  User {{ .User }}
  Port {{ .Port }}
  IdentityFile {{ .IdentityFile }}
  IdentitiesOnly yes
  PasswordAuthentication no
  AddKeysToAgent yes
  StrictHostKeyChecking no
  UserKnownHostsFile /dev/null
  ServerAliveInterval 30
  ForwardAgent yes

`

type externalNodeSSHConfigEntry struct {
	Alias        string
	Hostname     string
	User         string
	Port         int32
	IdentityFile string
	ExecCommand  string
}

func makeSSHConfigEntryForNode(node ExternalNodeSSHEntry, privateKeyPath string, certRequired bool, brevDir string) (string, error) {
	hostEntry := externalNodeSSHConfigEntry{
		Alias:        node.Alias,
		Hostname:     node.Hostname,
		User:         node.User,
		Port:         node.Port,
		IdentityFile: "\"" + privateKeyPath + "\"",
	}
	hostTmpl, err := template.New(node.Alias).Parse(SSHConfigEntryTemplateNode)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	hostVal, err := tmplAndValToString(hostTmpl, hostEntry)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	if certRequired && node.NodeID != "" && node.PortID != "" {
		certKeyPath := sshcert.KeyPath(brevDir, node.NodeID+"-"+node.User)
		certEntry := externalNodeSSHConfigEntry{
			Alias:        node.Alias,
			Hostname:     node.Hostname,
			User:         node.User,
			Port:         node.Port,
			IdentityFile: "\"" + certKeyPath + "\"",
			ExecCommand:  strconv.Quote(makeMintCertExecCommandForNode(node.NodeID, node.PortID, node.User, certKeyPath)),
		}
		certTmpl, err := template.New(node.Alias).Parse(SSHCertRequiredTemplateNode)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		certVal, err := tmplAndValToString(certTmpl, certEntry)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		return certVal + hostVal, nil
	}

	return hostVal, nil
}

type ConfigUpdaterStore interface {
	autostartconf.AutoStartStore
	GetContextWorkspaces() ([]entity.Workspace, error)
	WritePrivateKey(pem string) error
}

type Config interface {
	Update(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry) error
}

type ConfigUpdater struct {
	Store         ConfigUpdaterStore
	Configs       []Config
	PrivateKey    string
	ExternalNodes []ExternalNodeSSHEntry
}

func NewConfigUpdater(store ConfigUpdaterStore, configs []Config, privateKey string) *ConfigUpdater {
	return &ConfigUpdater{
		Store:      store,
		Configs:    configs,
		PrivateKey: privateKey,
	}
}

var _ tasks.Task = ConfigUpdater{}

func (c ConfigUpdater) Run() error {
	err := c.Store.WritePrivateKey(c.PrivateKey)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	workspaces, err := c.Store.GetContextWorkspaces()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	var runningWorkspaces []entity.Workspace
	for _, workspace := range workspaces {
		if workspace.Status == entity.Running {
			runningWorkspaces = append(runningWorkspaces, workspace)
		}
	}

	var res error
	for _, cfg := range c.Configs {
		err := cfg.Update(runningWorkspaces, c.ExternalNodes)
		if err != nil {
			res = multierror.Append(res, err)
		}
	}

	if res != nil {
		return breverrors.WrapAndTrace(res)
	}
	return nil
}

func (c ConfigUpdater) GetTaskSpec() tasks.TaskSpec {
	return tasks.TaskSpec{RunCronImmediately: true, Cron: "@every 3s"}
}

func (c ConfigUpdater) Configure() error {
	return nil
}

// ConfigUpaterFactoryStore prob a better way to do this
type ConfigUpaterFactoryStore interface {
	ConfigUpdaterStore
	SSHConfigurerV2Store
}

// SSHConfigurerV2 speciallizes in configuring ssh config with ProxyCommand
type SSHConfigurerV2 struct {
	store SSHConfigurerV2Store
}

type SSHConfigurerV2Store interface {
	WriteBrevSSHConfig(config string) error
	GetUserSSHConfig() (string, error)
	WriteUserSSHConfig(config string) error
	GetPrivateKeyPath() (string, error)
	GetUserSSHConfigPath() (string, error)
	GetBrevSSHConfigPath() (string, error)
	GetJetBrainsConfigPath() (string, error)
	GetJetBrainsConfig() (string, error)
	WriteJetBrainsConfig(config string) error
	DoesJetbrainsFilePathExist() (bool, error)
	GetWSLHostUserSSHConfigPath() (string, error)
	GetWindowsDir() (string, error)
	WriteBrevSSHConfigWSL(config string) error
	GetFileAsString(path string) (string, error)
	FileExists(path string) (bool, error)
	GetWSLHostBrevSSHConfigPath() (string, error)
	GetWSLUserSSHConfig() (string, error)
	WriteWSLUserSSHConfig(config string) error
	GetBrevCloudflaredBinaryPath() (string, error)
}

var _ Config = SSHConfigurerV2{}

func NewSSHConfigurerV2(store SSHConfigurerV2Store) *SSHConfigurerV2 {
	return &SSHConfigurerV2{
		store: store,
	}
}

func (s SSHConfigurerV2) Update(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry) error {
	newConfig, err := s.CreateNewSSHConfig(workspaces, nodes)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	err = s.store.WriteBrevSSHConfig(
		newConfig,
	)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	err = s.EnsureConfigHasInclude()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	// WSL/Windows config can't use certs because Match exec needs Linux Brev
	// binary. Windows-native ssh will require Users manage keys
	if isSSHCertRequired() {
		return nil
	}

	// try to write wsl config
	wslConfig, err := s.CreateWSLConfig(workspaces)
	if err != nil {
		return nil // not a fatal error // todo update sentry
	}
	err = s.store.WriteBrevSSHConfigWSL(wslConfig)
	if err != nil {
		return nil // not a fatal error // todo update sentry
	}

	err = s.EnsureWSLConfigHasInclude()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	return nil
}

func (s SSHConfigurerV2) CreateWSLConfig(workspaces []entity.Workspace) (string, error) {
	configPath, err := s.store.GetWSLHostBrevSSHConfigPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	homedir, err := s.store.GetWindowsDir()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	pkpath := files.GetSSHPrivateKeyPath(homedir)

	cloudflaredBinaryPath, err := s.store.GetBrevCloudflaredBinaryPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	sshConfig, err := makeNewSSHConfig(toWindowsPath(configPath), workspaces, toWindowsPath(pkpath), toWindowsPath(cloudflaredBinaryPath), WindowsSupport, WindowsSupport)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	return sshConfig, nil
}

func (s SSHConfigurerV2) CreateNewSSHConfig(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry) (string, error) {
	configPath, err := s.store.GetUserSSHConfigPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	pkPath, err := s.store.GetPrivateKeyPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	cloudflaredBinaryPath, err := s.store.GetBrevCloudflaredBinaryPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	// call flag once to avoid calling once per env
	certRequired := isSSHCertRequired()
	sshConfig, err := makeNewSSHConfig(configPath, workspaces, pkPath, cloudflaredBinaryPath, true, certRequired)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	brevDir := filepath.Dir(pkPath)
	for _, node := range nodes {
		entry, err := makeSSHConfigEntryForNode(node, pkPath, certRequired, brevDir)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		sshConfig += entry
	}

	return sshConfig, nil
}

// UpsertWorkspace writes (or replaces) the SSH config entry for a single
// workspace without rewriting the whole brev SSH config. The periodic full
// refresh (and `brev refresh`) still own the complete file; this keeps an
// on-demand `brev shell` from depending on — or blocking on — the rest of the
// org's live SSH lookups. It deliberately does NOT call Update, which replaces
// the whole file.
func (s SSHConfigurerV2) UpsertWorkspace(workspace entity.Workspace) error {
	pkPath, err := s.store.GetPrivateKeyPath()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	cloudflaredBinaryPath, err := s.store.GetBrevCloudflaredBinaryPath()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	certRequired := isSSHCertRequired()
	entry, err := makeSSHConfigEntryV2(workspace, pkPath, cloudflaredBinaryPath, true, certRequired)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	existing, err := s.readBrevSSHConfig()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	alias := string(workspace.GetLocalIdentifier())
	newConfig := upsertSSHEntry(existing, entry, []string{alias, fmt.Sprintf("%s-host", alias)})

	err = s.store.WriteBrevSSHConfig(newConfig)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	err = s.EnsureConfigHasInclude()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	return nil
}

// readBrevSSHConfig returns the current brev SSH config contents, or "" if the
// file does not exist yet.
func (s SSHConfigurerV2) readBrevSSHConfig() (string, error) {
	path, err := s.store.GetBrevSSHConfigPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	exists, err := s.store.FileExists(path)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	if !exists {
		return "", nil
	}
	content, err := s.store.GetFileAsString(path)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	return content, nil
}

// upsertSSHEntry removes every Host and Match block whose alias is in aliases,
// then appends entry. A workspace owns up to three blocks (an optional cert
// `Match host <name>`, `Host <name>`, and `Host <name>-host`), so callers pass
// both the name and name-host aliases to replace them all. Other workspaces'
// blocks and the leading comment are preserved.
func upsertSSHEntry(existing, entry string, aliases []string) string {
	drop := make(map[string]bool, len(aliases))
	for _, a := range aliases {
		drop[a] = true
	}

	var kept []string
	skipping := false
	for _, line := range strings.Split(existing, "\n") {
		if isSSHEntryHeader(line) {
			skipping = drop[sshEntryAlias(line)]
		}
		if !skipping {
			kept = append(kept, line)
		}
	}

	result := strings.TrimRight(strings.Join(kept, "\n"), "\n")
	if result != "" {
		result += "\n"
	}
	return result + entry
}

// isSSHEntryHeader reports whether line begins a new SSH config block. Block
// bodies are indented, so only the unindented Host/Match host lines match.
func isSSHEntryHeader(line string) bool {
	return strings.HasPrefix(line, "Host ") || strings.HasPrefix(line, "Match host ")
}

// sshEntryAlias returns the alias a block header targets: the 2nd field of a
// `Host <alias>` line or the 3rd field of a `Match host <alias> exec ...` line.
func sshEntryAlias(line string) string {
	fields := strings.Fields(line)
	if strings.HasPrefix(line, "Match host ") {
		if len(fields) >= 3 {
			return fields[2]
		}
		return ""
	}
	if len(fields) >= 2 {
		return fields[1]
	}
	return ""
}

func makeNewSSHConfig(configPath string, workspaces []entity.Workspace, pkpath string, cloudflaredBinaryPath string, supportsCertHook bool, certRequired bool) (string, error) {
	sshConfig := fmt.Sprintf("# included in %s\n", configPath)
	for _, w := range workspaces {

		entry, err := makeSSHConfigEntryV2(w, pkpath, cloudflaredBinaryPath, supportsCertHook, certRequired)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}

		sshConfig += entry
	}

	return sshConfig, nil
}

const SSHConfigEntryTemplateV2 = `Host {{ .Alias }}
  IdentityFile {{ .IdentityFile }}
  User {{ .User }}
  ProxyCommand {{ .ProxyCommand }}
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
{{ if .RunRemoteCMD }}
  RemoteCommand cd {{ .Dir }}; $SHELL
{{ end }}
`

const SSHCertRequiredTemplateV2 = `Match host {{ .Alias }} exec {{ .ExecCommand }}
  IdentityFile {{ .IdentityFile }}
  User {{ .User }}
  ProxyCommand {{ .ProxyCommand }}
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
{{ if .RunRemoteCMD }}
  RemoteCommand cd {{ .Dir }}; $SHELL
{{ end }}
`

const SSHConfigEntryTemplateV3 = `Host {{ .Alias }}
  Hostname {{ .HostName }}
  IdentityFile {{ .IdentityFile }}
  User {{ .User }}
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
  Port {{ .Port }}
{{ if .RunRemoteCMD }}
  RemoteCommand cd {{ .Dir }}; $SHELL
{{ end }}
`

const SSHCertRequiredTemplateV3 = `Match host {{ .Alias }} exec {{ .ExecCommand }}
  Hostname {{ .HostName }}
  IdentityFile {{ .IdentityFile }}
  User {{ .User }}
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
  Port {{ .Port }}
{{ if .RunRemoteCMD }}
  RemoteCommand cd {{ .Dir }}; $SHELL
{{ end }}
`

type SSHConfigEntryV2 struct {
	Alias        string
	IdentityFile string
	User         string
	ProxyCommand string
	Dir          string
	RunRemoteCMD bool
	HostName     string
	Port         int
	ExecCommand  string // cert-required Match exec line (templates only)
}

func tmplAndValToString(tmpl *template.Template, val interface{}) (string, error) {
	buf := &bytes.Buffer{}
	err := tmpl.Execute(buf, val)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	return buf.String(), nil
}

var isSSHCertRequired = analytics.IsSSHCertRequired

func makeSSHConfigEntryV2(workspace entity.Workspace, privateKeyPath string, cloudflaredBinaryPath string, supportsCertHook bool, certRequired bool) (string, error) { //nolint:funlen,gocyclo // ok
	alias := string(workspace.GetLocalIdentifier())
	brevDir := filepath.Dir(privateKeyPath)
	privateKeyPath = "\"" + privateKeyPath + "\""
	var sshVal string
	user := workspace.GetSSHUser()
	hostname := workspace.GetSSHHostname()

	certEligible := supportsCertHook && workspace.SSHCertEligible && workspace.PortID != ""
	useCert := certEligible && certRequired
	certKeyPath := "\"" + sshcert.KeyPath(brevDir, workspace.ID) + "\""
	certExec := makeMintCertExecCommand(workspace.ID, workspace.PortID, user, sshcert.KeyPath(brevDir, workspace.ID))

	if workspace.SSHProxyHostname == "" {
		port := workspace.GetSSHPort()
		projPath, err := workspace.GetProjectFolderPath()
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		entry := SSHConfigEntryV2{
			Alias:        alias,
			IdentityFile: privateKeyPath,
			User:         user,
			Dir:          projPath,
			HostName:     hostname,
			Port:         port,
		}
		tmplStr := SSHConfigEntryTemplateV3
		if useCert {
			entry.IdentityFile = certKeyPath
			entry.ExecCommand = strconv.Quote(certExec)
			tmplStr = SSHCertRequiredTemplateV3
		}
		tmpl, err := template.New(alias).Parse(tmplStr)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		sshVal, err = tmplAndValToString(tmpl, entry)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
	} else {
		proxyCommand := makeCloudflareSSHProxyCommand(cloudflaredBinaryPath, workspace.SSHProxyHostname)
		projPath, err := workspace.GetProjectFolderPath()
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		entry := SSHConfigEntryV2{
			Alias:        alias,
			IdentityFile: privateKeyPath,
			User:         user,
			ProxyCommand: proxyCommand,
			Dir:          projPath,
		}
		tmplStr := SSHConfigEntryTemplateV2
		if useCert {
			entry.IdentityFile = certKeyPath
			entry.ExecCommand = strconv.Quote(certExec)
			tmplStr = SSHCertRequiredTemplateV2
		}
		tmpl, err := template.New(alias).Parse(tmplStr)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		sshVal, err = tmplAndValToString(tmpl, entry)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
	}

	alias = fmt.Sprintf("%s-host", alias)
	var hostSSHVal string
	hostport := workspace.GetHostSSHPort()
	hostuser := workspace.GetHostSSHUser()
	hostSSHHostname := workspace.GetHostSSHHostname()
	if workspace.HostSSHProxyHostname == "" {
		projPath, err := workspace.GetProjectFolderPath()
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		entry := SSHConfigEntryV2{
			Alias:        alias,
			IdentityFile: privateKeyPath,
			User:         hostuser,
			Dir:          projPath,
			HostName:     hostSSHHostname,
			Port:         hostport,
		}
		tmpl, err := template.New(alias).Parse(SSHConfigEntryTemplateV3)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		hostSSHVal, err = tmplAndValToString(tmpl, entry)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
	} else {
		proxyCommand := makeCloudflareSSHProxyCommand(cloudflaredBinaryPath, workspace.HostSSHProxyHostname)
		projPath, err := workspace.GetProjectFolderPath()
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		entry := SSHConfigEntryV2{
			Alias:        alias,
			IdentityFile: privateKeyPath,
			User:         hostuser,
			ProxyCommand: proxyCommand,
			Dir:          projPath,
		}
		tmpl, err := template.New(alias).Parse(SSHConfigEntryTemplateV2)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		hostSSHVal, err = tmplAndValToString(tmpl, entry)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
	}

	val := fmt.Sprintf("%s%s", sshVal, hostSSHVal)

	if !certRequired {
		// use cert but have static key as fallback
		if certMatch := makeCertMatchEntry(workspace, brevDir, supportsCertHook); certMatch != "" {
			val = certMatch + val
		}
	}
	return val, nil
}

func makeCloudflareSSHProxyCommand(cloudflaredBinaryPath string, hostname string) string {
	return fmt.Sprintf("%s access ssh --hostname %s", cloudflaredBinaryPath, hostname)
}

func makeCertMatchEntry(workspace entity.Workspace, brevDir string, supportsCertHook bool) string {
	if !supportsCertHook || brevDir == "" || !workspace.SSHCertEligible || workspace.PortID == "" {
		return ""
	}
	alias := string(workspace.GetLocalIdentifier())
	certKeyPath := sshcert.KeyPath(brevDir, workspace.ID)
	exec := makeMintCertExecCommand(workspace.ID, workspace.PortID, workspace.GetSSHUser(), certKeyPath)
	return fmt.Sprintf("Match host %s exec %q\n  IdentityFile %q\n", alias, exec, certKeyPath)
}

func makeMintCertExecCommand(envID, portID, linuxUser, outKey string) string {
	brevBin, err := os.Executable()
	if err != nil {
		brevBin = "brev"
	}
	return shellescape.QuoteCommand([]string{
		brevBin, "mint-cert",
		"--env", envID,
		"--port", portID,
		"--linux-user", linuxUser,
		"--out-key", outKey,
	})
}

func makeMintCertExecCommandForNode(nodeID, portID, linuxUser, outKey string) string {
	brevBin, err := os.Executable()
	if err != nil {
		brevBin = "brev"
	}
	return shellescape.QuoteCommand([]string{
		brevBin, "mint-cert",
		"--node", nodeID,
		"--port", portID,
		"--linux-user", linuxUser,
		"--out-key", outKey,
	})
}

func (s SSHConfigurerV2) EnsureWSLConfigHasInclude() error {
	// openssh-7.3

	brevConfigPath, err := s.store.GetWSLHostBrevSSHConfigPath()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	conf, err := s.store.GetWSLUserSSHConfig()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if !doesUserSSHConfigIncludeBrevConfig(conf, brevConfigPath) {
		newConf := WSLAddIncludeToUserConfig(conf, brevConfigPath)
		err := s.store.WriteWSLUserSSHConfig(newConf)
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}
	}

	return nil
}

func (s SSHConfigurerV2) EnsureConfigHasInclude() error {
	// openssh-7.3

	brevConfigPath, err := s.store.GetBrevSSHConfigPath()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	conf, err := s.store.GetUserSSHConfig()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if !doesUserSSHConfigIncludeBrevConfig(conf, brevConfigPath) {
		newConf, err := AddIncludeToUserConfig(conf, brevConfigPath)
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}
		err = s.store.WriteUserSSHConfig(newConf)
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}
	}

	return nil
}

func AddIncludeToUserConfig(conf string, brevConfigPath string) (string, error) {
	newConf := makeIncludeBrevStr(brevConfigPath) + conf
	return newConf, nil
}

func toWindowsPath(path string) string {
	path = strings.ReplaceAll(path, "/mnt/c", "C:")
	path = strings.ReplaceAll(path, "/", "\\")
	return path
}

func WSLAddIncludeToUserConfig(conf string, brevConfigPath string) string {
	return makeIncludeBrevStr(toWindowsPath(brevConfigPath)) + conf
}

func makeIncludeBrevStr(brevSSHConfigPath string) string {
	return fmt.Sprintf("Include \"%s\"\n", brevSSHConfigPath)
}

func doesUserSSHConfigIncludeBrevConfig(conf string, brevConfigPath string) bool {
	include := strings.TrimSpace(makeIncludeBrevStr(brevConfigPath))
	windowsInclude := strings.TrimSpace(makeIncludeBrevStr(toWindowsPath(brevConfigPath)))
	for _, line := range strings.Split(conf, "\n") {
		line = strings.TrimSpace(line)
		fields := strings.FieldsFunc(line, func(r rune) bool {
			return r == ' ' || r == '\t' || r == '='
		})
		if len(fields) == 0 {
			continue
		}
		// Includes after Host or Match inherit that scope and may not apply to Brev aliases.
		if strings.EqualFold(fields[0], "Host") || strings.EqualFold(fields[0], "Match") {
			return false
		}
		if line == include || line == windowsInclude {
			return true
		}
	}
	return false
}

type SSHConfigurerJetBrains struct {
	store SSHConfigurerV2Store
}

var _ Config = SSHConfigurerJetBrains{}

func NewSSHConfigurerJetBrains(store SSHConfigurerV2Store) (*SSHConfigurerJetBrains, error) {
	return &SSHConfigurerJetBrains{
		store: store,
	}, nil
}

func (s SSHConfigurerJetBrains) Update(workspaces []entity.Workspace, _ []ExternalNodeSSHEntry) error {
	doesJbPathExist, err := s.store.DoesJetbrainsFilePathExist()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if !doesJbPathExist {
		return nil
	}

	newConfig, err := s.CreateNewSSHConfig(workspaces)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	err = s.store.WriteJetBrainsConfig(newConfig)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	return nil
}

func (s SSHConfigurerJetBrains) CreateNewSSHConfig(workspaces []entity.Workspace) (string, error) {
	log.Print("creating new ssh config")

	config := &JetbrainsGatewayConfigXML{
		Component: JetbrainsGatewayConfigXMLComponent{
			Name: "SshConfigs",
		},
	}
	for _, w := range workspaces {
		pk, err := s.store.GetPrivateKeyPath()
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		entry := makeJetbrainsConfigEntry(w, pk)
		config.Component.Configs.SSHConfigs = append(config.Component.Configs.SSHConfigs, entry)
	}
	output, err := xml.MarshalIndent(config, "", "  ")
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	return string(output), nil
}

// <application>
//
//	  <component name="SshConfigs">
//	    <configs>
//	      <sshConfig host="hn"
//					 id="ee9d8d15-d6cb-43ae-a96b-250caa33c407"
//					 keyPath="$USER_HOME$/.brev/brev.pem"
//					 port="22"
//					 customName="brev@hn"
//					 nameFormat="CUSTOM"
//					 username="brev"
//					 useOpenSSHConfig="true">
//	        <option name="customName" value="brev@hn" />
//	      </sshConfig>
//	    </configs>
//	  </component>
//
// </application>
func makeJetbrainsConfigEntry(workspace entity.Workspace, privateKeyPath string) JetbrainsGatewayConfigXMLSSHConfig {
	hostname := workspace.GetSSHHostname()
	port := workspace.GetSSHPort()
	// name := workspace.GetLocalIdentifier()
	return JetbrainsGatewayConfigXMLSSHConfig{
		Host:     hostname,
		Port:     fmt.Sprint(port),
		KeyPath:  privateKeyPath,
		Username: workspace.GetSSHUser(),
		// CustomName:       name,
		NameFormat:       "DESCRIPTIVE",
		ConnectionConfig: `{"hostKeyVerifier":{"stringHostKeyChecking":"NO"},"serverAliveInterval":30}`,
		UseOpenSSHConfig: "false",
		// Options: []JetbrainsGatewayConfigXMLSSHOption{
		// 	{
		// 		Name:  "CustomName",
		// 		Value: string(name),
		// 	},
		// },
	}
}
