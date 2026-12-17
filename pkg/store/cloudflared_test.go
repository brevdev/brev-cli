package store

import (
	"testing"

	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/config"
	"github.com/brevdev/brev-cli/pkg/files"
	"github.com/fatih/color"
	"github.com/stretchr/testify/assert"
)

func makeCloudflare() Cloudflared {
	conf := config.NewConstants()
	fs := files.AppFs
	authenticator := auth.StandardLogin("", nil)
	// super annoying. this is needed to make the import stay
	_ = color.New(color.FgYellow, color.Bold).SprintFunc()

	fsStore := NewBasicStore().
		WithFileSystem(fs)
	loginAuth := auth.NewLoginAuth(fsStore, authenticator)

	loginCmdStore := fsStore.WithNoAuthHTTPClient(
		NewNoAuthHTTPClient(conf.GetBrevAPIURl()),
	).
		WithAuth(loginAuth, WithDebug(conf.GetDebugHTTP()))
	return Cloudflared{
		store: loginCmdStore,
	}
}

func TestTask_DownloadCloudflaredBinary(t *testing.T) {
	client := makeCloudflare()

	err := client.DownloadCloudflaredBinaryIfItDNE()
	assert.NoError(t, err)
}
