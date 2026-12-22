package ssh

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"unicode/utf16"

	"github.com/alessio/shellescape"
	"github.com/brevdev/brev-cli/pkg/analytics"
	"github.com/brevdev/brev-cli/pkg/autostartconf"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/files"
	"github.com/brevdev/brev-cli/pkg/sshcert"
	"github.com/brevdev/brev-cli/pkg/tasks"
	"github.com/hashicorp/go-multierror"
	"golang.org/x/sys/unix"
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

// sshClientTarget describes the ssh client that reads a generated config.
//
// The Linux client (on Linux, macOS, or inside WSL) uses paths and commands
// as they are. The Windows client is Windows ssh.exe, which Windows VS Code
// and Cursor use when brev runs in WSL. It reads the config brev writes under
// C:\Users\<u>\.brev, needs Windows paths, and can only reach Linux helpers
// (brev mint-cert, cloudflared) through wsl.exe.
type sshClientTarget struct {
	windows bool
	// wslDistro is the WSL distro brev runs in, passed to wsl.exe -d. Empty
	// uses wsl.exe's default distro.
	wslDistro string
}

var linuxSSHClient = sshClientTarget{}

func windowsSSHClient(wslDistro string) sshClientTarget {
	return sshClientTarget{windows: true, wslDistro: wslDistro}
}

// wslDistroName is the distro brev is running in, when it runs in WSL.
var wslDistroName = func() string { return os.Getenv("WSL_DISTRO_NAME") }

// filePath renders a path, as seen from Linux/WSL, for the client.
func (t sshClientTarget) filePath(p string) string {
	if t.windows {
		return toWindowsPath(p)
	}
	return p
}

// command renders argv, which must run in Linux/WSL, as a command line the
// client can run (in Match exec or ProxyCommand).
func (t sshClientTarget) command(argv []string) string {
	if !t.windows {
		return shellescape.QuoteCommand(argv)
	}
	return windowsCommandLine(t.wslCommand(argv))
}

func (t sshClientTarget) wslCommand(argv []string) []string {
	wsl := []string{"wsl.exe"}
	if t.wslDistro != "" {
		wsl = append(wsl, "-d", t.wslDistro)
	}
	wsl = append(wsl, "-e")
	return append(wsl, argv...)
}

// matchCommand keeps nested quotes out of Match exec: older Windows OpenSSH
// tokenizers terminate the condition at an escaped double quote. PowerShell's
// EncodedCommand carries literal arguments without nested SSH config quoting.
// ProxyCommand still uses command directly to preserve its byte streams.
func (t sshClientTarget) matchCommand(argv []string) string {
	command := t.command(argv)
	if !t.windows || !strings.Contains(command, `"`) {
		return command
	}
	args := t.wslCommand(argv)
	for i, arg := range args {
		args[i] = "'" + strings.ReplaceAll(arg, "'", "''") + "'"
	}
	script := "& " + strings.Join(args, " ") + "; exit $LASTEXITCODE"
	encoded := make([]byte, 0, 2*len(script))
	for _, ch := range utf16.Encode([]rune(script)) {
		encoded = append(encoded, byte(ch), byte(ch>>8))
	}
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(encoded)
}

// finalize adjusts a rendered config entry for the client. Windows OpenSSH
// doesn't support connection multiplexing, so the Control* options are
// dropped there.
func (t sshClientTarget) finalize(entry string) string {
	if !t.windows {
		return entry
	}
	lines := strings.SplitAfter(entry, "\n")
	kept := lines[:0]
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "ControlMaster ") ||
			strings.HasPrefix(trimmed, "ControlPath ") ||
			strings.HasPrefix(trimmed, "ControlPersist ") {
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "")
}

// windowsCommandLine joins args into one Windows command line, quoting each
// arg so CommandLineToArgvW (which wsl.exe uses) splits it back unchanged.
// Match exec also passes through cmd.exe, so shell metacharacters need quotes.
func windowsCommandLine(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = windowsQuoteArg(a)
	}
	return strings.Join(quoted, " ")
}

