package exec

import (
	stderrors "errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/hashicorp/go-multierror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exitErrWithCode returns a real *exec.ExitError carrying the given code.
func exitErrWithCode(t *testing.T, code int) *exec.ExitError {
	t.Helper()
	var exitErr *exec.ExitError
	err := exec.Command("bash", "-c", "exit "+strconv.Itoa(code)).Run()
	require.ErrorAs(t, err, &exitErr)
	return exitErr
}

func TestClassifySSHError(t *testing.T) {
	assert.NoError(t, classifySSHError(nil))

	// A remote command's own exit code means the connection worked.
	for _, code := range []int{1, 2, 7, 127} {
		var remoteErr breverrors.RemoteExitError
		err := classifySSHError(exitErrWithCode(t, code))
		require.True(t, stderrors.As(err, &remoteErr), "code %d should be a RemoteExitError", code)
		assert.Equal(t, code, remoteErr.Code)
	}

	// 255 is ssh's own failure code, so it must stay a connection error.
	var remoteErr breverrors.RemoteExitError
	err := classifySSHError(exitErrWithCode(t, sshConnectionFailedExitCode))
	require.Error(t, err)
	assert.False(t, stderrors.As(err, &remoteErr), "255 must not be treated as a remote exit")
}

func TestExitCodeOf(t *testing.T) {
	assert.Equal(t, 3, exitCodeOf(exitErrWithCode(t, 3)))
	assert.Equal(t, -1, exitCodeOf(stderrors.New("not an exit error")))
	assert.Equal(t, -1, exitCodeOf(nil))
}

// A multi-instance run must not exit with one instance's remote code.
func TestFlattenMultiInstanceErr(t *testing.T) {
	assert.NoError(t, flattenMultiInstanceErr(nil))

	agg := multierror.Append(nil, breverrors.RemoteExitError{Code: 3}, breverrors.RemoteExitError{Code: 7})
	flat := flattenMultiInstanceErr(agg)

	var remoteErr breverrors.RemoteExitError
	require.Error(t, flat)
	assert.False(t, stderrors.As(flat, &remoteErr), "no exit code may leak from a multi-instance run")
	// The per-instance detail is still readable in the message.
	assert.Contains(t, flat.Error(), "status 3")
	assert.Contains(t, flat.Error(), "status 7")
}

type fakeTokenStore struct {
	tokens *entity.AuthTokens
	err    error
}

func (f fakeTokenStore) GetAuthTokens() (*entity.AuthTokens, error) { return f.tokens, f.err }

func TestHasNoSavedCredentials(t *testing.T) {
	cases := map[string]struct {
		store fakeTokenStore
		want  bool
	}{
		"no credentials file": {fakeTokenStore{err: &breverrors.CredentialsFileNotFound{}}, true},
		"wrapped not found":   {fakeTokenStore{err: breverrors.WrapAndTrace(&breverrors.CredentialsFileNotFound{})}, true},
		"nil tokens":          {fakeTokenStore{}, true},
		"empty tokens":        {fakeTokenStore{tokens: &entity.AuthTokens{}}, true},
		"has access token":    {fakeTokenStore{tokens: &entity.AuthTokens{AccessToken: "a"}}, false},
		"has refresh token":   {fakeTokenStore{tokens: &entity.AuthTokens{RefreshToken: "r"}}, false},
		"has api key":         {fakeTokenStore{tokens: &entity.AuthTokens{APIKey: "k"}}, false},
		// An unrelated read error must not be reported as missing credentials.
		"other error": {fakeTokenStore{err: stderrors.New("permission denied")}, false},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, hasNoSavedCredentials(tc.store))
		})
	}
}

// RemoteExitError must survive wrapping, since main.go recovers the code with errors.As.
func TestRemoteExitErrorSurvivesWrapping(t *testing.T) {
	cases := map[string]error{
		"unwrapped":    breverrors.RemoteExitError{Code: 4},
		"wrapped":      breverrors.WrapAndTrace(breverrors.RemoteExitError{Code: 4}),
		"doubleWrap":   breverrors.WrapAndTrace(breverrors.WrapAndTrace(breverrors.RemoteExitError{Code: 4})),
		"multierror":   multierror.Append(nil, breverrors.RemoteExitError{Code: 4}),
		"multiWrapped": multierror.Append(nil, breverrors.WrapAndTrace(breverrors.RemoteExitError{Code: 4})),
	}

	for name, err := range cases {
		t.Run(name, func(t *testing.T) {
			var remoteErr breverrors.RemoteExitError
			require.True(t, stderrors.As(err, &remoteErr), "errors.As must match through %s", name)
			assert.Equal(t, 4, remoteErr.Code)
		})
	}
}

