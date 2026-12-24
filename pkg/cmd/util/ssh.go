package util

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/briandowns/spinner"
)

var (
	sshConfigLookupTimeout               = 30 * time.Second
	sshAvailabilityConnectTimeoutSeconds = 3
	sshAvailabilityAttemptTimeout        = 5 * time.Second
	sshAvailabilityWaitDelay             = time.Second
	sshAvailabilityRetrySleep            = time.Second
)

// RequireRunning returns an actionable error when the workspace cannot be
// reached over SSH
func RequireRunning(workspace *entity.Workspace) error {
	switch workspace.Status {
	case entity.Running:
		return nil
	case entity.Stopped:
		return breverrors.NewValidationError(fmt.Sprintf(
			"instance %s is not running, please start it with: brev start %s",
			workspace.Name, workspace.Name))
	default:
		return breverrors.NewValidationError(fmt.Sprintf(
			"instance %s is not running (status: %s); run 'brev ls' to check on it",
			workspace.Name, workspace.Status))
	}
}

// WaitForSSHToBeAvailable tries up to three times, refreshing missing SSH entries.
func WaitForSSHToBeAvailable(keyStore BrevKeyStore, sshAlias string, s *spinner.Spinner, refreshConfig func() error) error {
	return WaitForSSHToBeAvailableWithLimit(keyStore, sshAlias, s, refreshConfig, 3)
}

// WaitForSSHToBeAvailableWithLimit shares maxAttempts between missing entries
// and transient connection failures. A workspace can be RUNNING before its SSH
// endpoint is published, so regenerate the config when the alias is missing.
func WaitForSSHToBeAvailableWithLimit(keyStore BrevKeyStore, sshAlias string, s *spinner.Spinner, refreshConfig func() error, maxAttempts int) error {
	s.Suffix = " waiting for SSH connection to be available"
	s.Start()
	defer s.Stop()
	for attempt := 1; ; attempt++ {
		out, timedOut, err := attemptSSH(keyStore, sshAlias)
		if err == nil {
			return nil
		}

		stdErr := strings.TrimSpace(out)
		if stdErr == "" {
			stdErr = err.Error()
		}

		aliasUnresolved := errors.Is(err, errNoBrevSSHEntry) || sshAliasUnresolved(stdErr)
		// A failure that will not resolve by waiting (bad credentials, host key
		// mismatch) fails immediately. It is expected, so print it cleanly
		// rather than dumping a stack trace.
		if !aliasUnresolved && !timedOut && !store.SatisfactorySSHErrMessage(stdErr) {
			return breverrors.NewValidationError("\n" + stdErr)
		}

		if attempt >= maxAttempts {
			if errors.Is(err, errNoBrevSSHEntry) && out != "" {
				return breverrors.NewValidationError(withSSHConfigStderr(
					fmt.Sprintf("no Brev SSH config entry for %s", sshAlias), out))
			}
			if aliasUnresolved {
				return breverrors.NewValidationError(fmt.Sprintf(
					"no SSH address for %s yet; it is probably still provisioning — try again shortly", sshAlias))
			}
			return breverrors.NewValidationError(fmt.Sprintf(
				"SSH to %s was not available after %d attempts: %s\ncheck the instance with: brev ls",
				sshAlias, attempt, stdErr))
		}

		// The endpoint has not been published yet, so the config needs
		// regenerating before the next attempt can possibly succeed.
		if aliasUnresolved && refreshConfig != nil {
			if refreshErr := refreshConfig(); refreshErr != nil {
				// Best effort: the next attempt reports the real problem.
				log.Printf("ssh: could not refresh config for %s: %v", sshAlias, refreshErr)
			}
		}

		s.Stop()
		_, _ = fmt.Fprintf(s.Writer, "still waiting for SSH connection (attempt %d failed; retrying)\n", attempt)
		time.Sleep(sshAvailabilityRetrySleep)
		s.Start()
	}
}

var errNoBrevSSHEntry = errors.New("no Brev SSH config entry")

func attemptSSH(keyStore BrevKeyStore, sshAlias string) (string, bool, error) {
	target, err := ResolveSSHTarget(keyStore, sshAlias)
	if err != nil {
		return err.Error(), errors.Is(err, context.DeadlineExceeded), err
	}
	if !target.FromBrevConfig {
		return target.Stderr, false, errNoBrevSSHEntry
	}

	ctx, cancel := context.WithTimeout(context.Background(), sshAvailabilityAttemptTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ssh",
		"-T",
		"-o", fmt.Sprintf("ConnectTimeout=%d", sshAvailabilityConnectTimeoutSeconds),
		"-o", "ConnectionAttempts=1",
		"-o", "BatchMode=yes",
		"-o", "NumberOfPasswordPrompts=0",
		"-o", "RequestTTY=no",
		"-o", "LogLevel=ERROR",
		sshAlias,
		"true",
	)
	cmd.WaitDelay = sshAvailabilityWaitDelay
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("SSH connection timed out after %s", sshAvailabilityAttemptTimeout), true, breverrors.WrapAndTrace(ctx.Err())
	}
	return string(out), false, breverrors.WrapAndTrace(err)
}