func windowsQuoteArg(a string) string {
	if a != "" && !strings.ContainsAny(a, " \t\"&|<>()^") {
		return a
	}
	var b strings.Builder
	b.WriteByte('"')
	backslashes := 0
	for _, r := range a {
		switch r {
		case '\\':
			backslashes++
		case '"':
			// Backslashes before a quote must be doubled, plus one to escape it.
			b.WriteString(strings.Repeat(`\`, 2*backslashes+1))
			backslashes = 0
			b.WriteRune(r)
			continue
		default:
			b.WriteString(strings.Repeat(`\`, backslashes))
			backslashes = 0
			b.WriteRune(r)
			continue
		}
	}
	// Backslashes before the closing quote must be doubled.
	b.WriteString(strings.Repeat(`\`, 2*backslashes))
	b.WriteByte('"')
	return b.String()
}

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
	return makeSSHConfigEntryForNodeFor(linuxSSHClient, node, privateKeyPath, certRequired, brevDir)
}

// makeSSHConfigEntryForNodeFor renders a node entry for client t. Paths are
// given as seen from Linux/WSL.
func makeSSHConfigEntryForNodeFor(t sshClientTarget, node ExternalNodeSSHEntry, privateKeyPath string, certRequired bool, brevDir string) (string, error) {
	hostEntry := externalNodeSSHConfigEntry{
		Alias:        node.Alias,
		Hostname:     node.Hostname,
		User:         node.User,
		Port:         node.Port,
		IdentityFile: "\"" + t.filePath(privateKeyPath) + "\"",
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
			IdentityFile: "\"" + t.filePath(certKeyPath) + "\"",
			ExecCommand:  strconv.Quote(t.matchCommand(mintCertArgv("--node", node.NodeID, node.PortID, node.User, certKeyPath))),
		}
		certTmpl, err := template.New(node.Alias).Parse(SSHCertRequiredTemplateNode)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		certVal, err := tmplAndValToString(certTmpl, certEntry)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		return t.finalize(certVal + hostVal), nil
	}

	return t.finalize(hostVal), nil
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
	// call flag once to avoid calling once per env
	certRequired := isSSHCertRequired()
	newConfig, err := s.createNewSSHConfig(workspaces, nodes, certRequired)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	wslWritten := false
	err = s.withBrevSSHConfigLock(func() error {
		if err := s.store.WriteBrevSSHConfig(newConfig); err != nil {
			return breverrors.WrapAndTrace(err)
		}
		wslWritten = s.writeWSLConfig(workspaces, nodes, certRequired)
		return nil
	})
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	err = s.EnsureConfigHasInclude()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	if wslWritten {
		err = s.EnsureWSLConfigHasInclude()
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}
	}

	return nil
}

// writeWSLConfig writes the Windows-side config when brev runs in WSL, so
// Windows ssh.exe (Windows VS Code / Cursor) can reach the same aliases. It
// rewrites the whole file every time, so no stale entries survive. Outside
// WSL there's no Windows home and nothing is written. Failures aren't fatal:
// the Linux config is what brev itself uses.
func (s SSHConfigurerV2) writeWSLConfig(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry, certRequired bool) bool {
	wslConfig, err := s.createWSLConfig(workspaces, nodes, certRequired)
	if err != nil {
		return false // not in WSL, or no Windows home
	}
	if err := s.store.WriteBrevSSHConfigWSL(wslConfig); err != nil {
		return false
	}
	return true
}

// CreateWSLConfig renders the Windows-side config for Windows ssh.exe. Cert
// entries run `brev mint-cert` inside WSL through wsl.exe and write the key
// and cert under the Windows home, where Windows ssh can read them.
func (s SSHConfigurerV2) CreateWSLConfig(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry) (string, error) {
	return s.createWSLConfig(workspaces, nodes, isSSHCertRequired())
}

func (s SSHConfigurerV2) createWSLConfig(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry, certRequired bool) (string, error) {
	userConfigPath, err := s.store.GetWSLHostUserSSHConfigPath()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	pkPath, cloudflaredBinaryPath, err := s.wslKeyAndCloudflaredPaths()
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	t := windowsSSHClient(wslDistroName())
	sshConfig, err := makeNewSSHConfigFor(t, t.filePath(userConfigPath), workspaces, pkPath, cloudflaredBinaryPath, true, certRequired)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}

	brevDir := filepath.Dir(pkPath)
	for _, node := range nodes {
		entry, err := makeSSHConfigEntryForNodeFor(t, node, pkPath, certRequired, brevDir)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		sshConfig += entry
	}
	return sshConfig, nil
}

// wslKeyAndCloudflaredPaths returns, as seen from WSL, the brev key under the
// Windows home and the cloudflared binary inside WSL (which Windows ssh runs
// through wsl.exe).
func (s SSHConfigurerV2) wslKeyAndCloudflaredPaths() (string, string, error) {
	homedir, err := s.store.GetWindowsDir()
	if err != nil {
		return "", "", breverrors.WrapAndTrace(err)
	}
	if homedir == "" {
		return "", "", breverrors.New("no Windows home directory")
	}
	cloudflaredBinaryPath, err := s.store.GetBrevCloudflaredBinaryPath()
	if err != nil {
		return "", "", breverrors.WrapAndTrace(err)
	}
	return files.GetSSHPrivateKeyPath(homedir), cloudflaredBinaryPath, nil
}

func (s SSHConfigurerV2) CreateNewSSHConfig(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry) (string, error) {
	return s.createNewSSHConfig(workspaces, nodes, isSSHCertRequired())
}

func (s SSHConfigurerV2) createNewSSHConfig(workspaces []entity.Workspace, nodes []ExternalNodeSSHEntry, certRequired bool) (string, error) {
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
	entry, err := makeSSHConfigEntryV2For(linuxSSHClient, workspace, pkPath, cloudflaredBinaryPath, true, certRequired)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	alias := string(workspace.GetLocalIdentifier())
	aliases := []string{alias, fmt.Sprintf("%s-host", alias)}
	err = s.withBrevSSHConfigLock(func() error {
		existing, err := s.readBrevSSHConfig()
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}
		newConfig := upsertSSHEntry(existing, entry, aliases)
		if err := s.store.WriteBrevSSHConfig(newConfig); err != nil {
			return breverrors.WrapAndTrace(err)
		}
		s.upsertWSLWorkspace(workspace, aliases, certRequired)
		return nil
	})
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	err = s.EnsureConfigHasInclude()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	return nil
}

// upsertWSLWorkspace updates one workspace in the Windows-side config, if
// Update already wrote one (brev runs in WSL). Failures aren't fatal.
func (s SSHConfigurerV2) upsertWSLWorkspace(workspace entity.Workspace, aliases []string, certRequired bool) {
	path, err := s.store.GetWSLHostBrevSSHConfigPath()
	if err != nil || path == "" {
		return
	}
	if exists, err := s.store.FileExists(path); err != nil || !exists {
		return
	}
	existing, err := s.store.GetFileAsString(path)
	if err != nil {
		return
	}
	pkPath, cloudflaredBinaryPath, err := s.wslKeyAndCloudflaredPaths()
	if err != nil {
		return
	}
	entry, err := makeSSHConfigEntryV2For(windowsSSHClient(wslDistroName()), workspace, pkPath, cloudflaredBinaryPath, true, certRequired)
	if err != nil {
		return
	}
	_ = s.store.WriteBrevSSHConfigWSL(upsertSSHEntry(existing, entry, aliases))
}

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

func (s SSHConfigurerV2) withBrevSSHConfigLock(fn func() error) error {
	path, err := s.store.GetBrevSSHConfigPath()
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	lockPath := brevSSHConfigLockPath(path)
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644) //nolint:gosec // fixed path under the brev dir
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	defer func() { _ = lockFile.Close() }()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	defer func() { _ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN) }()
	return fn()
}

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

func isSSHEntryHeader(line string) bool {
	return strings.HasPrefix(line, "Host ") || strings.HasPrefix(line, "Match host ")
}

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
	return makeNewSSHConfigFor(linuxSSHClient, configPath, workspaces, pkpath, cloudflaredBinaryPath, supportsCertHook, certRequired)
}

// makeNewSSHConfigFor renders all workspace entries for client t. configPath
// is shown as given; pkpath and cloudflaredBinaryPath are as seen from
// Linux/WSL.
func makeNewSSHConfigFor(t sshClientTarget, configPath string, workspaces []entity.Workspace, pkpath string, cloudflaredBinaryPath string, supportsCertHook bool, certRequired bool) (string, error) {
	sshConfig := fmt.Sprintf("# included in %s\n", configPath)
	for _, w := range workspaces {

		entry, err := makeSSHConfigEntryV2For(t, w, pkpath, cloudflaredBinaryPath, supportsCertHook, certRequired)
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

var brevSSHConfigLockPath = func(configPath string) string { return configPath + ".lock" }

// makeSSHConfigEntryV2For renders one workspace's entries for client t.
// privateKeyPath and cloudflaredBinaryPath are as seen from Linux/WSL.
func makeSSHConfigEntryV2For(t sshClientTarget, workspace entity.Workspace, privateKeyPath string, cloudflaredBinaryPath string, supportsCertHook bool, certRequired bool) (string, error) { //nolint:funlen,gocyclo // ok
	alias := string(workspace.GetLocalIdentifier())
	brevDir := filepath.Dir(privateKeyPath)
	privateKeyPath = "\"" + t.filePath(privateKeyPath) + "\""
	var sshVal string
	user := workspace.GetSSHUser()
	hostname := workspace.GetSSHHostname()

	certEligible := supportsCertHook && workspace.SSHCertEligible && workspace.PortID != ""
	useCert := certEligible && certRequired
	certKeyPath := "\"" + t.filePath(sshcert.KeyPath(brevDir, workspace.ID)) + "\""
	certExec := t.matchCommand(mintCertArgv("--env", workspace.ID, workspace.PortID, user, sshcert.KeyPath(brevDir, workspace.ID)))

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
		proxyCommand := makeCloudflareSSHProxyCommandFor(t, cloudflaredBinaryPath, workspace.SSHProxyHostname)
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
		proxyCommand := makeCloudflareSSHProxyCommandFor(t, cloudflaredBinaryPath, workspace.HostSSHProxyHostname)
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
		if certMatch := makeCertMatchEntryFor(t, workspace, brevDir, supportsCertHook); certMatch != "" {
			val = certMatch + val
		}
	}
	return t.finalize(val), nil
}

func makeCloudflareSSHProxyCommand(cloudflaredBinaryPath string, hostname string) string {
	return fmt.Sprintf("%s access ssh --hostname %s", cloudflaredBinaryPath, hostname)
}

// makeCloudflareSSHProxyCommandFor renders the cloudflared ProxyCommand for
// client t. cloudflared is a Linux binary, so Windows ssh runs it via wsl.exe.
func makeCloudflareSSHProxyCommandFor(t sshClientTarget, cloudflaredBinaryPath string, hostname string) string {
	if !t.windows {
		return makeCloudflareSSHProxyCommand(cloudflaredBinaryPath, hostname)
	}
	return t.command([]string{cloudflaredBinaryPath, "access", "ssh", "--hostname", hostname})
}

func makeCertMatchEntryFor(t sshClientTarget, workspace entity.Workspace, brevDir string, supportsCertHook bool) string {
	if !supportsCertHook || brevDir == "" || !workspace.SSHCertEligible || workspace.PortID == "" {
		return ""
	}
	alias := string(workspace.GetLocalIdentifier())
	certKeyPath := sshcert.KeyPath(brevDir, workspace.ID)
	exec := t.matchCommand(mintCertArgv("--env", workspace.ID, workspace.PortID, workspace.GetSSHUser(), certKeyPath))
	return fmt.Sprintf("Match host %s exec %q\n  IdentityFile \"%s\"\n", alias, exec, t.filePath(certKeyPath))
}

// executablePath resolves the CLI helper; tests can point it at an isolated
// wrapper around the real CLI without inheriting developer credentials.
var executablePath = os.Executable

// mintCertArgv is the `brev mint-cert` command for an environment
// (targetFlag --env) or node (--node). It uses the absolute path of the
// running brev binary, so it doesn't depend on PATH (which Windows ssh and
// wsl.exe -e don't set up like a login shell).
func mintCertArgv(targetFlag, targetID, portID, linuxUser, outKey string) []string {
	brevBin, err := executablePath()
	if err != nil {
		brevBin = "brev"
	}
	return []string{
		brevBin, "mint-cert",
		targetFlag, targetID,
		"--port", portID,
		"--linux-user", linuxUser,
		"--out-key", outKey,
	}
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