func TestSSHFailureAllowsReplayOnlyBeforeSession(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{name: "remote exit", err: &sshAttemptError{exitCode: 1}, want: false},
		{name: "remote exit 127", err: &sshAttemptError{exitCode: 127}, want: false},
		{name: "exit 255 with empty diagnostic", err: &sshAttemptError{exitCode: 255}, want: false},
		{
			name: "session dropped",
			err:  &sshAttemptError{exitCode: 255, diag: "client_loop: send disconnect: Broken pipe\n"},
			want: false,
		},
		{
			name: "connection closed after the session",
			err:  &sshAttemptError{exitCode: 255, diag: "Connection closed by 10.0.0.8 port 22"},
			want: false,
		},
		{
			name: "connection reset after the session",
			err:  &sshAttemptError{exitCode: 255, diag: "Connection reset by peer"},
			want: false,
		},
		{
			name: "read timeout after the session",
			err:  &sshAttemptError{exitCode: 255, diag: "Read from remote host brev: Connection timed out\n"},
			want: false,
		},
		{
			name: "earlier refusal then a dropped session",
			err: &sshAttemptError{
				exitCode: 255,
				diag:     "ssh: connect to host 10.0.0.1 port 22: Connection refused\nclient_loop: send disconnect: Broken pipe\n",
			},
			want: false,
		},
		{
			name: "every address failed before a session",
			err: &sshAttemptError{
				exitCode: 255,
				diag:     "ssh: connect to host 10.0.0.1 port 22: Connection refused\nssh: connect to host 10.0.0.2 port 22: Connection timed out\n",
			},
			want: true,
		},
		{
			name: "connection refused",
			err:  &sshAttemptError{exitCode: 255, diag: "ssh: connect to host gpu port 22: Connection refused"},
			want: true,
		},
		{
			name: "localized connect failure",
			err:  &sshAttemptError{exitCode: 255, diag: "ssh: connect to host gpu port 22: Verbindung abgelehnt"},
			want: true,
		},
		{
			name: "connect timeout",
			err:  &sshAttemptError{exitCode: 255, diag: "ssh: connect to host gpu port 22: Connection timed out"},
			want: true,
		},
		{
			name: "macos connect timeout",
			err:  &sshAttemptError{exitCode: 255, diag: "ssh: connect to host gpu port 22: Operation timed out"},
			want: true,
		},
		{
			name: "unresolved alias",
			err:  &sshAttemptError{exitCode: 255, diag: "ssh: Could not resolve hostname gpu: Name or service not known"},
			want: true,
		},
		{
			name: "handshake closed before the banner",
			err: &sshAttemptError{
				exitCode: 255,
				diag:     "kex_exchange_identification: Connection closed by remote host\n\nConnection closed by UNKNOWN port 65535\n",
			},
			want: true,
		},
		{
			name: "handshake reset before the banner",
			err: &sshAttemptError{
				exitCode: 255,
				diag:     "kex_exchange_identification: read: Connection reset by peer\nConnection reset by UNKNOWN port 65535\n",
			},
			want: true,
		},
		{
			name: "kex line is not the one before the close",
			err: &sshAttemptError{
				exitCode: 255,
				diag:     "kex_exchange_identification: Connection closed by remote host\nclient_loop: send disconnect: Broken pipe\nConnection closed by 10.0.0.8 port 22\n",
			},
			want: false,
		},
		{name: "untyped error", err: fmt.Errorf("ssh: exit status 1"), want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sshFailureAllowsReplay(tc.err); got != tc.want {
				t.Fatalf("sshFailureAllowsReplay() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestExecDoesNotReplayRemoteExit(t *testing.T) {
	calls, output, err, panicked := execWithSSHResult(t, &sshAttemptError{
		err:      fmt.Errorf("exit status 1"),
		exitCode: 1,
	})
	if calls != 1 {
		t.Fatalf("remote command ran %d times, want 1", calls)
	}
	if strings.Contains(output, "Connection failed") {
		t.Fatalf("remote exit was treated as a dead connection:\n%s", output)
	}
	if err == nil && panicked == nil {
		t.Fatal("expected the remote failure to be returned")
	}
}

func TestExecDoesNotReplaySessionDrop(t *testing.T) {
	calls, output, err, panicked := execWithSSHResult(t, &sshAttemptError{
		err:      fmt.Errorf("exit status 255"),
		exitCode: 255,
		diag:     "client_loop: send disconnect: Broken pipe\n",
	})
	if calls != 1 {
		t.Fatalf("remote command ran %d times, want 1", calls)
	}
	if strings.Contains(output, "Connection failed") {
		t.Fatalf("dropped session was replayed via SSH recovery:\n%s", output)
	}
	if err == nil && panicked == nil {
		t.Fatal("expected the ssh failure to be returned")
	}
}

func TestExecDoesNotReplayReadTimeoutAfterSession(t *testing.T) {
	calls, output, err, panicked := execWithSSHResult(t, &sshAttemptError{
		err:      fmt.Errorf("exit status 255"),
		exitCode: 255,
		diag:     "Read from remote host brev: Connection timed out\n",
	})
	if calls != 1 {
		t.Fatalf("remote command ran %d times, want 1", calls)
	}
	if strings.Contains(output, "Connection failed") {
		t.Fatalf("read timeout after the session was replayed via SSH recovery:\n%s", output)
	}
	if err == nil && panicked == nil {
		t.Fatal("expected the ssh failure to be returned")
	}
}

func TestExecDoesNotReplayAfterEarlierConnectRefusal(t *testing.T) {
	calls, output, err, panicked := execWithSSHResult(t, &sshAttemptError{
		err:      fmt.Errorf("exit status 255"),
		exitCode: 255,
		diag:     "ssh: connect to host 10.0.0.1 port 22: Connection refused\nclient_loop: send disconnect: Broken pipe\n",
	})
	if calls != 1 {
		t.Fatalf("remote command ran %d times, want 1", calls)
	}
	if strings.Contains(output, "Connection failed") {
		t.Fatalf("session drop after an earlier refusal was replayed:\n%s", output)
	}
	if err == nil && panicked == nil {
		t.Fatal("expected the ssh failure to be returned")
	}
}

func TestExecStillRecoversWhenSSHNeverConnected(t *testing.T) {
	_, output, _, _ := execWithSSHResult(t, &sshAttemptError{
		err:      fmt.Errorf("exit status 255"),
		exitCode: 255,
		diag:     "ssh: connect to host gpu port 22: Connection refused\n",
	})
	if !strings.Contains(output, "Connection failed, checking instance status...") {
		t.Fatalf("a refused connection should still enter recovery, output:\n%s", output)
	}
}

func TestRunSSHWithTimeoutKeepsPreSessionDiagnostic(t *testing.T) {
	sshPath := writeFakeSSH(t, `#!/bin/sh
prev=
for a in "$@"; do
  if [ "$prev" = "-E" ]; then
    printf '%s\n' 'ssh: connect to host inst port 22: Connection refused' > "$a"
    exit 255
  fi
  prev=$a
done
printf '%s\n' 'fake ssh: missing -E' >&2
exit 255
`)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/brev-exec-test-sock")
	t.Setenv("PATH", filepath.Dir(sshPath)+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := runSSHWithTimeout("inst", "true", 1)
	if !sshFailureAllowsReplay(err) {
		t.Fatalf("connection refused was not classified as pre-session: %v", err)
	}
}

func TestRunSSHWithTimeoutDoesNotReplayRemoteStatus(t *testing.T) {
	sshPath := writeFakeSSH(t, `#!/bin/sh
prev=
for a in "$@"; do
  if [ "$prev" = "-E" ]; then
    : > "$a"
    exit 1
  fi
  prev=$a
done
exit 1
`)
	t.Setenv("SSH_AUTH_SOCK", "/tmp/brev-exec-test-sock")
	t.Setenv("PATH", filepath.Dir(sshPath)+string(os.PathListSeparator)+os.Getenv("PATH"))

	err := runSSHWithTimeout("inst", "mhcflurry eval", 1)
	if sshFailureAllowsReplay(err) {
		t.Fatalf("remote exit 1 was classified as replayable: %v", err)
	}
	var remoteErr breverrors.RemoteExitError
	require.ErrorAs(t, err, &remoteErr)
	assert.Equal(t, 1, remoteErr.Code)
}

func execWithSSHResult(t *testing.T, sshErr error) (calls int, output string, ret error, panicked any) {
	t.Helper()
	orig := runExecSSH
	t.Cleanup(func() { runExecSSH = orig })
	runExecSSH = func(alias, command string, connectTimeoutSecs int) error {
		calls++
		return sshErr
	}

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = oldStderr }()

	func() {
		defer func() { panicked = recover() }()
		ret = runExecCommand(nil, nil, "gpu-01", false, "mhcflurry eval")
	}()
	_ = writer.Close()
	buf, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	return calls, string(buf), ret, panicked
}

func writeFakeSSH(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}
