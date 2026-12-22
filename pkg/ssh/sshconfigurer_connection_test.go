package ssh

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/alessio/shellescape"
	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/sshcert"
	"github.com/stretchr/testify/require"
	cryptossh "golang.org/x/crypto/ssh"
)

const connectionTestUser = "brev-wsl-ci"

// TestSSHCertificateConnection is opt-in because it needs a disposable Linux
// host with sshd and the test account prepared by tests/wsl/ssh-cert.sh.
// Windows mode runs the actual Windows ssh.exe, generated Windows config,
// wsl.exe helper, and real brev mint-cert against a local Connect issuer.
func TestSSHCertificateConnection(t *testing.T) {
	mode := os.Getenv("BREV_SSH_CERT_E2E")
	if mode == "" {
		t.Skip("run tests/wsl/ssh-cert.sh to prepare the SSH connection fixture")
	}
	require.Contains(t, []string{"native", "windows"}, mode)
	require.NotEmpty(t, os.Getenv("BREV_TEST_BINARY"))
	brev, err := filepath.Abs(os.Getenv("BREV_TEST_BINARY"))
	require.NoError(t, err)
	_, err = os.Stat(brev)
	require.NoError(t, err)

	target := linuxSSHClient
	client := "ssh"
	clientDir := t.TempDir()
	if mode == "windows" {
		distro := os.Getenv("WSL_DISTRO_NAME")
		require.NotEmpty(t, distro, "Windows mode must run inside WSL")
		target = windowsSSHClient(distro)
		client = "ssh.exe"
		clientDir = windowsConnectionTestDir(t)
	}
	// Exercise both Windows command-line and SSH config quoting at runtime.
	clientDir = filepath.Join(clientDir, "home with spaces & (parentheses)")
	require.NoError(t, os.MkdirAll(clientDir, 0o700))
	root := t.TempDir()
	ca := connectionTestSigner(t)
	var issued atomic.Int32
	var deny atomic.Bool
	api := connectionTestIssuer(t, ca, &issued, &deny)
	t.Cleanup(api.Close)
	helper := connectionTestHelper(t, root, brev, api.URL)
	originalExecutable := executablePath
	executablePath = func() (string, error) { return helper, nil }
	t.Cleanup(func() { executablePath = originalExecutable })

	port := connectionTestSSHD(t, root, ca.PublicKey())
	host := "127.0.0.1"
	if target.windows {
		ips := strings.Fields(connectionTestOutput(t, "hostname", "-I"))
		require.NotEmpty(t, ips)
		require.NotNil(t, net.ParseIP(ips[0]))
		host = ips[0]
	}
	workspace := entity.Workspace{
		ID: "env-wsl-ci", Name: "wsl-cert-ci", Status: entity.Running,
		SSHUser: connectionTestUser, SSHHostname: host, SSHPort: port,
		SSHCertEligible: true, PortID: "port-wsl-ci",
	}
	configPath := filepath.Join(clientDir, "ssh_config")
	config, err := makeNewSSHConfigFor(target, configPath, []entity.Workspace{workspace}, filepath.Join(clientDir, "brev.pem"), "", true, true)
	require.NoError(t, err)
	connectionTestWrite(t, configPath, []byte(config), 0o600)
	t.Logf("Generated client config:\n%s", config)

	run := connectionTestSSH(t, target, client, configPath)
	t.Run("mint-and-authenticate", func(t *testing.T) {
		out, runErr := run()
		require.NoError(t, runErr, "%s", out)
		require.Contains(t, out, "brev-certificate-connection-ok")
		require.EqualValues(t, 1, issued.Load(), "must use the real mint-cert API path")
	})
	require.EqualValues(t, 1, issued.Load(), "initial certificate connection must succeed")
	t.Run("cached-certificate", func(t *testing.T) {
		out, runErr := run()
		require.NoError(t, runErr, "%s", out)
		require.Contains(t, out, "brev-certificate-connection-ok")
		require.EqualValues(t, 1, issued.Load(), "cached certificate should avoid reissuance")
	})
	t.Run("bare-key-rejected", func(t *testing.T) {
		out, runErr := run("-o", "CertificateFile=none")
		require.Error(t, runErr, "%s", out)
		require.Contains(t, out, "Permission denied (publickey)")
		require.NotContains(t, out, "brev-certificate-connection-ok\n")
	})
	t.Run("issuance-failure", func(t *testing.T) {
		deny.Store(true)
		key := sshcert.KeyPath(clientDir, workspace.ID)
		require.NoError(t, os.Remove(key))
		require.NoError(t, os.Remove(key+"-cert.pub"))
		out, runErr := run()
		require.Error(t, runErr, "%s", out)
		require.Contains(t, out, "could not issue ssh certificate")
		require.EqualValues(t, 2, issued.Load())
	})
}

func connectionTestSSH(t *testing.T, target sshClientTarget, client, configPath string) func(...string) (string, error) {
	t.Helper()
	return func(extra ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		args := []string{
			"-v", "-F", target.filePath(configPath), "-T",
			"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "ConnectionAttempts=1",
			"-o", "IdentityAgent=none", "-o", "AddKeysToAgent=no", "-o", "ForwardAgent=no",
		}
		if !target.windows {
			args = append(args, "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no")
		}
		args = append(args, extra...)
		args = append(args, "wsl-cert-ci", "printf brev-certificate-connection-ok")
		cmd := exec.CommandContext(ctx, client, args...)
		cmd.WaitDelay = 5 * time.Second
		out, runErr := cmd.CombinedOutput()
		t.Logf("%s output:\n%s", client, out)
		return string(out), runErr
	}
}

