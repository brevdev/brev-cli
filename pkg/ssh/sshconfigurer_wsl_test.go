package ssh

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/brevdev/brev-cli/pkg/entity"
)

func useTempWSLDistro(t *testing.T, distro string) {
	t.Helper()
	orig := wslDistroName
	wslDistroName = func() string { return distro }
	t.Cleanup(func() { wslDistroName = orig })
}

func brevExe(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Skip("os.Executable unavailable")
	}
	return exe
}

func windowsCertWorkspace() entity.Workspace {
	return entity.Workspace{
		ID:              "env-win",
		Name:            "win-env",
		Status:          entity.Running,
		SSHUser:         "ubuntu",
		SSHPort:         22,
		SSHHostname:     "10.0.0.9",
		SSHCertEligible: true,
		PortID:          "port-9",
	}
}

func TestWindowsQuoteArg(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"/mnt/c/Users/u/.brev", "/mnt/c/Users/u/.brev"},
		{"", `""`},
		{"has space", `"has space"`},
		{"/mnt/c/Users/A&B/.brev/key", `"/mnt/c/Users/A&B/.brev/key"`},
		{"Ubuntu(test)", `"Ubuntu(test)"`},
		{"a|b<c>d^e", `"a|b<c>d^e"`},
		{"/mnt/c/Users/John Doe/.brev/ssh-certs/x", `"/mnt/c/Users/John Doe/.brev/ssh-certs/x"`},
		{`say "hi"`, `"say \"hi\""`},
		{`trailing\ space\`, `"trailing\ space\\"`},
		{`back\"quote x`, `"back\\\"quote x"`},
		{`C:\no\spaces`, `C:\no\spaces`},
	}
	for _, tt := range tests {
		if got := windowsQuoteArg(tt.in); got != tt.want {
			t.Errorf("windowsQuoteArg(%q) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

func TestSSHClientTargetCommand(t *testing.T) {
	argv := []string{"/usr/local/bin/brev", "mint-cert", "--out-key", "/mnt/c/Users/John Doe/.brev/ssh-certs/e"}

	if got, want := linuxSSHClient.command(argv), `/usr/local/bin/brev mint-cert --out-key '/mnt/c/Users/John Doe/.brev/ssh-certs/e'`; got != want {
		t.Errorf("linux command = %s, want %s", got, want)
	}
	if got, want := windowsSSHClient("Ubuntu-22.04").command(argv), `wsl.exe -d Ubuntu-22.04 -e /usr/local/bin/brev mint-cert --out-key "/mnt/c/Users/John Doe/.brev/ssh-certs/e"`; got != want {
		t.Errorf("windows command = %s, want %s", got, want)
	}
	// No distro known: wsl.exe's default distro.
	if got, want := windowsSSHClient("").command(argv[:2]), `wsl.exe -e /usr/local/bin/brev mint-cert`; got != want {
		t.Errorf("windows command without distro = %s, want %s", got, want)
	}
}

func TestSSHClientTargetFinalize_DropsControlOptionsOnWindows(t *testing.T) {
	entry := "Host a\n  User u\n  ControlMaster auto\n  ControlPath ~/.ssh/brev-control-%C\n  ControlPersist 10m\n  Port 22\n\n"
	if got := linuxSSHClient.finalize(entry); got != entry {
		t.Errorf("linux finalize must not change the entry:\n%s", got)
	}
	want := "Host a\n  User u\n  Port 22\n\n"
	if got := windowsSSHClient("d").finalize(entry); got != want {
		t.Errorf("windows finalize = %q, want %q", got, want)
	}
}

func TestMakeSSHConfigEntryV2For_WindowsCertRequired(t *testing.T) {
	exe := brevExe(t)
	got, err := makeSSHConfigEntryV2For(windowsSSHClient("Ubuntu-22.04"), windowsCertWorkspace(), "/mnt/c/Users/u/.brev/brev.pem", "/home/u/.brev/cloudflared", true, true)
	if err != nil {
		t.Fatal(err)
	}
	// Windows ssh runs the Linux brev through wsl.exe; --out-key is the WSL
	// view of the Windows home, IdentityFile the Windows view of the same file.
	wantMatch := `Match host win-env exec "wsl.exe -d Ubuntu-22.04 -e ` + exe +
		` mint-cert --env env-win --port port-9 --linux-user ubuntu --out-key /mnt/c/Users/u/.brev/ssh-certs/env-win"` + "\n" +
		`  Hostname 10.0.0.9` + "\n" +
		`  IdentityFile "C:\Users\u\.brev\ssh-certs\env-win"` + "\n"
	if !strings.HasPrefix(got, wantMatch) {
		t.Errorf("unexpected cert Match block:\nwant prefix:\n%s\ngot:\n%s", wantMatch, got)
	}
	if strings.Contains(got, "Host win-env\n") {
		t.Errorf("cert-required mode must not emit a key Host block for an eligible workspace:\n%s", got)
	}
	if !strings.Contains(got, "Host win-env-host\n") || !strings.Contains(got, `IdentityFile "C:\Users\u\.brev\brev.pem"`) {
		t.Errorf("expected key-based -host entry with the Windows brev.pem:\n%s", got)
	}
	if strings.Contains(got, "Control") {
		t.Errorf("Windows entries must not use connection multiplexing:\n%s", got)
	}
	if strings.Contains(got, "/mnt/c/Users/u/.brev/brev.pem") {
		t.Errorf("IdentityFile must be a Windows path:\n%s", got)
	}
}

