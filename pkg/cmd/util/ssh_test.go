package util

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/briandowns/spinner"
	pkgerrors "github.com/pkg/errors"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/cmd/cmderrors"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
)

func TestRequireRunning(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		wantErr    bool
		wantSubstr []string
	}{
		{
			name:   "running is ready",
			status: entity.Running,
		},
		{
			name:       "stopped tells the user how to start it",
			status:     entity.Stopped,
			wantErr:    true,
			wantSubstr: []string{"is not running", "please start it with: brev start my-box"},
		},
		{
			name:       "mid-boot names the status instead of suggesting start",
			status:     entity.Starting,
			wantErr:    true,
			wantSubstr: []string{"is not running (status: STARTING)", "brev ls"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := RequireRunning(&entity.Workspace{Name: "my-box", Status: tt.status})

			if !tt.wantErr {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, substr := range tt.wantSubstr {
				assert.Contains(t, err.Error(), substr)
			}
		})
	}
}

func TestWaitForSSHToBeAvailable_StopsAfterMaxAttempts(t *testing.T) {
	dir := t.TempDir()
	attemptsFile := filepath.Join(dir, "attempts")
	fakeSSH := filepath.Join(dir, "ssh")
	keyStore := brevKeyStore(dir)
	script := "#!/bin/sh\n" + answerBrevConfigLookup(keyStore) +
		"n=$(cat " + attemptsFile + " 2>/dev/null || echo 0)\n" +
		"echo $((n+1)) > " + attemptsFile + "\n" +
		"echo 'ssh: connect to host my-box port 22: Connection refused' >&2\n" +
		"exit 255\n"
	require.NoError(t, os.WriteFile(fakeSSH, []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	err := WaitForSSHToBeAvailable(keyStore, "my-box", spinner.New(spinner.CharSets[9], 100*time.Millisecond), nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "was not available after 3 attempts")
	assert.IsType(t, breverrors.ValidationError{}, pkgerrors.Cause(err), "expected failures must render without a stack trace")

	raw, readErr := os.ReadFile(attemptsFile)
	require.NoError(t, readErr)
	assert.Equal(t, "3", strings.TrimSpace(string(raw)), "transient failures must stop after the attempt budget")
}

func TestWaitForSSHToBeAvailable_RefreshesConfigWhenAliasIsMissing(t *testing.T) {
	dir := t.TempDir()
	attemptsFile := filepath.Join(dir, "attempts")
	refreshesFile := filepath.Join(dir, "refreshes")
	fakeSSH := filepath.Join(dir, "ssh")
	keyStore := brevKeyStore(dir)
	// The alias "appears" once the refresh callback has run twice.
	script := "#!/bin/sh\n" + answerBrevConfigLookup(keyStore) +
		"n=$(cat " + attemptsFile + " 2>/dev/null || echo 0)\n" +
		"echo $((n+1)) > " + attemptsFile + "\n" +
		"r=$(cat " + refreshesFile + " 2>/dev/null || echo 0)\n" +
		"if [ \"$r\" -ge 2 ]; then echo connected; exit 0; fi\n" +
		"echo 'ssh: Could not resolve hostname my-box: nodename nor servname provided, or not known' >&2\n" +
		"exit 255\n"
	require.NoError(t, os.WriteFile(fakeSSH, []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	refreshes := 0
	refreshConfig := func() error {
		refreshes++
		return os.WriteFile(refreshesFile, []byte(fmt.Sprintf("%d", refreshes)), 0o644)
	}

	err := WaitForSSHToBeAvailable(keyStore, "my-box", spinner.New(spinner.CharSets[9], 100*time.Millisecond), refreshConfig)

	require.NoError(t, err, "the alias appearing after a config refresh must be picked up")
	assert.GreaterOrEqual(t, refreshes, 2, "each unresolved-alias failure must regenerate the config")
}

// If the endpoint never gets published, say so instead of reporting a network
// problem the user cannot act on.
func TestWaitForSSHToBeAvailable_AliasNeverAppearsReportsProvisioning(t *testing.T) {
	dir := t.TempDir()
	attemptsFile := filepath.Join(dir, "attempts")
	fakeSSH := filepath.Join(dir, "ssh")
	keyStore := brevKeyStore(dir)
	script := "#!/bin/sh\n" + answerBrevConfigLookup(keyStore) +
		"n=$(cat " + attemptsFile + " 2>/dev/null || echo 0)\n" +
		"echo $((n+1)) > " + attemptsFile + "\n" +
		"echo 'ssh: Could not resolve hostname my-box: nodename nor servname provided, or not known' >&2\n" +
		"exit 255\n"
	require.NoError(t, os.WriteFile(fakeSSH, []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	refreshes := 0
	err := WaitForSSHToBeAvailable(keyStore, "my-box", spinner.New(spinner.CharSets[9], 100*time.Millisecond), func() error {
		refreshes++
		return nil
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no SSH address for my-box yet")
	assert.Contains(t, err.Error(), "provisioning")
	assert.IsType(t, breverrors.ValidationError{}, pkgerrors.Cause(err), "expected failures must render without a stack trace")
	assert.Equal(t, 2, refreshes, "the config must be regenerated between attempts")

	raw, readErr := os.ReadFile(attemptsFile)
	require.NoError(t, readErr)
	assert.Equal(t, "3", strings.TrimSpace(string(raw)), "the alias budget is the same 3 attempts")
}

func TestWaitForSSHToBeAvailable_FailsFastOnPermanentError(t *testing.T) {
	dir := t.TempDir()
	attemptsFile := filepath.Join(dir, "attempts")
	fakeSSH := filepath.Join(dir, "ssh")
	keyStore := brevKeyStore(dir)
	script := "#!/bin/sh\n" + answerBrevConfigLookup(keyStore) +
		"n=$(cat " + attemptsFile + " 2>/dev/null || echo 0)\n" +
		"echo $((n+1)) > " + attemptsFile + "\n" +
		"echo 'Host key verification failed.' >&2\n" +
		"exit 255\n"
	require.NoError(t, os.WriteFile(fakeSSH, []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := WaitForSSHToBeAvailable(keyStore, "my-box", spinner.New(spinner.CharSets[9], 100*time.Millisecond), nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Host key verification failed")
	assert.IsType(t, breverrors.ValidationError{}, pkgerrors.Cause(err), "expected failures must render without a stack trace")

	raw, readErr := os.ReadFile(attemptsFile)
	require.NoError(t, readErr)
	assert.Equal(t, "1", strings.TrimSpace(string(raw)), "a permanent failure must not be retried")
}

func TestWaitForSSHToBeAvailableTimesOutStuckSSHAttempt(t *testing.T) {
	dir := t.TempDir()
	keyStore := brevKeyStore(dir)
	writeFakeSSH(t, dir, answerBrevConfigLookup(keyStore)+"exec sleep 5\n")

	originalAttemptTimeout := sshAvailabilityAttemptTimeout
	sshAvailabilityAttemptTimeout = 50 * time.Millisecond
	t.Cleanup(func() { sshAvailabilityAttemptTimeout = originalAttemptTimeout })

	s := spinner.New(spinner.CharSets[9], 100*time.Millisecond)
	start := time.Now()
	err := WaitForSSHToBeAvailableWithLimit(t.Context(), keyStore, "slow-host", s, nil, 1)

	require.ErrorContains(t, err, "SSH connection timed out after 50ms")
	// Wall time also includes starting ssh -G before the connection timer.
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestWaitForSSHToBeAvailable_RetriesStuckConfigLookup(t *testing.T) {
	dir := t.TempDir()
	writeFakeSSH(t, dir, `if [ "$1" = "-G" ]; then
    echo lookup >> "$0.lookups"
    echo "still waiting" >&2
    exec sleep 5
fi
echo connected > "$0.connected"
`)
	originalTimeout := sshConfigLookupTimeout
	originalSleep := sshAvailabilityRetrySleep
	sshConfigLookupTimeout = time.Second
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() {
		sshConfigLookupTimeout = originalTimeout
		sshAvailabilityRetrySleep = originalSleep
	})

	s := spinner.New(spinner.CharSets[9], 100*time.Millisecond)
	err := WaitForSSHToBeAvailableWithLimit(t.Context(), brevKeyStore(dir), "my-box", s, nil, 2)

	require.ErrorContains(t, err, "after 2 attempts")
	assert.Contains(t, err.Error(), "ssh -G timed out after 1s")
	lookups, readErr := os.ReadFile(filepath.Join(dir, "ssh.lookups"))
	require.NoError(t, readErr)
	assert.Equal(t, "lookup\nlookup\n", string(lookups))
	assert.NoFileExists(t, filepath.Join(dir, "ssh.connected"))
}

func TestSSHWaitDeadline(t *testing.T) {
	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 5 * time.Second
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	for _, tt := range []struct {
		name   string
		script func(fakeKeyStore) string
	}{
		{"config lookup", func(fakeKeyStore) string { return "exec sleep 5\n" }},
		{"connection", func(key fakeKeyStore) string { return answerBrevConfigLookup(key) + "exec sleep 5\n" }},
		{"retry delay", func(key fakeKeyStore) string {
			return answerBrevConfigLookup(key) + "echo 'Connection refused' >&2\nexit 255\n"
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			key := brevKeyStore(dir)
			writeFakeSSH(t, dir, tt.script(key))
			s := spinner.New(spinner.CharSets[9], 100*time.Millisecond)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			start := time.Now()
			err := WaitForSSHToBeAvailableWithLimit(ctx, key, "my-box", s, nil, 160)

			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Less(t, time.Since(start), 3*time.Second)
		})
	}
}

// captureStderr runs fn while capturing stderr.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	original := os.Stderr
	readPipe, writePipe, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = writePipe
	defer func() { os.Stderr = original }()

	fn()

	require.NoError(t, writePipe.Close())
	out, err := io.ReadAll(readPipe)
	require.NoError(t, err)
	return string(out)
}

func TestWaitForSSHToBeAvailable_FailuresRenderWithoutStackFrames(t *testing.T) {
	viper.Set("feature.debug", true)
	t.Cleanup(viper.Reset)

	control := fmt.Sprintf("%+v", breverrors.WrapAndTrace(errors.New("unexpected boom")))
	require.Contains(t, control, "ssh_test.go", "control must reproduce the stack-frame dump")

	dir := t.TempDir()
	fakeSSH := filepath.Join(dir, "ssh")
	keyStore := brevKeyStore(dir)
	script := "#!/bin/sh\n" + answerBrevConfigLookup(keyStore) +
		"echo 'ssh: Could not resolve hostname my-box: nodename nor servname provided, or not known' >&2\n" +
		"exit 255\n"
	require.NoError(t, os.WriteFile(fakeSSH, []byte(script), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	err := WaitForSSHToBeAvailable(keyStore, "my-box", spinner.New(spinner.CharSets[9], 100*time.Millisecond), func() error { return nil })
	require.Error(t, err)

	// Callers wrap the error before it reaches the renderer; the type must
	// survive that wrapping.
	out := captureStderr(t, func() { cmderrors.DisplayAndHandleError(breverrors.WrapAndTrace(err)) })
	assert.Contains(t, out, "no SSH address for my-box yet")
	assert.NotContains(t, out, ".go:", "expected failures must not print stack frames")
}

type fakeKeyStore struct{ privateKeyPath string }

func (f fakeKeyStore) GetPrivateKeyPath() (string, error) { return f.privateKeyPath, nil }

func brevKeyStore(dir string) fakeKeyStore {
	return fakeKeyStore{privateKeyPath: filepath.Join(dir, ".brev", "brev.pem")}
}

func writeFakeSSH(t *testing.T, dir string, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\n"+body), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func answerConfigLookup(lines ...string) string {
	script := "if [ \"$1\" = \"-G\" ]; then\n"
	for _, line := range lines {
		script += "echo '" + line + "'\n"
	}
	return script + "exit 0\nfi\n"
}

func answerBrevConfigLookup(keyStore fakeKeyStore) string {
	return answerConfigLookup("user ubuntu", "hostname 203.0.113.10", "port 22", "identityfile "+keyStore.privateKeyPath)
}

func answerDNSFallbackLookup(alias string) string {
	return answerConfigLookup("user localuser", "hostname "+alias, "port 22", "identityfile ~/.ssh/id_rsa", "identityfile ~/.ssh/id_ed25519")
}

func reportOnConfigLookup(stderr string) string {
	return "if [ \"$1\" = \"-G\" ]; then echo '" + stderr + "' >&2; fi\n"
}

func TestResolveSSHTarget(t *testing.T) {
	tests := []struct {
		name           string
		lookup         func(keyStore fakeKeyStore) string
		wantTarget     string
		wantBrevConfig bool
	}{
		{
			name:           "Brev entry applies",
			lookup:         answerBrevConfigLookup,
			wantTarget:     "ubuntu@203.0.113.10:22",
			wantBrevConfig: true,
		},
		{
			name: "Brev cert key applies",
			lookup: func(keyStore fakeKeyStore) string {
				return answerConfigLookup("hostname 203.0.113.10", "identityfile "+filepath.Join(filepath.Dir(keyStore.privateKeyPath), "certs", "env-1"))
			},
			wantTarget:     "203.0.113.10",
			wantBrevConfig: true,
		},
		{
			name: "Brev cloudflare entry applies",
			lookup: func(keyStore fakeKeyStore) string {
				return answerConfigLookup("user ubuntu", "hostname my-box", "port 22", "proxycommand cloudflared access ssh --hostname ssh-my-box.example.com", "identityfile "+keyStore.privateKeyPath)
			},
			wantTarget:     "ubuntu@my-box:22 via cloudflared access ssh --hostname ssh-my-box.example.com",
			wantBrevConfig: true,
		},
		{
			name:       "no entry falls back to DNS",
			lookup:     func(fakeKeyStore) string { return answerDNSFallbackLookup("my-box") },
			wantTarget: "localuser@my-box:22",
		},
		{
			name: "wildcard Brev key without a hostname override",
			lookup: func(keyStore fakeKeyStore) string {
				return answerConfigLookup("hostname my-box", "identityfile "+keyStore.privateKeyPath)
			},
			wantTarget: "my-box",
		},
		{
			name: "case-only hostname change and disabled proxy",
			lookup: func(keyStore fakeKeyStore) string {
				return answerConfigLookup("hostname MY-BOX", "proxycommand none", "identityfile "+keyStore.privateKeyPath)
			},
			wantTarget: "MY-BOX",
		},
		{
			name: "Brev key without a hostname or proxy",
			lookup: func(keyStore fakeKeyStore) string {
				return answerConfigLookup("identityfile " + keyStore.privateKeyPath)
			},
		},
		{
			name: "key from a directory that only shares the prefix",
			lookup: func(keyStore fakeKeyStore) string {
				return answerConfigLookup("hostname host.example.com", "identityfile "+filepath.Dir(keyStore.privateKeyPath)+"-old/brev.pem")
			},
			wantTarget: "host.example.com",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			keyStore := brevKeyStore(dir)
			writeFakeSSH(t, dir, tt.lookup(keyStore)+"exit 255\n")

			target, err := ResolveSSHTarget(keyStore, "my-box")

			require.NoError(t, err)
			assert.Equal(t, tt.wantTarget, target.String())
			assert.Equal(t, tt.wantBrevConfig, target.FromBrevConfig)
		})
	}
}

func TestAttemptSSH_DisablesAnalyticsForBothChecks(t *testing.T) {
	dir := t.TempDir()
	keyStore := brevKeyStore(dir)
	t.Setenv("BREV_NO_ANALYTICS", "0")
	writeFakeSSH(t, dir, `echo "$1 $BREV_NO_ANALYTICS" >> "$0.checks"
`+answerBrevConfigLookup(keyStore)+"exit 0\n")

	out, _, err := attemptSSH(t.Context(), keyStore, "my-box")

	require.NoError(t, err, out)
	checks, err := os.ReadFile(filepath.Join(dir, "ssh.checks"))
	require.NoError(t, err)
	assert.Equal(t, "-G 1\n-T 1\n", string(checks))
	assert.Equal(t, "0", os.Getenv("BREV_NO_ANALYTICS"))
}

func TestResolveSSHTarget_SurfacesSSHConfigErrors(t *testing.T) {
	dir := t.TempDir()
	writeFakeSSH(t, dir, "echo '/home/me/.ssh/config line 3: Bad configuration option: bogus' >&2\nexit 255\n")

	_, err := ResolveSSHTarget(brevKeyStore(dir), "my-box")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "Bad configuration option: bogus")
}

func TestRequireBrevSSHTarget_RefusesDNSFallback(t *testing.T) {
	dir := t.TempDir()
	writeFakeSSH(t, dir, answerDNSFallbackLookup("nemotron")+"exit 255\n")

	_, err := RequireBrevSSHTarget(brevKeyStore(dir), "nemotron")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Brev SSH config entry for nemotron")
	assert.IsType(t, breverrors.ValidationError{}, pkgerrors.Cause(err), "expected failures must render without a stack trace")
}

func TestRequireBrevSSHTarget_ReportsSSHConfigStderr(t *testing.T) {
	dir := t.TempDir()
	writeFakeSSH(t, dir, reportOnConfigLookup("brev: could not issue ssh certificate: forbidden")+
		answerDNSFallbackLookup("nemotron")+"exit 255\n")

	_, err := RequireBrevSSHTarget(brevKeyStore(dir), "nemotron")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Brev SSH config entry for nemotron")
	assert.Contains(t, err.Error(), "ssh -G reported: brev: could not issue ssh certificate: forbidden")
}

func TestWaitForSSHToBeAvailable_NeverConnectsWithoutBrevEntry(t *testing.T) {
	dir := t.TempDir()
	connectionsFile := filepath.Join(dir, "connections")
	writeFakeSSH(t, dir, answerDNSFallbackLookup("nemotron")+
		"echo connected >> "+connectionsFile+"\n"+
		"exit 0\n")

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	refreshes := 0
	err := WaitForSSHToBeAvailable(brevKeyStore(dir), "nemotron", spinner.New(spinner.CharSets[9], 100*time.Millisecond), func() error {
		refreshes++
		return nil
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Brev SSH config entry for nemotron")
	assert.NotContains(t, err.Error(), "provisioning")
	assert.Equal(t, 2, refreshes, "the config must be regenerated between attempts")
	assert.NoFileExists(t, connectionsFile, "a name with no Brev entry must never be connected to")
}

func TestWaitForSSHToBeAvailable_ConnectsOnceRefreshAddsBrevEntry(t *testing.T) {
	dir := t.TempDir()
	keyStore := brevKeyStore(dir)
	refreshedFile := filepath.Join(dir, "refreshed")
	connectionsFile := filepath.Join(dir, "connections")
	writeFakeSSH(t, dir,
		"if [ -f "+refreshedFile+" ]; then\n"+answerBrevConfigLookup(keyStore)+"fi\n"+
			answerDNSFallbackLookup("nemotron")+
			"echo connected >> "+connectionsFile+"\n"+
			"exit 0\n")

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	refreshes := 0
	err := WaitForSSHToBeAvailable(keyStore, "nemotron", spinner.New(spinner.CharSets[9], 100*time.Millisecond), func() error {
		refreshes++
		return os.WriteFile(refreshedFile, nil, 0o644)
	})

	require.NoError(t, err)
	assert.Equal(t, 1, refreshes)
	raw, readErr := os.ReadFile(connectionsFile)
	require.NoError(t, readErr)
	assert.Equal(t, "connected", strings.TrimSpace(string(raw)), "only the attempt after the refresh may connect")
}

func TestWaitForSSHToBeAvailable_ConnectsFirstTryWithBrevEntry(t *testing.T) {
	dir := t.TempDir()
	keyStore := brevKeyStore(dir)
	connectionsFile := filepath.Join(dir, "connections")
	writeFakeSSH(t, dir, answerBrevConfigLookup(keyStore)+
		"echo connected >> "+connectionsFile+"\n"+
		"exit 0\n")

	refreshes := 0
	err := WaitForSSHToBeAvailable(keyStore, "nemotron", spinner.New(spinner.CharSets[9], 100*time.Millisecond), func() error {
		refreshes++
		return nil
	})

	require.NoError(t, err)
	assert.Zero(t, refreshes, "a working Brev entry must not trigger a config refresh")
	raw, readErr := os.ReadFile(connectionsFile)
	require.NoError(t, readErr)
	assert.Equal(t, "connected", strings.TrimSpace(string(raw)), "ssh must connect exactly once")
}

func TestWaitForSSHToBeAvailable_SlowConfigLookupDoesNotUseAttemptTimeout(t *testing.T) {
	dir := t.TempDir()
	keyStore := brevKeyStore(dir)
	connectionsFile := filepath.Join(dir, "connections")
	writeFakeSSH(t, dir, "if [ \"$1\" = \"-G\" ]; then sleep 1; fi\n"+
		answerBrevConfigLookup(keyStore)+
		"echo connected >> "+connectionsFile+"\n"+
		"exit 0\n")

	originalAttemptTimeout := sshAvailabilityAttemptTimeout
	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityAttemptTimeout = 500 * time.Millisecond
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() {
		sshAvailabilityAttemptTimeout = originalAttemptTimeout
		sshAvailabilityRetrySleep = originalSleep
	})

	err := WaitForSSHToBeAvailable(keyStore, "nemotron", spinner.New(spinner.CharSets[9], 100*time.Millisecond), nil)

	require.NoError(t, err, "a slow ssh -G (mint-cert) must not use up the connection attempt's timeout")
	raw, readErr := os.ReadFile(connectionsFile)
	require.NoError(t, readErr)
	assert.Equal(t, "connected", strings.TrimSpace(string(raw)), "ssh must connect on the first attempt")
}

func TestWaitForSSHToBeAvailable_ReportsSSHConfigStderrWithoutBrevEntry(t *testing.T) {
	dir := t.TempDir()
	connectionsFile := filepath.Join(dir, "connections")
	writeFakeSSH(t, dir, reportOnConfigLookup("brev: could not issue ssh certificate: forbidden")+
		answerDNSFallbackLookup("nemotron")+
		"echo connected >> "+connectionsFile+"\n"+
		"exit 0\n")

	originalSleep := sshAvailabilityRetrySleep
	sshAvailabilityRetrySleep = 0
	t.Cleanup(func() { sshAvailabilityRetrySleep = originalSleep })

	err := WaitForSSHToBeAvailable(brevKeyStore(dir), "nemotron", spinner.New(spinner.CharSets[9], 100*time.Millisecond), func() error { return nil })

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Brev SSH config entry for nemotron")
	assert.Contains(t, err.Error(), "ssh -G reported: brev: could not issue ssh certificate: forbidden")
	assert.IsType(t, breverrors.ValidationError{}, pkgerrors.Cause(err), "expected failures must render without a stack trace")
	assert.NoFileExists(t, connectionsFile, "a name with no Brev entry must never be connected to")
}
