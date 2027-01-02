package enablessh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// Opening a TCP port exposes the whole daemon, including accounts with no Brev
// grant. Check the port defaults as well as Match rules for the target and root.
func sshSecurityWarnings(ctx context.Context, username string, port int32) []string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	sshd, err := exec.LookPath("sshd")
	if err != nil {
		sshd = "/usr/sbin/sshd" // sbin may be missing from a regular user's PATH.
	}
	users := []string{"", "root"}
	if username != "root" {
		users = append(users, username)
	}

	var warnings []string
	for _, user := range users {
		spec := "lport=" + strconv.Itoa(int(port))
		if user != "" {
			spec += ",user=" + user
		}
		out, err := readSSHDConfig(ctx, sshd, spec)
		var findings []string
		if err != nil {
			findings = []string{"Could not verify the OpenSSH configuration. Ask an administrator to check it with 'sshd -T'."}
		} else {
			findings = configWarnings(out, port, user, username)
		}
		for _, warning := range findings {
			if !slices.Contains(warnings, warning) {
				warnings = append(warnings, warning)
			}
		}
	}
	return warnings
}

// Ask OpenSSH to apply defaults, Include files and Match rules. Older versions
// lack -G and require a readable host key even in -T test mode. Supply a throwaway
// key via stdin so the check needs neither sudo nor access to private host keys.
func readSSHDConfig(ctx context.Context, sshd, spec string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, sshd, "-G", "-C", spec).Output()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("reading sshd configuration: %w", err)
	}

	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil, fmt.Errorf("generating temporary host key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		return nil, fmt.Errorf("encoding temporary host key: %w", err)
	}
	cmd := exec.CommandContext(ctx, sshd, "-T", "-h", "/dev/stdin", "-C", spec)
	cmd.Stdin = bytes.NewReader(pem.EncodeToMemory(block))
	out, err = cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("reading sshd configuration: %w", err)
	}
	return out, nil
}

func configWarnings(out []byte, port int32, user, target string) []string {
	config := make(map[string][]string)
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			name := strings.ToLower(fields[0])
			config[name] = append(config[name], fields[1:]...)
		}
	}

	var warnings []string
	if len(config["port"]) == 0 && len(config["listenaddress"]) == 0 {
		return []string{"Could not verify the OpenSSH listening port. Check which server handles this port."}
	}
	if !listensOnPort(config, port) {
		return []string{"The default OpenSSH configuration does not list this port. Check the server listening on this port."}
	}
	if len(config["passwordauthentication"]) == 0 || len(config["ciphers"]) == 0 {
		warnings = append(warnings, "Could not verify all OpenSSH settings. Review the output of 'sshd -T'.")
	}

	if user == target && slices.Contains(config["pubkeyauthentication"], "no") {
		warnings = append(warnings, "PubkeyAuthentication is disabled for the selected user. Brev SSH keys and certificates require it.")
	}
	// Only PermitRootLogin yes permits password or keyboard-interactive login for root.
	rootLogin := user == "root" && slices.Contains(config["permitrootlogin"], "yes")
	if rootLogin {
		warnings = append(warnings, "PermitRootLogin is set to yes. Restrict direct root access.")
	}
	if user != "root" || rootLogin {
		warnings = append(warnings, loginWarnings(config)...)
	}
	return append(warnings, legacyAlgorithmWarnings(config)...)
}

func loginWarnings(config map[string][]string) []string {
	var warnings []string
	enabled := func(name string) bool { return slices.Contains(config[name], "yes") }
	methods := config["authenticationmethods"]
	if enabled("passwordauthentication") && allowsSingleMethod(methods, "password") {
		warnings = append(warnings, "PasswordAuthentication may allow password-only login. Require a key or a second factor on every login path.")
	}
	keyboardInteractive := enabled("kbdinteractiveauthentication") || enabled("challengeresponseauthentication")
	if keyboardInteractive && allowsSingleMethod(methods, "keyboard-interactive") {
		warnings = append(warnings, "Brev cannot verify whether KbdInteractiveAuthentication requires MFA. Check that your PAM policy rejects password-only login.")
	}
	if enabled("permitemptypasswords") {
		warnings = append(warnings, "PermitEmptyPasswords is enabled. Set PermitEmptyPasswords no.")
	}
	return warnings
}

func listensOnPort(config map[string][]string, port int32) bool {
	number := strconv.Itoa(int(port))
	if len(config["listenaddress"]) == 0 {
		return slices.Contains(config["port"], number)
	}
	for _, addr := range config["listenaddress"] {
		if strings.HasSuffix(addr, ":"+number) {
			return true
		}
	}
	return false
}

// AuthenticationMethods separates alternatives with spaces and required
// methods with commas. A standalone alternative can bypass an MFA requirement.
func allowsSingleMethod(methods []string, method string) bool {
	for _, alternative := range methods {
		// A device suffix like ":pam" is part of the method, not a second factor.
		name, _, _ := strings.Cut(alternative, ":")
		if alternative == "any" || (!strings.Contains(alternative, ",") && name == method) {
			return true
		}
	}
	return len(methods) == 0
}

func legacyAlgorithmWarnings(config map[string][]string) []string {
	weak := ssh.InsecureAlgorithms()
	// Include legacy OpenSSH algorithms that x/crypto/ssh doesn't implement.
	weak.Ciphers = append(weak.Ciphers, "aes192-cbc", "aes256-cbc", "blowfish-cbc", "cast128-cbc", "rijndael-cbc@lysator.liu.se")
	weak.MACs = append(weak.MACs, "hmac-md5", "hmac-md5-96", "hmac-md5-etm@openssh.com", "hmac-md5-96-etm@openssh.com", "hmac-sha1-96-etm@openssh.com")
	weak.PublicKeyAuths = append(weak.PublicKeyAuths, ssh.CertAlgoRSAv01, ssh.InsecureCertAlgoDSAv01)

	var warnings []string
	for _, rule := range []struct {
		directive  string
		algorithms []string
	}{
		{"Ciphers", weak.Ciphers},
		{"KexAlgorithms", weak.KeyExchanges},
		{"MACs", weak.MACs},
		{"HostKeyAlgorithms", weak.HostKeys},
		{"PubkeyAcceptedAlgorithms", weak.PublicKeyAuths},
		{"PubkeyAcceptedKeyTypes", weak.PublicKeyAuths},
	} {
		var found []string
		for _, list := range config[strings.ToLower(rule.directive)] {
			for algorithm := range strings.SplitSeq(list, ",") {
				if slices.Contains(rule.algorithms, algorithm) {
					found = append(found, algorithm)
				}
			}
		}
		if len(found) > 0 {
			warnings = append(warnings, fmt.Sprintf("Remove legacy entries (%s) from %s.", strings.Join(found, ", "), rule.directive))
		}
	}
	return warnings
}
