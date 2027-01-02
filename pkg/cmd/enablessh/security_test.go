package enablessh

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigWarnings(t *testing.T) {
	const base = "Port 22\nCiphers chacha20-poly1305@openssh.com,aes256-ctr\n"
	const both = base + "PasswordAuthentication yes\nKbdInteractiveAuthentication yes\n"
	tests := []struct {
		name   string
		config string
		want   []string
	}{
		{
			name: "modern OpenSSH",
			config: base + `ListenAddress [::]:22
PasswordAuthentication no
KbdInteractiveAuthentication no
AuthenticationMethods any
PermitRootLogin prohibit-password
PermitEmptyPasswords no
PubkeyAuthentication yes
KexAlgorithms curve25519-sha256,diffie-hellman-group14-sha256
MACs hmac-sha2-512-etm@openssh.com
HostKeyAlgorithms ssh-ed25519,rsa-sha2-512
PubkeyAcceptedAlgorithms rsa-sha2-256-cert-v01@openssh.com`,
		},
		{
			name:   "password enabled by default",
			config: base + "passwordauthentication yes\nauthenticationmethods any",
			want:   []string{"password-only login"},
		},
		{
			name:   "password enabled as a second factor",
			config: both + "AuthenticationMethods publickey,password keyboard-interactive:pam,publickey",
		},
		{
			name:   "password plus a required PAM challenge",
			config: both + "AuthenticationMethods password,keyboard-interactive:pam",
		},
		{
			name:   "key plus a required PAM challenge",
			config: both + "AuthenticationMethods publickey,keyboard-interactive:pam",
		},
		{
			name:   "password enabled but login policy only uses keys",
			config: base + "PasswordAuthentication yes\nAuthenticationMethods publickey",
		},
		{
			name:   "password is an alternative to MFA",
			config: both + "AuthenticationMethods publickey,keyboard-interactive:pam password",
			want:   []string{"password-only login"},
		},
		{
			name:   "keyboard interactive may allow passwords",
			config: base + "PasswordAuthentication no\nKbdInteractiveAuthentication yes\nAuthenticationMethods any",
			want:   []string{"KbdInteractiveAuthentication"},
		},
		{
			name:   "standalone PAM challenge via old directive",
			config: base + "passwordauthentication no\nchallengeresponseauthentication yes\nauthenticationmethods keyboard-interactive:pam",
			want:   []string{"KbdInteractiveAuthentication"},
		},
		{
			name:   "other login risks",
			config: base + "passwordauthentication yes\npermitemptypasswords yes\npermitrootlogin yes\npubkeyauthentication no",
			want:   []string{"PasswordAuthentication", "PermitEmptyPasswords", "PubkeyAuthentication"},
		},
		{
			name:   "different port",
			config: "port 2222\npasswordauthentication yes\nciphers aes256-cbc",
			want:   []string{"port"},
		},
		{
			name:   "explicit address takes precedence over Port",
			config: base + "listenaddress 0.0.0.0:2222\npasswordauthentication yes",
			want:   []string{"port"},
		},
		{
			name:   "matching second listen address",
			config: "port 2222\nlistenaddress 0.0.0.0:2222\nlistenaddress [::]:22\nciphers aes128-ctr\npasswordauthentication yes",
			want:   []string{"PasswordAuthentication"},
		},
		{
			name:   "truncated output",
			config: "port 22\npasswordauthentication\n\nciphers",
			want:   []string{"Could not verify"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := configWarnings([]byte(tt.config), 22, "ubuntu", "ubuntu")
			if len(got) != len(tt.want) {
				t.Fatalf("got %q, want warnings for %q", got, tt.want)
			}
			text := strings.Join(got, "\n")
			for _, want := range tt.want {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q in warnings %q", want, got)
				}
			}
		})
	}
}

