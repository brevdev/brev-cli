package ssh

import (
	"testing"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/environment"
)

func TestSSHConfigParityForDevPlaneWorkspaces(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hostProxy string
		container bool
	}{
		{name: "direct VM"},
		{name: "Cloudflare VM", hostProxy: "host-tunnel.example"},
		{name: "Cloudflare Compose", hostProxy: "host-tunnel.example", container: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := &devplanev1.Environment{
				EnvironmentId: "env-1", Name: "box",
				Instance: &devplanev1.Instance{PublicDns: "provider.example", SshUser: "ubuntu", SshPort: 22},
			}
			if tc.hostProxy != "" {
				env.SysUsers = []*devplanev1.SysUser{{
					UserType: devplanev1.UserType_USER_TYPE_HOST, Username: "ubuntu", Port: 22, SshProxyHostname: tc.hostProxy,
				}}
			}
			legacy := entity.Workspace{
				ID: "env-1", Name: "box", DNS: "provider.example",
				SSHUser: "ubuntu", SSHPort: 22, SSHProxyHostname: tc.hostProxy,
				HostSSHUser: "ubuntu", HostSSHPort: 22, HostSSHProxyHostname: tc.hostProxy,
			}
			if tc.container {
				env.SysUsers = append(env.SysUsers, &devplanev1.SysUser{
					UserType: devplanev1.UserType_USER_TYPE_CONTAINER, Username: "root", Port: 2222,
					SshProxyHostname: "compose-tunnel.example",
				})
				legacy.SSHUser, legacy.SSHPort, legacy.SSHProxyHostname = "root", 2222, "compose-tunnel.example"
			}
			want, err := makeSSHConfigEntryV2(legacy, "/tmp/brev-key", "/tmp/cloudflared", true, false)
			require.NoError(t, err)
			got, err := makeSSHConfigEntryV2(environment.AsWorkspace(env), "/tmp/brev-key", "/tmp/cloudflared", true, false)
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}