func sshAliasUnresolved(stdErr string) bool {
	return strings.Contains(stdErr, "Could not resolve hostname")
}

type BrevKeyStore interface {
	GetPrivateKeyPath() (string, error)
}

type SSHTarget struct {
	User           string
	Hostname       string
	Port           string
	ProxyCommand   string
	FromBrevConfig bool
	Stderr         string
}

func (t SSHTarget) String() string {
	target := t.Hostname
	if t.User != "" {
		target = t.User + "@" + target
	}
	if t.Port != "" {
		target += ":" + t.Port
	}
	if t.hasProxyCommand() {
		target += " via " + t.ProxyCommand
	}
	return target
}

func (t SSHTarget) hasProxyCommand() bool {
	return t.ProxyCommand != "" && !strings.EqualFold(t.ProxyCommand, "none")
}

func ResolveSSHTarget(keyStore BrevKeyStore, sshAlias string) (SSHTarget, error) {
	// ssh -G can run mint-cert. Bound that work separately from the connection.
	ctx, cancel := context.WithTimeout(context.Background(), sshConfigLookupTimeout)
	defer cancel()
	return resolveSSHTarget(ctx, keyStore, sshAlias)
}

func RequireBrevSSHTarget(keyStore BrevKeyStore, sshAlias string) (SSHTarget, error) {
	target, err := ResolveSSHTarget(keyStore, sshAlias)
	if err != nil {
		return SSHTarget{}, err
	}
	if !target.FromBrevConfig {
		msg := fmt.Sprintf(
			"no Brev SSH config entry for %s, so not connecting: ssh would look %s up as a hostname and could reach a different machine",
			sshAlias, sshAlias)
		return SSHTarget{}, breverrors.NewValidationError(withSSHConfigStderr(msg, target.Stderr) +
			"\nrun 'brev refresh' and try again, or check the instance with: brev ls")
	}
	return target, nil
}

func withSSHConfigStderr(msg string, sshConfigStderr string) string {
	if sshConfigStderr == "" {
		return msg
	}
	return msg + "\nssh -G reported: " + sshConfigStderr
}

func resolveSSHTarget(ctx context.Context, keyStore BrevKeyStore, sshAlias string) (SSHTarget, error) {
	privateKeyPath, err := keyStore.GetPrivateKeyPath()
	if err != nil {
		return SSHTarget{}, breverrors.WrapAndTrace(err)
	}
	brevKeyDir := filepath.Dir(privateKeyPath) + string(filepath.Separator)

	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "ssh", "-G", sshAlias) //nolint:gosec // alias is the same internal SSH target passed to ssh
	cmd.Env = append(os.Environ(), "BREV_NO_ANALYTICS=1")
	cmd.Stderr = &stderr
	cmd.WaitDelay = sshAvailabilityWaitDelay
	output, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return SSHTarget{}, fmt.Errorf("ssh -G timed out after %s: %w", sshConfigLookupTimeout, ctx.Err())
	}
	sshStderr := strings.TrimSpace(stderr.String())
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && sshStderr != "" {
			return SSHTarget{}, errors.New(sshStderr)
		}
		return SSHTarget{}, breverrors.WrapAndTrace(err)
	}

	target, err := parseSSHTarget(output, sshAlias, brevKeyDir)
	if err != nil {
		return SSHTarget{}, err
	}
	target.Stderr = sshStderr
	return target, nil
}

func parseSSHTarget(output []byte, sshAlias, brevKeyDir string) (SSHTarget, error) {
	var target SSHTarget
	hasBrevKey := false
	scanner := bufio.NewScanner(bytes.NewReader(output))
	for scanner.Scan() {
		key, value, found := strings.Cut(scanner.Text(), " ")
		if !found {
			continue
		}
		switch key {
		case "user":
			target.User = value
		case "hostname":
			target.Hostname = strings.TrimSpace(value)
		case "port":
			target.Port = value
		case "proxycommand":
			target.ProxyCommand = strings.TrimSpace(value)
		case "identityfile":
			if strings.HasPrefix(filepath.Clean(value), brevKeyDir) {
				hasBrevKey = true
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return SSHTarget{}, breverrors.WrapAndTrace(err)
	}
	// A wildcard IdentityFile can supply a Brev key even when ssh would
	// resolve the alias through DNS. Proxy-based entries keep the alias.
	hasHostname := target.Hostname != "" && !strings.EqualFold(target.Hostname, sshAlias)
	target.FromBrevConfig = hasBrevKey && (hasHostname || target.hasProxyCommand())
	return target, nil
}