func TestMakeSSHConfigEntryV2For_WindowsCertOptional(t *testing.T) {
	got, err := makeSSHConfigEntryV2For(windowsSSHClient("Ubuntu"), windowsCertWorkspace(), "/mnt/c/Users/u/.brev/brev.pem", "/home/u/.brev/cloudflared", true, false)
	if err != nil {
		t.Fatal(err)
	}
	matchIdx := strings.Index(got, `Match host win-env exec "wsl.exe -d Ubuntu -e `)
	hostIdx := strings.Index(got, "Host win-env\n")
	if matchIdx < 0 || hostIdx < 0 || matchIdx > hostIdx {
		t.Fatalf("expected cert Match block before the key Host fallback:\n%s", got)
	}
	if !strings.Contains(got, `  IdentityFile "C:\Users\u\.brev\ssh-certs\env-win"`+"\n") {
		t.Errorf("cert Match block must use the Windows cert path:\n%s", got)
	}
}

func TestMakeSSHConfigEntryV2For_WindowsIneligibleUsesKey(t *testing.T) {
	w := windowsCertWorkspace()
	w.SSHCertEligible = false
	got, err := makeSSHConfigEntryV2For(windowsSSHClient("Ubuntu"), w, "/mnt/c/Users/u/.brev/brev.pem", "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "Match host") || strings.Contains(got, "mint-cert") {
		t.Errorf("ineligible workspace must not get a cert block:\n%s", got)
	}
	if !strings.Contains(got, "Host win-env\n") || !strings.Contains(got, `IdentityFile "C:\Users\u\.brev\brev.pem"`) {
		t.Errorf("ineligible workspace must keep the key Host entry:\n%s", got)
	}
}

func TestMakeSSHConfigEntryV2For_WindowsProxyRunsCloudflaredInWSL(t *testing.T) {
	w := windowsCertWorkspace()
	w.SSHCertEligible = false
	w.SSHProxyHostname = "ssh-win.example.com"
	w.HostSSHProxyHostname = "host-win.example.com"
	got, err := makeSSHConfigEntryV2For(windowsSSHClient("Ubuntu"), w, "/mnt/c/Users/u/.brev/brev.pem", "/home/u/.brev/cloudflared", true, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  ProxyCommand wsl.exe -d Ubuntu -e /home/u/.brev/cloudflared access ssh --hostname ssh-win.example.com\n",
		"  ProxyCommand wsl.exe -d Ubuntu -e /home/u/.brev/cloudflared access ssh --hostname host-win.example.com\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, `\home\`) {
		t.Errorf("cloudflared must not be rewritten as a Windows path:\n%s", got)
	}
}