func windowsConnectionTestDir(t *testing.T) string {
	t.Helper()
	// A C: working directory avoids cmd.exe's UNC-current-directory warning.
	cmd := exec.Command("cmd.exe", "/d", "/c", "echo %TEMP%")
	cmd.Dir = "/mnt/c"
	out, err := cmd.Output()
	require.NoError(t, err)
	winTemp := connectionTestOutput(t, "wslpath", "-u", strings.TrimSpace(string(out)))
	dir, err := os.MkdirTemp(strings.TrimSpace(winTemp), "brev-wsl-cert-")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.RemoveAll(dir)) })
	return dir
}

func connectionTestSigner(t *testing.T) cryptossh.Signer {
	t.Helper()
	key, _, err := sshcert.GenerateKeyPair()
	require.NoError(t, err)
	signer, err := cryptossh.ParsePrivateKey(key)
	require.NoError(t, err)
	return signer
}

func connectionTestIssuer(t *testing.T, ca cryptossh.Signer, issued *atomic.Int32, deny *atomic.Bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(connect.NewUnaryHandler(
		devplanev1connect.EnvironmentServiceIssueEnvironmentSSHCertificateProcedure,
		func(_ context.Context, req *connect.Request[devplanev1.IssueEnvironmentSSHCertificateRequest]) (*connect.Response[devplanev1.IssueEnvironmentSSHCertificateResponse], error) {
			issued.Add(1)
			if deny.Load() || req.Header().Get("Authorization") != "Bearer bak-wsl-ci-fixture" {
				return nil, connect.NewError(connect.CodePermissionDenied, fmt.Errorf("fixture denied issuance"))
			}
			if req.Msg.GetEnvironmentId() != "env-wsl-ci" || req.Msg.GetPortId() != "port-wsl-ci" || req.Msg.GetLinuxUser() != connectionTestUser {
				return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("unexpected certificate request"))
			}
			key, _, _, _, err := cryptossh.ParseAuthorizedKey([]byte(req.Msg.GetPublicKey()))
			if err != nil {
				return nil, connect.NewError(connect.CodeInvalidArgument, err)
			}
			cert := &cryptossh.Certificate{
				Key: key, CertType: cryptossh.UserCert, KeyId: "wsl-ci", Serial: 1,
				ValidPrincipals: []string{connectionTestUser},
				ValidAfter:      uint64(time.Now().Add(-time.Minute).Unix()),
				ValidBefore:     uint64(time.Now().Add(time.Hour).Unix()),
			}
			if err := cert.SignCert(rand.Reader, ca); err != nil {
				return nil, connect.NewError(connect.CodeInternal, err)
			}
			return connect.NewResponse(&devplanev1.IssueEnvironmentSSHCertificateResponse{
				Certificate: string(cryptossh.MarshalAuthorizedKey(cert)),
			}), nil
		},
	))
}

func connectionTestHelper(t *testing.T, root, brev, api string) string {
	t.Helper()
	helper := filepath.Join(root, "brev helper & (test)")
	// wsl.exe does not inherit arbitrary WSL environment variables. The wrapper
	// gives the actual CLI isolated auth/config on every Windows invocation.
	script := "#!/bin/sh\nexport HOME=" + shellescape.Quote(root) +
		"\nexport BREV_NO_ANALYTICS=1\nexport BREV_API_KEY=bak-wsl-ci-fixture\nexport BREV_PUBLIC_API_URL=" + shellescape.Quote(api) +
		"\nexport BREV_API_URL=" + shellescape.Quote(api) +
		"\nexec " + shellescape.Quote(brev) + " \"$@\"\n"
	connectionTestWrite(t, helper, []byte(script), 0o700)
	return helper
}

func connectionTestSSHD(t *testing.T, root string, ca cryptossh.PublicKey) int {
	t.Helper()
	connectionTestWrite(t, filepath.Join(root, "ca.pub"), cryptossh.MarshalAuthorizedKey(ca), 0o600)
	hostKey, _, err := sshcert.GenerateKeyPair()
	require.NoError(t, err)
	connectionTestWrite(t, filepath.Join(root, "host_key"), hostKey, 0o600)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, portString, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	port, err := strconv.Atoi(portString)
	require.NoError(t, err)
	require.NoError(t, listener.Close())
	config := fmt.Sprintf(`Port %d
ListenAddress 0.0.0.0
HostKey %s/host_key
PidFile %s/sshd.pid
TrustedUserCAKeys %s/ca.pub
AuthorizedKeysFile none
AuthenticationMethods publickey
PubkeyAuthentication yes
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
PermitRootLogin no
AllowUsers %s
LogLevel VERBOSE
`, port, root, root, root, connectionTestUser)
	configPath := filepath.Join(root, "sshd_config")
	connectionTestWrite(t, configPath, []byte(config), 0o600)
	logPath := filepath.Join(root, "sshd.log")
	log, err := os.Create(logPath)
	require.NoError(t, err)
	cmd := exec.Command("/usr/sbin/sshd", "-D", "-e", "-f", configPath)
	cmd.Stdout, cmd.Stderr = log, log
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		require.NoError(t, log.Close())
		data, readErr := os.ReadFile(logPath)
		require.NoError(t, readErr)
		t.Logf("sshd log:\n%s", data)
	})
	require.Eventually(t, func() bool {
		conn, dialErr := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 100*time.Millisecond)
		if dialErr != nil {
			return false
		}
		_ = conn.Close()
		return true
	}, 5*time.Second, 50*time.Millisecond, "sshd failed to start")
	return port
}

func connectionTestWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, data, mode))
}

func connectionTestOutput(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	require.NoError(t, err, "%s", out)
	return strings.TrimSpace(string(out))
}
