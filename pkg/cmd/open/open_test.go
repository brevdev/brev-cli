package open

import (
	"os"
	"path/filepath"
	"testing"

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

func TestOpenWaitsForMissingSSHEntry(t *testing.T) {
	store := fakeOpenSSH(t, `
if [ "$1" = "-G" ]; then
    echo "identityfile $TEST_KEY"
    if [ -f "$0.ready" ]; then
        echo "hostname host.example.com"
    else
        echo "hostname my-box"
    fi
    exit 0
fi
if [ ! -f "$0.ready" ]; then
    echo "connected before the Brev entry appeared" >&2
    exit 255
fi
echo connected >> "$0.connections"
`)
	refreshes := 0
	err := waitForSSHToBeAvailable(terminal.New(), store, "my-box", func() error {
		refreshes++
		require.LessOrEqual(t, refreshes, 3)
		// Open must keep waiting beyond the usual three attempts.
		if refreshes == 3 {
			require.NoError(t, os.WriteFile(filepath.Join(store.dir, "ssh.ready"), nil, 0o600))
		}
		return nil
	})

	require.NoError(t, err)
	assert.Equal(t, 3, refreshes)
	connections, err := os.ReadFile(filepath.Join(store.dir, "ssh.connections"))
	require.NoError(t, err)
	assert.Equal(t, "connected\n", string(connections))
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

	err := waitForSSHToBeAvailable(terminal.New(), store, "my-box", nil)

	require.ErrorContains(t, err, "Host key verification failed.")
}