func TestMakeSSHConfigEntryV2For_WindowsQuotesHomeWithSpaces(t *testing.T) {
	got, err := makeSSHConfigEntryV2For(windowsSSHClient("Ubuntu"), windowsCertWorkspace(), "/mnt/c/Users/John Doe/.brev/brev.pem", "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	// Windows OpenSSH 9.5 cannot parse nested escaped double quotes.
	line := strings.SplitN(got, "\n", 2)[0]
	command := strings.TrimSuffix(strings.TrimPrefix(line, `Match host win-env exec "`), `"`)
	script := decodeWindowsMatchCommand(t, command)
	if !strings.Contains(script, "'--out-key' '/mnt/c/Users/John Doe/.brev/ssh-certs/env-win'") {
		t.Errorf("encoded helper lost the path argument: %s", script)
	}
	if !strings.Contains(got, `  IdentityFile "C:\Users\John Doe\.brev\ssh-certs\env-win"`+"\n") {
		t.Errorf("unexpected IdentityFile for a home with spaces:\n%s", got)
	}
}

func TestMakeSSHConfigEntryForNodeFor_Windows(t *testing.T) {
	node := ExternalNodeSSHEntry{Alias: "lab-node", NodeID: "node-1", PortID: "np-1", Hostname: "node.example.com", Port: 2222, User: "ubuntu"}
	got, err := makeSSHConfigEntryForNodeFor(windowsSSHClient("Ubuntu"), node, "/mnt/c/Users/u/.brev/brev.pem", true, "/mnt/c/Users/u/.brev")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`Match host lab-node exec "wsl.exe -d Ubuntu -e ` + brevExe(t) + ` mint-cert --node node-1 --port np-1 --linux-user ubuntu --out-key /mnt/c/Users/u/.brev/ssh-certs/node-1-ubuntu"`,
		`  IdentityFile "C:\Users\u\.brev\ssh-certs\node-1-ubuntu"`,
		"Host lab-node\n",
		`  IdentityFile "C:\Users\u\.brev\brev.pem"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

// wslUpsertStore is brev in WSL with an existing Windows-side config.
type wslUpsertStore struct {
	upsertRecordingStore
	wslConfig string
}

func (w *wslUpsertStore) GetWindowsDir() (string, error) { return "/mnt/c/Users/u", nil }
func (w *wslUpsertStore) GetWSLHostBrevSSHConfigPath() (string, error) {
	return "/mnt/c/Users/u/.brev/ssh_config", nil
}

func (w *wslUpsertStore) FileExists(path string) (bool, error) {
	if path == "/mnt/c/Users/u/.brev/ssh_config" {
		return w.wslConfig != "", nil
	}
	return w.upsertRecordingStore.FileExists(path)
}

func (w *wslUpsertStore) GetFileAsString(path string) (string, error) {
	if path == "/mnt/c/Users/u/.brev/ssh_config" {
		return w.wslConfig, nil
	}
	return w.upsertRecordingStore.GetFileAsString(path)
}

func (w *wslUpsertStore) WriteBrevSSHConfigWSL(config string) error {
	w.wslConfig = config
	return nil
}

func TestUpsertWorkspace_UpdatesWindowsConfigInWSL(t *testing.T) {
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return true }
	t.Cleanup(func() { isSSHCertRequired = orig })
	useTempWSLDistro(t, "Ubuntu")
	useTempBrevSSHConfigLock(t)

	other := "# included in C:\\Users\\u\\.ssh\\config\nHost other\n  User ubuntu\n  Port 22\n\n"
	store := &wslUpsertStore{wslConfig: other}
	if err := NewSSHConfigurerV2(store).UpsertWorkspace(windowsCertWorkspace()); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}
	if !strings.Contains(store.wslConfig, "Host other\n") {
		t.Errorf("other entries must be kept:\n%s", store.wslConfig)
	}
	if !strings.Contains(store.wslConfig, `Match host win-env exec "wsl.exe -d Ubuntu -e `) {
		t.Errorf("upserted workspace must get a Windows cert entry:\n%s", store.wslConfig)
	}
}

func TestUpsertWorkspace_DoesNotCreateWindowsConfig(t *testing.T) {
	orig := isSSHCertRequired
	isSSHCertRequired = func() bool { return true }
	t.Cleanup(func() { isSSHCertRequired = orig })
	useTempBrevSSHConfigLock(t)

	store := &wslUpsertStore{}
	if err := NewSSHConfigurerV2(store).UpsertWorkspace(windowsCertWorkspace()); err != nil {
		t.Fatalf("UpsertWorkspace: %v", err)
	}
	if store.wslConfig != "" {
		t.Errorf("UpsertWorkspace must only update an existing Windows config, got:\n%s", store.wslConfig)
	}
}

func decodeWindowsMatchCommand(t *testing.T, command string) string {
	t.Helper()
	const prefix = "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand "
	if !strings.HasPrefix(command, prefix) || strings.Contains(command, `"`) {
		t.Fatalf("expected an encoded command without nested quotes, got %s", command)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(command, prefix))
	if err != nil || len(data)%2 != 0 {
		t.Fatalf("invalid UTF-16 encoded command: %v", err)
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = uint16(data[2*i]) | uint16(data[2*i+1])<<8
	}
	return string(utf16.Decode(units))
}

func TestWindowsMatchCommand_QuotesLiteralArguments(t *testing.T) {
	got := windowsSSHClient("Ubuntu (test)").matchCommand([]string{"/home/it's me/brev", "mint-cert", "--out-key", "/mnt/c/Users/A&B/key"})
	script := decodeWindowsMatchCommand(t, got)
	want := "& 'wsl.exe' '-d' 'Ubuntu (test)' '-e' '/home/it''s me/brev' 'mint-cert' '--out-key' '/mnt/c/Users/A&B/key'; exit $LASTEXITCODE"
	if script != want {
		t.Errorf("decoded command = %q, want %q", script, want)
	}
}
