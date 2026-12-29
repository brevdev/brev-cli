package open

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsEditorType(t *testing.T) {
	valid := []string{"code", "cursor", "windsurf", "terminal", "tmux"}
	for _, v := range valid {
		if !isEditorType(v) {
			t.Errorf("expected %q to be valid editor type", v)
		}
	}

	invalid := []string{"vim", "emacs", "vscode", "Code", "", "ssh"}
	for _, v := range invalid {
		if isEditorType(v) {
			t.Errorf("expected %q to NOT be valid editor type", v)
		}
	}
}

func TestGetEditorName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"code", "VSCode"},
		{"cursor", "Cursor"},
		{"windsurf", "Windsurf"},
		{"terminal", "Terminal"},
		{"tmux", "tmux"},
		{"unknown", "VSCode"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := getEditorName(tt.input)
			if got != tt.want {
				t.Errorf("getEditorName(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

type openKeyStore struct{ dir string }

func (s openKeyStore) GetPrivateKeyPath() (string, error) {
	return filepath.Join(s.dir, ".brev", "brev.pem"), nil
}

func fakeOpenSSH(t *testing.T, script string) openKeyStore {
	t.Helper()
	store := openKeyStore{dir: t.TempDir()}
	key, err := store.GetPrivateKeyPath()
	require.NoError(t, err)
	t.Setenv("TEST_KEY", key)
	t.Setenv("PATH", store.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	require.NoError(t, os.WriteFile(filepath.Join(store.dir, "ssh"), []byte("#!/bin/sh\n"+script), 0o755))
	return store
}

func TestOpenStopsAfterThreeMissingSSHEntries(t *testing.T) {
	store := fakeOpenSSH(t, `
if [ "$1" = "-G" ]; then
    echo lookup >> "$0.lookups"
    echo "hostname my-box"
    echo "identityfile $TEST_KEY"
    echo "brev: could not issue ssh certificate: forbidden" >&2
    exit 0
fi
echo connected > "$0.connected"
`)
	refreshes := 0
	err := waitForSSHToBeAvailable(terminal.New(), store, "my-box", func(context.Context) error {
		refreshes++
		return nil
	}, 10*time.Second)

	require.ErrorContains(t, err, "no Brev SSH config entry for my-box")
	assert.Contains(t, err.Error(), "could not issue ssh certificate: forbidden")
	assert.Equal(t, 2, refreshes)
	lookups, err := os.ReadFile(filepath.Join(store.dir, "ssh.lookups"))
	require.NoError(t, err)
	assert.Equal(t, "lookup\nlookup\nlookup\n", string(lookups))
	assert.NoFileExists(t, filepath.Join(store.dir, "ssh.connected"))
}

func TestOpenKeepsWaitingForUnpublishedSSHAddress(t *testing.T) {
	store := fakeOpenSSH(t, `
if [ "$1" = "-G" ]; then
    echo "identityfile $TEST_KEY"
    if [ -f "$0.ready" ]; then
        echo "hostname host.example.com"
    else
        echo "hostname -"
    fi
    exit 0
fi
if [ ! -f "$0.ready" ]; then
    echo "ssh: Could not resolve hostname -: Name or service not known" >&2
    exit 255
fi
echo connected >> "$0.connections"
`)
	var lookups, addresses []string
	refresh := workspaceSSHRefresh("ws-1", func(id string) (*entity.Workspace, error) {
		lookups = append(lookups, id)
		ws := &entity.Workspace{ID: id, Status: entity.Running}
		if len(lookups) == 3 {
			ws.SSHHostname = "host.example.com"
		}
		return ws, nil
	}, func(ws entity.Workspace) error {
		addresses = append(addresses, ws.SSHHostname)
		if ws.SSHHostname != "" {
			return os.WriteFile(filepath.Join(store.dir, "ssh.ready"), nil, 0o600)
		}
		return nil
	})

	err := waitForSSHToBeAvailable(terminal.New(), store, "my-box", refresh, 10*time.Second)

	require.NoError(t, err)
	assert.Equal(t, []string{"ws-1", "ws-1", "ws-1"}, lookups)
	assert.Equal(t, []string{"", "", "host.example.com"}, addresses)
	connections, err := os.ReadFile(filepath.Join(store.dir, "ssh.connections"))
	require.NoError(t, err)
	assert.Equal(t, "connected\n", string(connections))
}

func TestOpenDeadlineIncludesSlowRefresh(t *testing.T) {
	store := fakeOpenSSH(t, `echo "hostname my-box"`)
	started := make(chan struct{})
	release := make(chan struct{})
	defer close(release)

	start := time.Now()
	err := waitForSSHToBeAvailable(terminal.New(), store, "my-box", func(context.Context) error {
		close(started)
		select {
		case <-release:
		case <-time.After(5 * time.Second):
		}
		return nil
	}, time.Second)

	require.ErrorContains(t, err, "timed out after 1s waiting for SSH to my-box")
	assert.Less(t, time.Since(start), 3*time.Second)
	select {
	case <-started:
	default:
		t.Fatal("expected a refresh before the deadline")
	}
}

func TestOpenDoesNotWriteAfterWorkspaceLookupIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	refresh := workspaceSSHRefresh("ws-1", func(id string) (*entity.Workspace, error) {
		cancel()
		return &entity.Workspace{ID: id, Status: entity.Running}, nil
	}, func(entity.Workspace) error {
		t.Fatal("a late workspace lookup must not rewrite the SSH config")
		return nil
	})

	require.ErrorIs(t, refresh(ctx), context.Canceled)
}

func TestOpenReportsSingleLineSSHError(t *testing.T) {
	store := fakeOpenSSH(t, `
if [ "$1" = "-G" ]; then
    echo "identityfile $TEST_KEY"
    echo "hostname host.example.com"
    exit 0
fi
echo "Host key verification failed." >&2
exit 255
`)

	err := waitForSSHToBeAvailable(terminal.New(), store, "my-box", nil, 10*time.Second)

	require.ErrorContains(t, err, "Host key verification failed.")
}
