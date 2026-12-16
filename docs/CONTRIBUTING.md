# Development

## Build

`make fast-build` builds a binary for your current machine used for testing/experimentation
`make ci` runs all linters and tests
`make build` runs a full release build (does not release)

## example .env file

```
VERSION=unknown
BREV_API_URL=http://localhost:8080
# BREV_API_URL=<your backend>
```

## running a command against a brev-deploy workspace

```
make && BREV_API_URL=`brev ls | grep brev-deploy | awk '{ print "https://8080-"$3 }'` ./brev start https://gitlab.com/reedrichards/hn
```

## adding new commands

to generate a new file in `pkg/cmd/<command>` run:

```
make new-cmd name=<command>
```
in `pkg/cmd/<command>` you should see an output similar to:

```go
package envsetup

import (
	"github.com/spf13/cobra"

	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/terminal"
)

type envsetupStore interface{}

func NewCMDenvsetup(t *terminal.Terminal, store envsetupStore) *cobra.Command {
	cmd := &cobra.Command{
		Use:                   "envsetup",
		DisableFlagsInUseLine: true,
		Short:                 "TODO",
		Long:                  "TODO",
		Example:               "TODO",
		RunE: func(cmd *cobra.Command, args []string) error {
			err := Runenvsetup(t, args, store)
			if err != nil {
				return breverrors.WrapAndTrace(err)
			}
			return nil
		},
	}
	return cmd
}

func Runenvsetup(t *terminal.Terminal, args []string, store envsetupStore) error {
	return nil
}
```

after you have implemented `Runenvsetup`, add the command to `pkg/cmd/cmd.go`

```diff
diff --git a/pkg/cmd/cmd.go b/pkg/cmd/cmd.go
index a33540c..b03d5f2 100644
--- a/pkg/cmd/cmd.go
+++ b/pkg/cmd/cmd.go
@@ -23,6 +23,7 @@ import (
        "github.com/brevdev/brev-cli/pkg/cmd/portforward"
        "github.com/brevdev/brev-cli/pkg/cmd/profile"
        "github.com/brevdev/brev-cli/pkg/cmd/proxy"
+       "github.com/brevdev/brev-cli/pkg/cmd/envsetup"
        "github.com/brevdev/brev-cli/pkg/cmd/refresh"
        "github.com/brevdev/brev-cli/pkg/cmd/reset"
        "github.com/brevdev/brev-cli/pkg/cmd/runtasks"
@@ -243,6 +244,7 @@ func createCmdTree(cmd *cobra.Command, t *terminal.Terminal, loginCmdStore *stor
        cmd.AddCommand(healthcheck.NewCmdHealthcheck(t, noLoginCmdStore))

        cmd.AddCommand(setupworkspace.NewCmdSetupWorkspace(noLoginCmdStore))
+       cmd.AddCommand(envsetupNewCMDenvsetup.(t, loginCmdStore))
 }

 func hasHousekeepingCommands(cmd *cobra.Command) bool {
```

```
<!-- Insert title here -->
#
## SYNOPSIS

## DESCRIPTION

## EXAMPLE

## SEE ALSO

```

Don't forget to add a debug command to `.vscode/launch.json`

### Terminal

- `make` - execute the build pipeline.
- `make help` - print help for the [Make targets](Makefile).

### Visual Studio Code

`F1` → `Tasks: Run Build Task (Ctrl+Shift+B or ⇧⌘B)` to execute the build pipeline.


## Release

make a patch release

```
make version-bump-patch
```

make a minor release

```
make version-bump-minor
```

make a major release

```
make version-bump-major
```


## Tests

Run the test suite with the race detector and coverage:

```sh
make test
```

Run the focused CLI lifecycle unit tests:

```sh
go test -race ./pkg/cmd/gpucreate ./pkg/cmd/shell ./pkg/cmd/delete
```

Use fake stores for command decisions and local HTTP test servers or mocked
transports for API requests. Shell unit tests inject SSH execution, refresh,
and readiness checks so they require no Docker, SSH server, or credentials.

Lifecycle integration tests and a separate Docker SSH smoke test are tracked
in [BRE2-1783](https://linear.app/nvidia/issue/BRE2-1783/add-cli-lifecycle-integration-tests-and-a-docker-ssh-smoke-test).

## Maintainance

Remember to update Go version in [.github/workflows](.github/workflows), [Makefile](Makefile) and [devcontainer.json](.devcontainer/devcontainer.json).

Notable files:

- [devcontainer.json](.devcontainer/devcontainer.json) - Visual Studio Code Remote Container configuration,
- [.github/workflows](.github/workflows) - GitHub Actions workflows,
- [.github/dependabot.yml](.github/dependabot.yml) - Dependabot configuration,
- [.vscode](.vscode) - Visual Studio Code configuration files,
- [.golangci.yml](.golangci.yml) - golangci-lint configuration,
- [.goreleaser.yml](.goreleaser.yml) - GoReleaser configuration,
- [Dockerfile](Dockerfile) - Dockerfile used by GoReleaser to create a container image,
- [Makefile](Makefile) - Make targets used for development, [CI build](.github/workflows) and [.vscode/tasks.json](.vscode/tasks.json),
- [go.mod](go.mod) - [Go module definition](https://github.com/golang/go/wiki/Modules#gomod),
- [tools.go](tools.go) - [build tools](https://github.com/golang/go/wiki/Modules#how-can-i-track-tool-dependencies-for-a-module).

## Note for admins

default configuration is broken for admins, add this config to your `~/.brev/config.yaml`

```yaml
feature:
  not_admin: true
  service_mesh: false
```
