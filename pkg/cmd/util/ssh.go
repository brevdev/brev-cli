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

const defaultSSHAttempts = 3

// WaitForSSHToBeAvailable tries up to three times, refreshing missing SSH entries.
func WaitForSSHToBeAvailable(keyStore BrevKeyStore, sshAlias string, s *spinner.Spinner, refreshConfig func() error) error {
	var refresh func(context.Context) error
	if refreshConfig != nil {
		refresh = func(context.Context) error { return refreshConfig() }
	}
	return WaitForSSHToBeAvailableWithLimit(context.Background(), keyStore, sshAlias, s, refresh, defaultSSHAttempts)
}

// WaitForSSHToBeAvailableWithLimit lets open wait longer for a host to come
// online. A missing config entry still gets only the usual three attempts.
func WaitForSSHToBeAvailableWithLimit(ctx context.Context, keyStore BrevKeyStore, sshAlias string, s *spinner.Spinner, refreshConfig func(context.Context) error, maxAttempts int) error {
	s.Suffix = " waiting for SSH connection to be available"
	s.Start()
	defer s.Stop()
	missingAttempts := 0
	for attempt := 1; ctx.Err() == nil; attempt++ {
		out, timedOut, err := attemptSSH(ctx, keyStore, sshAlias)
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			return nil
		}

		// A running instance can already have an entry while its address is
		// still unpublished. Only count consecutive missing entries here.
		missing := errors.Is(err, errNoBrevSSHEntry)
		if missing {
			missingAttempts++
		} else {
			missingAttempts = 0
		}
		needsRefresh := missing || sshAliasUnresolved(out)
		if !needsRefresh && !timedOut && !store.SatisfactorySSHErrMessage(out) {
			return breverrors.NewValidationError("\n" + out)
		}

		if attempt >= maxAttempts || missingAttempts >= defaultSSHAttempts {
			return sshWaitError(sshAlias, attempt, missing, out)
		}

		if needsRefresh && refreshConfig != nil {
			refreshSSHConfig(ctx, sshAlias, refreshConfig)
		}
		if ctx.Err() != nil {
			break
		}
		s.Stop()
		_, _ = fmt.Fprintf(s.Writer, "still waiting for SSH connection (attempt %d failed; retrying)\n", attempt)
		select {
		case <-ctx.Done():
			return breverrors.WrapAndTrace(ctx.Err())
		case <-time.After(sshAvailabilityRetrySleep):
			s.Start()
		}
	}
	return breverrors.WrapAndTrace(ctx.Err())
}

func sshWaitError(sshAlias string, attempt int, missing bool, stdErr string) error {
	if missing {
		return breverrors.NewValidationError(withSSHConfigStderr(
			fmt.Sprintf("no Brev SSH config entry for %s", sshAlias), stdErr))
	}
	if sshAliasUnresolved(stdErr) {
		return breverrors.NewValidationError(fmt.Sprintf(
			"no SSH address for %s yet; it is probably still provisioning — try again shortly", sshAlias))
	}
	return breverrors.NewValidationError(fmt.Sprintf(
		"SSH to %s was not available after %d attempts: %s\ncheck the instance with: brev ls",
		sshAlias, attempt, stdErr))
}

// Refresh is best effort. Some store calls cannot be canceled, so a bounded
// wait must be able to return even if a refresh is still in progress.
func refreshSSHConfig(ctx context.Context, sshAlias string, refresh func(context.Context) error) {
	var err error
	if ctx.Done() == nil {
		err = refresh(ctx)
	} else {
		done := make(chan error, 1)
		go func() { done <- refresh(ctx) }()
		select {
		case err = <-done:
		case <-ctx.Done():
			return
		}
	}
	if err != nil {
		log.Printf("ssh: could not refresh config for %s: %v", sshAlias, err)
	}
}

var errNoBrevSSHEntry = errors.New("no Brev SSH config entry")

func attemptSSH(parent context.Context, keyStore BrevKeyStore, sshAlias string) (string, bool, error) {
	target, err := resolveSSHTarget(parent, keyStore, sshAlias)
	if err != nil {
		return err.Error(), errors.Is(err, context.DeadlineExceeded), err
	}
	if !target.FromBrevConfig {
		return target.Stderr, false, errNoBrevSSHEntry
	}

	ctx, cancel := context.WithTimeout(parent, sshAvailabilityAttemptTimeout)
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
	cmd.Env = append(os.Environ(), "BREV_NO_ANALYTICS=1")
	cmd.WaitDelay = sshAvailabilityWaitDelay
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Sprintf("SSH connection timed out after %s", sshAvailabilityAttemptTimeout), true, breverrors.WrapAndTrace(ctx.Err())
	}
	message := strings.TrimSpace(string(out))
	if message == "" && err != nil {
		message = err.Error()
	}
	return message, false, breverrors.WrapAndTrace(err)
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
	return resolveSSHTarget(context.Background(), keyStore, sshAlias)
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

func resolveSSHTarget(parent context.Context, keyStore BrevKeyStore, sshAlias string) (SSHTarget, error) {
	// ssh -G can run mint-cert. Bound that work separately from the connection.
	ctx, cancel := context.WithTimeout(parent, sshConfigLookupTimeout)
	defer cancel()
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