func TestConfigWarningsNamesOnlyLegacyAlgorithms(t *testing.T) {
	const config = `port 22
passwordauthentication no
ciphers aes256-ctr,3des-cbc,aes256-cbc,arcfour128
kexalgorithms diffie-hellman-group14-sha256,diffie-hellman-group14-sha1
macs hmac-md5-etm@openssh.com,hmac-sha2-256,hmac-sha1-96
hostkeyalgorithms ssh-ed25519,ssh-rsa
pubkeyacceptedalgorithms rsa-sha2-512,ssh-dss
pubkeyacceptedkeytypes ssh-rsa-cert-v01@openssh.com`
	warnings := configWarnings([]byte(config), 22, "ubuntu", "ubuntu")
	got := strings.Join(warnings, "\n")
	for _, want := range []string{
		"3des-cbc", "aes256-cbc", "arcfour128", "diffie-hellman-group14-sha1",
		"hmac-md5-etm@openssh.com", "hmac-sha1-96", "ssh-dss", "ssh-rsa-cert-v01@openssh.com",
		"HostKeyAlgorithms", "PubkeyAcceptedAlgorithms", "PubkeyAcceptedKeyTypes",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in warnings %q", want, warnings)
		}
	}
	for _, modern := range []string{"aes256-ctr", "group14-sha256", "hmac-sha2-256", "ssh-ed25519", "rsa-sha2-512"} {
		if strings.Contains(got, modern) {
			t.Errorf("unexpected %q in warnings %q", modern, warnings)
		}
	}
}

func TestSSHSecurityWarnings(t *testing.T) {
	for _, tt := range []struct {
		name, script string
		want         []string
	}{
		{
			name: "port defaults allow passwords even if the selected user requires MFA",
			script: `echo 'port 2222'
echo 'ciphers aes256-ctr'
echo 'passwordauthentication yes'
case "$3" in
  lport=2222,user=alice) echo 'authenticationmethods publickey,password' ;;
  *) echo 'authenticationmethods any' ;;
esac`,
			want: []string{"password-only login"},
		},
		{
			name: "checks port defaults and both Match contexts",
			script: `echo 'port 2222'
echo 'ciphers aes256-ctr,3des-cbc'
case "$*" in
  "-G -C lport=2222") echo 'passwordauthentication no' ;;
  "-G -C lport=2222,user=root") echo 'passwordauthentication no'; echo 'permitrootlogin yes' ;;
  "-G -C lport=2222,user=alice") echo 'passwordauthentication yes' ;;
  *) exit 1 ;;
esac`,
			want: []string{"3des-cbc", "PermitRootLogin", "PasswordAuthentication"},
		},
		{
			name: "old sshd reads stdin key and root restrictions supersede defaults",
			script: `[ "$1 $2 $3 $4" = "-T -h /dev/stdin -C" ] || exit 1
read -r header
[ "$header" = "-----BEGIN OPENSSH PRIVATE KEY-----" ] || exit 1
echo 'port 2222'
echo 'ciphers aes256-ctr'
case "$5" in
  lport=2222,user=root) echo 'permitrootlogin no'; echo 'pubkeyauthentication no'; echo 'passwordauthentication yes' ;;
  *) echo 'permitrootlogin yes'; echo 'passwordauthentication no' ;;
esac`,
		},
		{
			name:   "failure warns once without exposing daemon output",
			script: "echo secret >&2; exit 1",
			want:   []string{"Could not verify"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := t.TempDir()
			if err := os.WriteFile(filepath.Join(path, "sshd"), []byte("#!/bin/sh\n"+tt.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", path)
			warnings := sshSecurityWarnings(t.Context(), "alice", 2222)
			output := strings.Join(warnings, "\n")
			if len(warnings) != len(tt.want) || strings.Contains(output, "secret") {
				t.Fatalf("got %q, want warnings for %q", warnings, tt.want)
			}
			for _, want := range tt.want {
				if !strings.Contains(output, want) {
					t.Errorf("missing %q in %q", want, output)
				}
			}
		})
	}
}
