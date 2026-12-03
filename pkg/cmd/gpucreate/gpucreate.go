// Package gpucreate provides a command to create GPU instances with retry logic
package gpucreate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"

	"github.com/brevdev/brev-cli/pkg/cmd/gpusearch"
	"github.com/brevdev/brev-cli/pkg/cmd/util"
	"github.com/brevdev/brev-cli/pkg/config"
	"github.com/brevdev/brev-cli/pkg/entity"
	"github.com/brevdev/brev-cli/pkg/environment"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/names"
	"github.com/brevdev/brev-cli/pkg/ssh"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/spf13/cobra"
)

var (
	long = `Create GPU instances with automatic retry across multiple instance types.

This command attempts to create GPU instances, trying different instance types
until the desired number of instances are successfully created. Instance types
can be specified directly, piped from 'brev search' (with --stdin), or auto-selected using defaults.

Search Filters:
You can use the same filter flags as 'brev search' to control which GPU types
are considered. If no instance types are specified (no --type flag and no --stdin input),
the command automatically searches for GPUs matching either your filters or defaults:
  - Minimum 20GB total VRAM (--min-total-vram)
  - Minimum 500GB disk (--min-disk)
  - Compute capability 8.0+ (--min-capability)
  - Boot time under 7 minutes (--max-boot-time, only when no filters set)
Results are sorted by price (cheapest first) unless --sort is specified.

Retry and Fallback Logic:
When multiple instance types are provided (via --type or piped --stdin input), the command
tries to create ALL instances using the first type before falling back to the next:

  1. Try first type for all instances (using --parallel workers if specified)
  2. If first type succeeds for all instances, done
  3. If first type fails for some instances, try second type for remaining instances
  4. Continue until all instances are created or all types are exhausted

If the organization is out of credits, the command stops. If a type is rejected
for the organization's hourly spending limit, or because its credits can't cover
30 minutes of that type, only the cheaper types left in the list are tried.

Example with --count 2 and types [A, B]:
  - Try A for instance-1 → success
  - Try A for instance-2 → success
  - Done! (both instances use type A)

If type A fails for instance-2:
  - Try A for instance-1 → success
  - Try A for instance-2 → fail
  - Try B for instance-2 → success
  - Done! (instance-1 uses A, instance-2 uses B)

Startup Scripts:
You can attach a startup script that runs when the instance boots using the
--startup-script flag. The script can be provided as:
  - An inline string: --startup-script 'pip install torch'
  - A file path (prefix with @): --startup-script @setup.sh
  - An absolute file path: --startup-script @/path/to/setup.sh`

	example = `
  # Create an instance using smart defaults (sorted by price)
  brev create my-instance

  # Create with a specific GPU type
  brev create my-instance --type g5.xlarge

  # Try multiple types in order (fallback chain)
  brev create my-instance --type g5.xlarge,g5.2xlarge,g4dn.xlarge

  # Pipe from search for automatic fallback (requires --stdin)
  brev search --gpu-name A100 | brev create my-instance --stdin

  # Create multiple instances in parallel
  brev create my-cluster --count 3 --type g5.xlarge --parallel 3

  # Use search filters directly and attach a startup script
  brev create my-instance -g a100 --startup-script @setup.sh

  # Deploy a launchable with setup values
  brev create --launchable env-abc --param MODEL=llama --param PORT=8080
`
)

// GPUCreateStore defines the interface for GPU create operations
type GPUCreateStore interface {
	util.GetWorkspaceByNameOrIDErrStore
	gpusearch.GPUSearchStore
	GetActiveOrganizationOrDefault() (*entity.Organization, error)
	GetAuthTokens() (*entity.AuthTokens, error)
	GetCurrentUser() (*entity.User, error)
	GetEnvironment(ctx context.Context, environmentID string) (*devplanev1.Environment, error)
	CreateWorkspace(organizationID string, options *store.CreateWorkspacesOptions) (*entity.Workspace, error)
	DeleteWorkspace(workspaceID string) (*entity.Workspace, error)
	GetAllInstanceTypesWithCloudCreds(orgID string) (*gpusearch.AllInstanceTypesResponse, error)
	GetLaunchable(launchableID string) (*store.LaunchableResponse, error)
	GetLaunchableLifeCycleScript(launchableID, scriptID string) (*store.LifeCycleScriptResponse, error)
	RedeemCouponCode(organizationID string, code string) (*store.RedeemCouponCodeResponse, error)
}

// Default filter values for automatic GPU selection
const (
	defaultMinTotalVRAM  = 20.0  // GB
	defaultMinDisk       = 500.0 // GB
	defaultMinCapability = 8.0
	defaultMaxBootTime   = 7 // minutes
)

// CreateResult holds the result of a workspace creation attempt
type CreateResult struct {
	Workspace    *entity.Workspace
	InstanceType string
	Error        error
}

// searchFilterFlags holds the search filter flag values for create
type searchFilterFlags struct {
	gpuName       string
	provider      string
	minVRAM       float64
	minTotalVRAM  float64
	minCapability float64
	minDisk       float64
	maxBootTime   int
	stoppable     bool
	rebootable    bool
	flexPorts     bool
	sortBy        string
	descending    bool
}

// hasUserFilters returns true if the user specified any search filter flags
func (f *searchFilterFlags) hasUserFilters() bool {
	return f.gpuName != "" || f.provider != "" || f.minVRAM > 0 || f.minTotalVRAM > 0 ||
		f.minCapability > 0 || f.minDisk > 0 || f.maxBootTime > 0 ||
		f.stoppable || f.rebootable || f.flexPorts
}

// NewCmdGPUCreate creates the gpu-create command
func NewCmdGPUCreate(t *terminal.Terminal, gpuCreateStore GPUCreateStore) *cobra.Command { //nolint:gocognit,gocyclo,funlen // easier to read as one function
	var name string
	var instanceTypes string
	var readStdin bool
	var count int
	var parallel int
	var detached bool
	var timeout int
	var startupScript string
	var dryRun bool
	var mode string
	var jupyter bool
	var containerImage string
	var composeFile string
	var launchable string
	var launchableParams []string
	var filters searchFilterFlags

	cmd := &cobra.Command{
		Annotations:           map[string]string{"workspace": ""},
		Use:                   "create [name]",
		Aliases:               []string{"provision"},
		DisableFlagsInUseLine: true,
		Short:                 "Create GPU instances with automatic retry",
		Long:                  long,
		Example:               example,
		RunE: func(cmd *cobra.Command, args []string) error {
			// Accept name as positional arg or --name flag
			if len(args) > 0 && name == "" {
				name = args[0]
			}

			launchableID, err := parseLaunchableID(launchable)
			if err != nil {
				return err
			}

			warnLaunchableFlagConflicts(cmd, t, launchableID)

			if launchableID == "" {
				if err := validateBuildMode(mode, containerImage, composeFile); err != nil {
					return err
				}
			}

			launchableInfo, err := fetchAndDisplayLaunchable(gpuCreateStore, t, launchableID)
			if err != nil {
				return err
			}

			parameterValues, err := parseLaunchableParameterValues(launchableParams)
			if err != nil {
				return err
			}
			if launchableID == "" && len(parameterValues) > 0 {
				return breverrors.NewValidationError("--param can only be used with --launchable")
			}
			parameterBindings, err := resolveLaunchableParameterBindings(launchableInfo, parameterValues)
			if err != nil {
				return err
			}

			// Default workspace name from launchable with random suffix for uniqueness
			if name == "" && launchableInfo != nil {
				name = fmt.Sprintf("%s-%05d", ssh.SanitizeNodeName(launchableInfo.Name), rand.IntN(100000)) //nolint:gosec // not security-sensitive
			}

			err = validateArgs(name, count)
			if err != nil {
				return err
			}

			types, err := parseInstanceTypes(instanceTypes, readStdin, os.Stdin)
			if err != nil {
				return breverrors.WrapAndTrace(err)
			}

			scriptContent, err := parseStartupScript(startupScript)
			if err != nil {
				return breverrors.WrapAndTrace(err)
			}

			opts := GPUCreateOptions{
				Name:              name,
				InstanceTypes:     types,
				Count:             count,
				Parallel:          max(1, parallel),
				Detached:          detached,
				Timeout:           time.Duration(timeout) * time.Second,
				StartupScript:     scriptContent,
				Mode:              mode,
				Jupyter:           jupyter,
				JupyterSet:        cmd.Flags().Changed("jupyter"),
				ContainerImage:    containerImage,
				ComposeFile:       composeFile,
				LaunchableID:      launchableID,
				LaunchableInfo:    launchableInfo,
				ParameterBindings: parameterBindings,
			}

			opts.InstanceTypes, err = resolveInstanceTypes(cmd, gpuCreateStore, opts, types, &filters)
			if err != nil {
				return err
			}

			if dryRun {
				return runDryRun(t, gpuCreateStore, opts.Name, opts.InstanceTypes, &filters)
			}

			return RunGPUCreate(cmd.Context(), t, gpuCreateStore, opts)
		},
	}

	registerCreateFlags(cmd, &name, &instanceTypes, &readStdin, &count, &parallel, &detached, &timeout, &startupScript, &dryRun, &mode, &jupyter, &containerImage, &composeFile, &launchable, &launchableParams, &filters)

	return cmd
}

func validateArgs(name string, count int) error {
	if err := names.ValidateNodeName(name); err != nil {
		return breverrors.WrapAndTrace(err)
	}

	if count < 1 {
		return breverrors.NewValidationError("--count must be at least 1")
	}
	return nil
}

// registerCreateFlags registers all flags for the create command
func registerCreateFlags(cmd *cobra.Command, name, instanceTypes *string, readStdin *bool, count, parallel *int, detached *bool, timeout *int, startupScript *string, dryRun *bool, mode *string, jupyter *bool, containerImage, composeFile, launchable *string, launchableParams *[]string, filters *searchFilterFlags) {
	cmd.Flags().StringVarP(name, "name", "n", "", "Base name for the instances (or pass as first argument)")
	cmd.Flags().StringVarP(instanceTypes, "type", "t", "", "Comma-separated list of instance types to try")
	cmd.Flags().BoolVar(readStdin, "stdin", false, "Read instance types from stdin (opt-in; e.g. brev search | brev create <name> --stdin)")
	cmd.Flags().IntVarP(count, "count", "c", 1, "Number of instances to create")
	cmd.Flags().IntVarP(parallel, "parallel", "p", 1, "Number of parallel creation attempts")
	cmd.Flags().BoolVarP(detached, "detached", "d", false, "Don't wait for instances to be ready")
	cmd.Flags().IntVar(timeout, "timeout", 300, "Timeout in seconds for each instance to become ready")
	cmd.Flags().StringVarP(startupScript, "startup-script", "s", "", "Startup script to run on instance (string or @filepath)")
	cmd.Flags().BoolVar(dryRun, "dry-run", false, "Show matching instance types without creating anything")

	// Build mode flags
	cmd.Flags().StringVarP(mode, "mode", "m", "vm", "Build mode: vm (default), k8s, container, compose")
	cmd.Flags().BoolVar(jupyter, "jupyter", true, "Install Jupyter (default true for vm/k8s modes)")
	cmd.Flags().StringVar(containerImage, "container-image", "", "Container image URL (required for container mode)")
	cmd.Flags().StringVar(composeFile, "compose-file", "", "Docker compose file path or URL (required for compose mode)")
	cmd.Flags().StringVarP(launchable, "launchable", "l", "", "Launchable ID or URL to deploy (e.g., env-XXX or console URL)")
	cmd.Flags().StringArrayVar(launchableParams, "param", nil, "Launchable setup value NAME=VALUE (repeatable)")

	cmd.Flags().StringVarP(&filters.gpuName, "gpu-name", "g", "", "Filter by GPU name (e.g., A100, H100)")
	cmd.Flags().StringVar(&filters.provider, "provider", "", "Filter by provider/cloud (e.g., aws, gcp)")
	cmd.Flags().Float64VarP(&filters.minVRAM, "min-vram", "v", 0, "Minimum VRAM per GPU in GB")
	cmd.Flags().Float64Var(&filters.minTotalVRAM, "min-total-vram", 0, "Minimum total VRAM in GB")
	cmd.Flags().Float64Var(&filters.minCapability, "min-capability", 0, "Minimum GPU compute capability (e.g., 8.0)")
	cmd.Flags().Float64Var(&filters.minDisk, "min-disk", 0, "Minimum disk size in GB")
	cmd.Flags().IntVar(&filters.maxBootTime, "max-boot-time", 0, "Maximum boot time in minutes")
	cmd.Flags().BoolVar(&filters.stoppable, "stoppable", false, "Only use instances that can be stopped/restarted")
	cmd.Flags().BoolVar(&filters.rebootable, "rebootable", false, "Only use instances that can be rebooted")
	cmd.Flags().BoolVar(&filters.flexPorts, "flex-ports", false, "Only use instances with configurable firewall rules")
	cmd.Flags().StringVar(&filters.sortBy, "sort", "price", "Sort instance preference by: price, vram, boot-time, etc.")
	cmd.Flags().BoolVar(&filters.descending, "desc", false, "Sort in descending order")
}

// InstanceSpec holds an instance type and its target disk size
type InstanceSpec struct {
	Type   string
	DiskGB float64 // Target disk size in GB, 0 means use default
}

// GPUCreateOptions holds the options for GPU instance creation
type GPUCreateOptions struct {
	Name              string
	InstanceTypes     []InstanceSpec
	Count             int
	Parallel          int
	Detached          bool
	Timeout           time.Duration
	StartupScript     string
	Mode              string
	Jupyter           bool
	JupyterSet        bool // whether --jupyter was explicitly set
	ContainerImage    string
	ComposeFile       string
	LaunchableID      string
	LaunchableInfo    *store.LaunchableResponse // populated when LaunchableID is set
	ParameterBindings []store.ParameterBinding
}

// parseLaunchableID extracts a launchable ID from either a raw ID (env-XXX) or
// a console URL (https://console.brev.dev/launchable/deploy?launchableID=env-XXX)
func parseLaunchableID(input string) (string, error) {
	if input == "" {
		return "", nil
	}
	// Check if it looks like a URL
	if strings.HasPrefix(input, "http://") || strings.HasPrefix(input, "https://") {
		u, err := url.Parse(input)
		if err != nil {
			return "", fmt.Errorf("invalid launchable URL: %w", err)
		}
		if id := u.Query().Get("launchableID"); id != "" {
			if err := validateLaunchableID(id); err != nil {
				return "", err
			}
			return id, nil
		}
		// Check path for launchable ID (e.g., /launchables/env-XXX)
		parts := strings.Split(strings.TrimRight(u.Path, "/"), "/")
		if len(parts) > 0 {
			last := parts[len(parts)-1]
			if strings.HasPrefix(last, "env-") {
				if err := validateLaunchableID(last); err != nil {
					return "", err
				}
				return last, nil
			}
		}
		return "", fmt.Errorf("could not extract launchable ID from URL %q — expected a launchableID query parameter or env-XXX path segment", input)
	}
	if err := validateLaunchableID(input); err != nil {
		return "", err
	}
	return input, nil
}

// validateLaunchableID checks that a launchable ID is safe to use in API paths
func validateLaunchableID(id string) error {
	if strings.ContainsAny(id, "/?&#") {
		return fmt.Errorf("invalid launchable ID %q — must not contain path or query characters", id)
	}
	return nil
}

func parseLaunchableParameterValues(values []string) (map[string]string, error) {
	parsed := make(map[string]string, len(values))
	for _, value := range values {
		name, parameterValue, ok := strings.Cut(value, "=")
		name = strings.TrimSpace(name)
		if !ok || name == "" {
			return nil, breverrors.NewValidationError(fmt.Sprintf(
				"invalid --param %q: expected NAME=VALUE", value,
			))
		}
		if _, exists := parsed[name]; exists {
			return nil, breverrors.NewValidationError(fmt.Sprintf(
				"launchable parameter %q was provided more than once", name,
			))
		}
		parsed[name] = parameterValue
	}
	return parsed, nil
}

func resolveLaunchableParameterBindings(info *store.LaunchableResponse, values map[string]string) ([]store.ParameterBinding, error) {
	if info == nil {
		return nil, nil
	}

	parameters := info.BuildRequest.Parameters
	defined := make(map[string]struct{}, len(parameters))
	for _, parameter := range parameters {
		defined[parameter.Name] = struct{}{}
	}

	var problems []string
	for name := range values {
		if _, ok := defined[name]; !ok {
			problems = append(problems, fmt.Sprintf("unknown parameter %q", name))
		}
	}

	bindings := make([]store.ParameterBinding, 0, len(parameters))
	for _, parameter := range parameters {
		value := values[parameter.Name]
		if value == "" {
			value = launchableParameterDefault(parameter)
		}

		if parameter.Required && value == "" {
			problems = append(problems, fmt.Sprintf(
				"missing required parameter %q; provide --param %s=VALUE",
				parameter.Name, parameter.Name,
			))
			continue
		}
		if parameter.Choice != nil && value != "" && !slices.Contains(parameter.Choice.Choices, value) {
			problems = append(problems, fmt.Sprintf(
				"invalid value %q for %q (allowed: %s)",
				value, parameter.Name, strings.Join(parameter.Choice.Choices, ", "),
			))
			continue
		}
		if value != "" {
			bindings = append(bindings, store.ParameterBinding{Name: parameter.Name, Value: value})
		}
	}

	if len(problems) > 0 {
		return nil, breverrors.NewValidationError("invalid launchable parameters:\n  - " + strings.Join(problems, "\n  - "))
	}
	return bindings, nil
}

func launchableParameterDefault(parameter store.Parameter) string {
	if parameter.Text != nil {
		return parameter.Text.DefaultValue
	}
	if parameter.Choice != nil {
		return parameter.Choice.DefaultValue
	}
	return ""
}

// warnLaunchableFlagConflicts warns about flags that conflict with --launchable
func warnLaunchableFlagConflicts(cmd *cobra.Command, t *terminal.Terminal, launchableID string) {
	if launchableID == "" {
		return
	}

	buildFlagsSet := cmd.Flags().Changed("mode") || cmd.Flags().Changed("container-image") ||
		cmd.Flags().Changed("compose-file") || cmd.Flags().Changed("startup-script") ||
		cmd.Flags().Changed("jupyter")
	if buildFlagsSet {
		t.Vprintf("Warning: Build config flags (--mode, --container-image, --compose-file, --startup-script, --jupyter) are ignored when deploying a launchable.\n")
		t.Vprintf("The launchable defines its own build configuration.\n\n")
	}

	instanceFlagsSet := cmd.Flags().Changed("type") || cmd.Flags().Changed("gpu-name") ||
		cmd.Flags().Changed("provider") || cmd.Flags().Changed("min-vram")
	if instanceFlagsSet {
		t.Vprintf("Warning: Overriding the launchable's recommended instance configuration. This is not the recommended path and may cause issues.\n\n")
	}
}

// fetchAndDisplayLaunchable fetches launchable info and displays it to the user
func fetchAndDisplayLaunchable(gpuCreateStore GPUCreateStore, t *terminal.Terminal, launchableID string) (*store.LaunchableResponse, error) {
	if launchableID == "" {
		return nil, nil
	}

	info, err := gpuCreateStore.GetLaunchable(launchableID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch launchable %q: %w", launchableID, err)
	}

	// Inline the script body; the launchable GET only returns its id.
	if err := inlineLaunchableLifeCycleScript(gpuCreateStore, launchableID, info); err != nil {
		return nil, err
	}

	t.Vprintf("Deploying launchable: %q\n", info.Name)
	if info.Description != "" {
		t.Vprintf("Description: %s\n", info.Description)
	}
	if info.CreateWorkspaceRequest.InstanceType != "" {
		t.Vprintf("Instance type: %s\n", info.CreateWorkspaceRequest.InstanceType)
	}
	if info.CreateWorkspaceRequest.Storage != "" {
		t.Vprintf("Storage: %s\n", info.CreateWorkspaceRequest.Storage)
	}
	buildMode := launchableBuildModeName(info)
	t.Vprintf("Build mode: %s\n", buildMode)
	for _, line := range launchableParameterDisplayLines(info.BuildRequest.Parameters) {
		t.Vprintf("%s\n", line)
	}
	t.Vprintf("\n")

	return info, nil
}

func launchableParameterDisplayLines(parameters []store.Parameter) []string {
	if len(parameters) == 0 {
		return nil
	}

	required, optional := partitionLaunchableParameters(parameters)
	nameWidth := maxParameterNameWidth(parameters)

	var lines []string
	if len(required) > 0 {
		lines = append(lines, "Required Parameters:")
		lines = append(lines, formatLaunchableParameterLines(required, nameWidth)...)
	}
	if len(optional) > 0 {
		lines = append(lines, "Optional Parameters:")
		lines = append(lines, formatLaunchableParameterLines(optional, nameWidth)...)
	}
	return lines
}

func partitionLaunchableParameters(parameters []store.Parameter) (required, optional []store.Parameter) {
	for _, parameter := range parameters {
		if parameter.Required {
			required = append(required, parameter)
		} else {
			optional = append(optional, parameter)
		}
	}
	sort.Slice(required, func(i, j int) bool { return required[i].Name < required[j].Name })
	sort.Slice(optional, func(i, j int) bool { return optional[i].Name < optional[j].Name })
	return required, optional
}

func maxParameterNameWidth(parameters []store.Parameter) int {
	width := 0
	for _, parameter := range parameters {
		width = max(width, len(parameter.Name))
	}
	return width
}

func formatLaunchableParameterLines(parameters []store.Parameter, nameWidth int) []string {
	lines := make([]string, 0, len(parameters))
	for _, parameter := range parameters {
		line := fmt.Sprintf("    %-*s", nameWidth, parameter.Name)
		if details := launchableParameterDetails(parameter); details != "" {
			line += "    " + details
		}
		lines = append(lines, line)
	}
	return lines
}

func launchableParameterDetails(parameter store.Parameter) string {
	var parts []string
	if parameter.Description != "" {
		parts = append(parts, parameter.Description)
	}

	var meta []string
	if parameter.Choice != nil && len(parameter.Choice.Choices) > 0 {
		meta = append(meta, "allowed: "+strings.Join(parameter.Choice.Choices, ", "))
	}
	if defaultValue := launchableParameterDefault(parameter); defaultValue != "" {
		meta = append(meta, "default: "+defaultValue)
	}
	if len(meta) > 0 {
		parts = append(parts, "("+strings.Join(meta, "; ")+")")
	}
	return strings.Join(parts, " ")
}

func inlineLaunchableLifeCycleScript(gpuCreateStore GPUCreateStore, launchableID string, info *store.LaunchableResponse) error {
	if info == nil || info.BuildRequest.VMBuild == nil {
		return nil
	}
	attr := info.BuildRequest.VMBuild.LifeCycleScriptAttr
	if attr == nil || attr.ID == "" {
		return nil
	}
	resp, err := gpuCreateStore.GetLaunchableLifeCycleScript(launchableID, attr.ID)
	if err != nil {
		return fmt.Errorf("failed to fetch lifecycle script %q for launchable %q: %w", attr.ID, launchableID, err)
	}
	if resp != nil && resp.Attrs != nil {
		attr.Script = resp.Attrs.Script
	}
	return nil
}

func launchableBuildModeName(info *store.LaunchableResponse) string {
	switch {
	case info.BuildRequest.CustomContainer != nil:
		return "Container"
	case info.BuildRequest.DockerCompose != nil:
		return "Docker Compose"
	default:
		return "VM"
	}
}

// resolveInstanceTypes determines instance types from launchable, flags, or filters
func resolveInstanceTypes(cmd *cobra.Command, gpuCreateStore GPUCreateStore, opts GPUCreateOptions, types []InstanceSpec, filters *searchFilterFlags) ([]InstanceSpec, error) {
	if opts.LaunchableID != "" && len(types) == 0 && !cmd.Flags().Changed("type") {
		instanceType := ""
		if opts.LaunchableInfo != nil {
			instanceType = opts.LaunchableInfo.CreateWorkspaceRequest.InstanceType
		}
		if instanceType != "" {
			return []InstanceSpec{{Type: instanceType}}, nil
		}
		return nil, breverrors.NewValidationError("launchable has no instance type configured and no --type was specified")
	}

	if len(types) == 0 {
		filtered, err := getFilteredInstanceTypes(gpuCreateStore, filters)
		if err != nil {
			return nil, breverrors.WrapAndTrace(err)
		}
		if len(filtered) == 0 {
			return nil, breverrors.NewValidationError("no GPU instances match the specified filters. Try 'brev search' to see available options")
		}
		return filtered, nil
	}

	return types, nil
}

// parseStartupScript parses the startup script from a string or file path
// If the value starts with @, it's treated as a file path
func parseStartupScript(value string) (string, error) {
	if value == "" {
		return "", nil
	}

	// Check if it's a file path (prefixed with @)
	if strings.HasPrefix(value, "@") {
		filePath := strings.TrimPrefix(value, "@")
		content, err := os.ReadFile(filePath)
		if err != nil {
			return "", breverrors.WrapAndTrace(err)
		}
		return string(content), nil
	}

	// Otherwise, treat it as the script content directly
	return value, nil
}

// searchInstances fetches and filters GPU instances using user-provided filters merged with defaults
func searchInstances(s GPUCreateStore, filters *searchFilterFlags) ([]gpusearch.GPUInstanceInfo, float64, error) {
	response, err := s.GetInstanceTypes(false)
	if err != nil {
		return nil, 0, breverrors.WrapAndTrace(err)
	}

	if response == nil || len(response.Items) == 0 {
		return nil, 0, nil
	}

	minTotalVRAM := orDefault(filters.minTotalVRAM, defaultMinTotalVRAM)
	minCapability := orDefault(filters.minCapability, defaultMinCapability)
	minDisk := orDefault(filters.minDisk, defaultMinDisk)
	maxBootTime := filters.maxBootTime
	if maxBootTime == 0 && !filters.hasUserFilters() {
		maxBootTime = defaultMaxBootTime
	}
	sortBy := filters.sortBy
	if sortBy == "" {
		sortBy = "price"
	}

	instances := gpusearch.ProcessInstances(response.Items)
	filtered := gpusearch.FilterInstances(instances, filters.gpuName, filters.provider, "", filters.minVRAM,
		minTotalVRAM, minCapability, 0, minDisk, 0, maxBootTime, filters.stoppable, filters.rebootable, filters.flexPorts, true)
	gpusearch.SortInstances(filtered, sortBy, filters.descending)

	return filtered, minDisk, nil
}

// getFilteredInstanceTypes fetches GPU instance types using user-provided filters
// merged with defaults. When a filter flag is not set, the default value is used.
func getFilteredInstanceTypes(s GPUCreateStore, filters *searchFilterFlags) ([]InstanceSpec, error) {
	filtered, minDisk, err := searchInstances(s, filters)
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}

	var specs []InstanceSpec
	for _, inst := range filtered {
		diskGB := inst.DiskMin
		if inst.DiskMin != inst.DiskMax && minDisk > inst.DiskMin && minDisk <= inst.DiskMax {
			diskGB = minDisk
		}
		specs = append(specs, InstanceSpec{Type: inst.Type, DiskGB: diskGB})
	}

	return specs, nil
}

// runDryRun shows what would be created without provisioning.
// Explicit types are resolved against the catalog so GPU, disk, and price are
// visible. A type the catalog does not list keeps the previous type-name line.
func runDryRun(t *terminal.Terminal, s GPUCreateStore, name string, specs []InstanceSpec, filters *searchFilterFlags) error {
	if len(specs) == 0 {
		return runDryRunSearch(t, s, filters)
	}
	return runDryRunExplicit(t, s, name, specs)
}

func runDryRunSearch(t *terminal.Terminal, s GPUCreateStore, filters *searchFilterFlags) error {
	filtered, _, err := searchInstances(s, filters)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}

	piped := gpusearch.IsStdoutPiped()
	if err := gpusearch.DisplayGPUResults(t, filtered, false, piped, false); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	return nil
}

func runDryRunExplicit(t *terminal.Terminal, s GPUCreateStore, name string, specs []InstanceSpec) error {
	matched, missing, err := lookupExplicitInstances(s, specs)
	if err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if len(matched) == 0 {
		t.Print(formatInstanceSpecs(specs))
		return nil
	}

	printDryRunPlanHeader(t, s, name)
	piped := gpusearch.IsStdoutPiped()
	if err := gpusearch.DisplayGPUResults(t, matched, false, piped, false); err != nil {
		return breverrors.WrapAndTrace(err)
	}
	if len(missing) > 0 {
		t.Print("Unknown instance types: " + strings.Join(missing, ", "))
	}
	return nil
}

func printDryRunPlanHeader(t *terminal.Terminal, s GPUCreateStore, name string) {
	if name != "" {
		t.Print("Name: " + name)
	}
	org, err := s.GetActiveOrganizationOrDefault()
	if err != nil || org == nil || org.Name == "" {
		return
	}
	t.Print("Org: " + org.Name)
}

// lookupExplicitInstances returns catalog rows for the requested types, in the
// order given. A type may yield more than one row when it lists several GPUs.
// GetInstanceTypes(false) is the GPU catalog; CPU-only types are reported missing.
func lookupExplicitInstances(s GPUCreateStore, specs []InstanceSpec) ([]gpusearch.GPUInstanceInfo, []string, error) {
	response, err := s.GetInstanceTypes(false)
	if err != nil {
		return nil, nil, breverrors.WrapAndTrace(err)
	}

	var items []gpusearch.InstanceType
	if response != nil {
		items = response.Items
	}
	byType := make(map[string][]gpusearch.GPUInstanceInfo, len(items))
	for _, inst := range gpusearch.ProcessInstances(items) {
		byType[inst.Type] = append(byType[inst.Type], inst)
	}

	var matched []gpusearch.GPUInstanceInfo
	var missing []string
	seen := make(map[string]bool, len(specs))
	for _, spec := range specs {
		if seen[spec.Type] {
			continue
		}
		seen[spec.Type] = true
		rows := byType[spec.Type]
		if len(rows) == 0 {
			missing = append(missing, spec.Type)
			continue
		}
		for _, inst := range rows {
			applyRequestedDisk(&inst, spec.DiskGB)
			matched = append(matched, inst)
		}
	}
	return matched, missing, nil
}

// applyRequestedDisk shows the disk create would request. DiskGB 0 keeps the
// catalog size and fills TargetDisk so a piped table is not 0.
func applyRequestedDisk(inst *gpusearch.GPUInstanceInfo, diskGB float64) {
	if diskGB > 0 {
		inst.TargetDisk = diskGB
		inst.DiskMin = diskGB
		inst.DiskMax = diskGB
		return
	}
	if inst.TargetDisk == 0 {
		inst.TargetDisk = inst.DiskMin
	}
}

// orDefault returns val if it's non-zero, otherwise returns def
func orDefault(val, def float64) float64 {
	if val > 0 {
		return val
	}
	return def
}

// parseInstanceTypes returns instance types from --type, or from stdin only when readStdin is set (opt-in so an open pipe can't block the command).
func parseInstanceTypes(flagValue string, readStdin bool, stdin io.Reader) ([]InstanceSpec, error) {
	if flagValue != "" {
		if readStdin {
			fmt.Fprintln(os.Stderr, "ignoring piped stdin because --type was set; using the instance types from --type")
		}
		var specs []InstanceSpec
		for _, p := range strings.Split(flagValue, ",") {
			if p = strings.TrimSpace(p); p != "" {
				specs = append(specs, InstanceSpec{Type: p})
			}
		}
		return specs, nil
	}

	if !readStdin {
		if util.IsStdinPiped() {
			fmt.Fprintln(os.Stderr, "ignoring piped input and falling back to the default GPU search; pass --stdin to use the piped instance types")
		}
		return nil, nil
	}

	fmt.Fprintln(os.Stderr, "Waiting for instance types on stdin (Ctrl-D / close the pipe to finish)...")
	stop := handleStdinWaitSignals()
	input, err := io.ReadAll(stdin)
	stop()
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}

	inputStr := strings.TrimSpace(string(input))
	if inputStr == "" {
		return nil, breverrors.NewValidationError("--stdin was set but no instance types were received on stdin; pass --type or pipe types from 'brev search'")
	}

	var specs []InstanceSpec
	if strings.HasPrefix(inputStr, "[") {
		jsonSpecs, err := parseJSONInput(inputStr)
		if err != nil {
			return nil, breverrors.WrapAndTrace(err)
		}
		specs = append(specs, jsonSpecs...)
	} else {
		specs = append(specs, parseTableInput(inputStr)...)
	}

	if len(specs) == 0 {
		return nil, breverrors.NewValidationError("--stdin input contained no valid instance types; pass --type or pipe types from 'brev search'")
	}

	return specs, nil
}

// handleStdinWaitSignals exits cleanly if interrupted while waiting on stdin.
func handleStdinWaitSignals() (stop func()) {
	sigCh := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigCh:
			fmt.Fprintln(os.Stderr, "\ncanceled while waiting for instance types on stdin")
			os.Exit(130)
		case <-done:
		}
	}()
	return func() {
		signal.Stop(sigCh)
		close(done)
	}
}

// parseJSONInput parses JSON array input from gpu-search --json
func parseJSONInput(input string) ([]InstanceSpec, error) {
	var instances []gpusearch.GPUInstanceInfo
	if err := json.Unmarshal([]byte(input), &instances); err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}

	var specs []InstanceSpec
	for _, inst := range instances {
		spec := InstanceSpec{
			Type:   inst.Type,
			DiskGB: inst.TargetDisk,
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// parseTableInput parses table format input from gpu-search
// Table format: TYPE  TARGET_DISK  PROVIDER  GPU  COUNT  ...
func parseTableInput(input string) []InstanceSpec {
	var specs []InstanceSpec
	lines := strings.Split(input, "\n")

	for i, line := range lines {
		// Skip header line (first line typically contains column names)
		if i == 0 && (strings.Contains(line, "TYPE") || strings.Contains(line, "GPU")) {
			continue
		}

		// Skip empty lines
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		// Skip summary lines (e.g., "Found X GPU instance types")
		if strings.HasPrefix(line, "Found ") {
			continue
		}

		// Extract TYPE (column 0) and TARGET_DISK (column 1) from the table output
		// The format is: TYPE  TARGET_DISK  PROVIDER  GPU  COUNT  ...
		fields := strings.Fields(line)
		if len(fields) > 0 {
			instanceType := fields[0]
			// Validate it looks like an instance type (contains letters and possibly numbers/dots)
			if isValidInstanceType(instanceType) {
				spec := InstanceSpec{Type: instanceType}
				// Parse TARGET_DISK if present (column 1)
				if len(fields) > 1 {
					if diskGB, err := strconv.ParseFloat(fields[1], 64); err == nil && diskGB > 0 {
						spec.DiskGB = diskGB
					}
				}
				specs = append(specs, spec)
			}
		}
	}

	return specs
}

// isValidInstanceType checks if a string looks like a valid instance type.
// Instance types typically have formats like: g5.xlarge, p4d.24xlarge, n1-highmem-4:nvidia-tesla-t4:1
func isValidInstanceType(s string) bool {
	if len(s) < 2 {
		return false
	}
	var hasLetter, hasDigit bool
	for _, c := range s {
		if unicode.IsLetter(c) {
			hasLetter = true
		} else if unicode.IsDigit(c) {
			hasDigit = true
		}
		if hasLetter && hasDigit {
			return true
		}
	}
	return hasLetter && hasDigit
}

// formatInstanceSpecs formats a slice of InstanceSpec for display
func formatInstanceSpecs(specs []InstanceSpec) string {
	var parts []string
	for _, spec := range specs {
		if spec.DiskGB > 0 {
			parts = append(parts, fmt.Sprintf("%s (%.0fGB disk)", spec.Type, spec.DiskGB))
		} else {
			parts = append(parts, spec.Type)
		}
	}
	return strings.Join(parts, ", ")
}

// createContext holds shared state for instance creation
type createContext struct {
	t                *terminal.Terminal
	store            GPUCreateStore
	opts             GPUCreateOptions
	org              *entity.Organization
	allInstanceTypes *gpusearch.AllInstanceTypesResponse
	piped            bool
	logf             func(format string, a ...interface{})
}

// newCreateContext initializes the context for instance creation
func newCreateContext(t *terminal.Terminal, store GPUCreateStore, opts GPUCreateOptions) (*createContext, error) {
	piped := gpusearch.IsStdoutPiped()

	ctx := &createContext{
		t:     t,
		store: store,
		opts:  opts,
		piped: piped,
	}

	// Set up logging function
	ctx.logf = func(format string, a ...interface{}) {
		if piped {
			fmt.Fprintf(os.Stderr, format, a...)
		} else {
			t.Vprintf(format, a...)
		}
	}

	// Get organization
	org, err := store.GetActiveOrganizationOrDefault()
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}
	if org == nil {
		return nil, breverrors.NewValidationError("no organization found")
	}
	ctx.org = org

	// Fetch instance types with cloud credentials.
	allInstanceTypes, err := store.GetAllInstanceTypesWithCloudCreds(org.ID)
	if err != nil {
		ctx.logf("Warning: could not fetch instance types with cloud credentials: %s\n", err.Error())
		ctx.logf("Falling back to default cloud credential\n")
	}
	ctx.allInstanceTypes = allInstanceTypes

	return ctx, nil
}

// typeCreateResult holds the result of creating instances with a single type
type typeCreateResult struct {
	successes  []*entity.Workspace
	hadFailure bool
	fatalError error
	// tooExpensive is a billing rejection that depends on the type's price, so cheaper types can still pass.
	tooExpensive error
}

// validateInstanceTypeAvailability errors when the type is invalid or has no capacity. Returns nil when the listing is missing.
func (c *createContext) validateInstanceTypeAvailability(instanceType string) error {
	if c.allInstanceTypes == nil {
		return nil
	}
	if c.allInstanceTypes.GetCloudCredID(instanceType) != "" {
		return nil
	}
	if !c.allInstanceTypes.HasInstanceType(instanceType) {
		return breverrors.NewValidationError(fmt.Sprintf(
			"instance type %q is not a recognized type; run 'brev search' to see available types",
			instanceType,
		))
	}
	return breverrors.NewValidationError(fmt.Sprintf(
		"instance type %q is currently unavailable (no capacity); try again later or run 'brev search' to find another type",
		instanceType,
	))
}

// createInstancesWithType attempts to create instances using a specific type
func (c *createContext) createInstancesWithType(spec InstanceSpec, startIdx, count int) typeCreateResult {
	result := typeCreateResult{}

	if c.opts.LaunchableID == "" {
		if err := c.validateInstanceTypeAvailability(spec.Type); err != nil {
			c.logf("Skipping: %s\n", err.Error())
			result.hadFailure = true
			return result
		}
	}

	var mu sync.Mutex
	var wg sync.WaitGroup

	// Determine worker count
	workerCount := c.opts.Parallel
	if workerCount > count {
		workerCount = count
	}

	// Create index channel
	indicesToCreate := make(chan int, count)
	for i := startIdx; i < startIdx+count; i++ {
		indicesToCreate <- i
	}
	close(indicesToCreate)

	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			c.runWorker(workerID, spec, indicesToCreate, &result, &mu)
		}(i)
	}

	wg.Wait()
	return result
}

// runWorker processes instance creation requests from the channel
func (c *createContext) runWorker(workerID int, spec InstanceSpec, indices <-chan int, result *typeCreateResult, mu *sync.Mutex) {
	for idx := range indices {
		// Check if we've already created enough, or the rest of this type would be rejected too
		mu.Lock()
		if len(result.successes) >= c.opts.Count || result.fatalError != nil || result.tooExpensive != nil {
			mu.Unlock()
			return
		}
		mu.Unlock()

		// Determine instance name
		instanceName := c.opts.Name
		if c.opts.Count > 1 {
			instanceName = fmt.Sprintf("%s-%d", c.opts.Name, idx+1)
		}

		c.logf("[Worker %d] Trying %s for instance '%s'...\n", workerID+1, spec.Type, instanceName)

		workspace, err := c.createWorkspace(instanceName, spec)

		mu.Lock()
		if err != nil {
			c.handleCreateError(workerID, spec.Type, instanceName, err, result)
		} else {
			c.handleCreateSuccess(workerID, spec.Type, instanceName, workspace, result)
		}
		mu.Unlock()
	}
}

// colorize applies a terminal color function if output is not piped
func (c *createContext) colorize(s string, colorFn func(string, ...interface{}) string) string {
	if c.piped {
		return s
	}
	return colorFn(s)
}

// handleCreateError processes a failed instance creation (must be called with lock held)
func (c *createContext) handleCreateError(workerID int, instanceType, instanceName string, err error, result *typeCreateResult) {
	errStr := err.Error()
	c.logf("[Worker %d] %s Failed: %s\n", workerID+1, c.colorize(instanceType, c.t.Yellow), errStr)

	result.hadFailure = true
	switch {
	case strings.Contains(errStr, "duplicate workspace"):
		result.fatalError = fmt.Errorf("workspace '%s' already exists. Use a different name or delete the existing workspace", instanceName)
	case store.IsHTTPErrorCode(err, http.StatusBadRequest, codeCreditExhausted):
		result.fatalError = fmt.Errorf("organization '%s' is out of credits. Add credits and try again", c.org.Name)
	case store.IsHTTPErrorCode(err, http.StatusBadRequest, codeInsufficientCredits):
		result.tooExpensive = fmt.Errorf("organization '%s' doesn't have enough credits to run %s for 30 minutes. Add credits or choose a cheaper instance type", c.org.Name, instanceType)
	case store.IsHTTPErrorCode(err, http.StatusBadRequest, codeResourceLimitExceeded):
		result.tooExpensive = fmt.Errorf("%s would put organization '%s' over its hourly spending limit. Stop running instances, choose a cheaper instance type, or contact support to raise the limit", instanceType, c.org.Name)
	}
}

// Codes the Brev API puts on billing rejections.
const (
	codeCreditExhausted       = "CREDIT_EXHAUSTED"
	codeInsufficientCredits   = "INSUFFICIENT_CREDITS"
	codeResourceLimitExceeded = "RESOURCE_LIMIT_EXCEEDED"
)

// handleCreateSuccess processes a successful instance creation (must be called with lock held)
func (c *createContext) handleCreateSuccess(workerID int, instanceType, instanceName string, workspace *entity.Workspace, result *typeCreateResult) {
	c.logf("[Worker %d] %s Success! Created instance '%s'\n", workerID+1, c.colorize(instanceType, c.t.Green), instanceName)
	result.successes = append(result.successes, workspace)
}

// cleanupExtraInstances deletes instances beyond the requested count
func (c *createContext) cleanupExtraInstances(workspaces []*entity.Workspace) []*entity.Workspace {
	if len(workspaces) <= c.opts.Count {
		return workspaces
	}

	extras := workspaces[c.opts.Count:]
	c.logf("\nCleaning up %d extra instance(s)...\n", len(extras))

	for _, ws := range extras {
		c.logf("  Deleting %s...", ws.Name)
		_, err := c.store.DeleteWorkspace(ws.ID)
		if err != nil {
			c.logf(" Failed\n")
		} else {
			c.logf(" Done\n")
		}
	}

	return workspaces[:c.opts.Count]
}

// errReadyTimeout marks a pollUntilReady timeout. It is non-fatal: waiting is a
// convenience and the instance may still finish provisioning after the window.
var errReadyTimeout = errors.New("timeout waiting for instance to be ready")

type workspaceFailedError struct{ message string }

func (e *workspaceFailedError) Error() string { return e.message }

// waitForInstances blocks until each workspace is ready. It returns an error
// when any instance reaches a terminal failure so the command exits non-zero;
// timeouts and transient polling errors are reported but remain non-fatal.
func (c *createContext) waitForInstances(parentCtx context.Context, workspaces []*entity.Workspace) error {
	if c.opts.Detached {
		return nil
	}

	c.logf("\nWaiting for instance(s) to be ready...\n")
	c.logf("You can safely ctrl+c to exit\n")

	var failed []string
	for _, ws := range workspaces {
		err := c.pollUntilReady(parentCtx, ws.ID)
		var failedErr *workspaceFailedError
		switch {
		case err == nil:
		case errors.Is(err, errReadyTimeout):
			c.logf("  %s: Timeout waiting for ready state\n", ws.Name)
		case parentCtx.Err() != nil:
			// The parent context expired or was canceled while waiting.
			// Propagate instead of logging, or a dead parent deadline would
			// still produce a success summary.
			return err
		case errors.As(err, &failedErr):
			c.logf("  %s: %s\n", ws.Name, c.colorize(err.Error(), c.t.Red))
			failed = append(failed, err.Error())
		default:
			c.logf("  %s: %s\n", ws.Name, c.colorize(err.Error(), c.t.Red))
		}
	}

	if len(failed) > 0 {
		return breverrors.NewValidationError(fmt.Sprintf(
			"%d/%d instance(s) failed to become ready: %s",
			len(failed), len(workspaces), strings.Join(failed, "; "),
		))
	}
	return nil
}

// printSummary outputs the final creation summary
func (c *createContext) printSummary(workspaces []*entity.Workspace) {
	if c.piped {
		for _, ws := range workspaces {
			fmt.Println(ws.Name)
		}
		return
	}

	fmt.Print("\n")
	c.t.Vprint(c.t.Green(fmt.Sprintf("Successfully created %d instance(s)!\n\n", len(workspaces))))

	for _, ws := range workspaces {
		c.t.Vprintf("Instance: %s\n", c.t.Green(ws.Name))
		c.t.Vprintf("  ID: %s\n", ws.ID)
		c.t.Vprintf("  Type: %s\n", ws.InstanceType)
		displayConnectBreadCrumb(c.t, ws)
		fmt.Print("\n")
	}
}

// RunGPUCreate executes the GPU create with retry logic. parentCtx carries the
// caller's deadline into the readiness polls.
func RunGPUCreate(parentCtx context.Context, t *terminal.Terminal, gpuCreateStore GPUCreateStore, opts GPUCreateOptions) error {
	ctx, err := newCreateContext(t, gpuCreateStore, opts)
	if err != nil {
		return err
	}

	// Auto-redeem coupon code if the launchable has one attached.
	// This is silent — the UI doesn't surface coupon redemption to the user either.
	// Failures are ignored; the coupon may already be redeemed.
	if opts.LaunchableInfo != nil && opts.LaunchableInfo.CouponCode != "" {
		_, _ = gpuCreateStore.RedeemCouponCode(ctx.org.ID, opts.LaunchableInfo.CouponCode)
	}

	ctx.logf("Attempting to create %d instance(s) with %d parallel attempts\n", opts.Count, opts.Parallel)
	ctx.logf("Instance types to try: %s\n\n", formatInstanceSpecs(opts.InstanceTypes))

	successfulWorkspaces, stopErr := ctx.createWithFallback()

	// Check if we created enough instances
	if len(successfulWorkspaces) < opts.Count {
		ctx.logf("\nWarning: Only created %d/%d instances\n", len(successfulWorkspaces), opts.Count)
		if len(successfulWorkspaces) > 0 {
			ctx.logf("Successfully created instances:\n")
			for _, ws := range successfulWorkspaces {
				ctx.logf("  - %s (ID: %s)\n", ws.Name, ws.ID)
			}
		}
		if stopErr != nil {
			return breverrors.NewValidationError(stopErr.Error())
		}
		return breverrors.NewValidationError(fmt.Sprintf("could only create %d/%d instances", len(successfulWorkspaces), opts.Count))
	}

	successfulWorkspaces = ctx.cleanupExtraInstances(successfulWorkspaces)
	if err := ctx.waitForInstances(parentCtx, successfulWorkspaces); err != nil {
		return err
	}
	ctx.printSummary(successfulWorkspaces)

	return nil
}

func (c *createContext) createWithFallback() ([]*entity.Workspace, error) {
	var created []*entity.Workspace
	var tooExpensive error
	maxCost := math.Inf(1)

	for i, spec := range c.opts.InstanceTypes {
		if len(created) >= c.opts.Count {
			break
		}
		cost, priced := c.hourlyCost(spec)
		if tooExpensive != nil && (!priced || cost >= maxCost) {
			continue
		}

		remaining := c.opts.Count - len(created)
		c.logf("Trying %s for %d instance(s)...\n", spec.Type, remaining)

		result := c.createInstancesWithType(spec, len(created), remaining)
		created = append(created, result.successes...)

		switch {
		case result.fatalError != nil:
			return created, result.fatalError
		case result.tooExpensive != nil && !priced:
			// Without this type's price there is no telling which types are cheaper.
			return created, result.tooExpensive
		case result.tooExpensive != nil:
			tooExpensive, maxCost = result.tooExpensive, cost
			if !c.anyCheaper(c.opts.InstanceTypes[i+1:], maxCost) {
				return created, tooExpensive
			}
			c.logf("\nTrying only the remaining types that cost less than %s ($%.2f/hr)...\n\n", spec.Type, cost)
		case result.hadFailure && len(created) < c.opts.Count:
			c.logf("\nType %s had failures, trying next type...\n\n", spec.Type)
		}
	}

	if len(created) < c.opts.Count {
		return created, tooExpensive
	}
	return created, nil
}

// anyCheaper reports whether any of specs is known to cost less than maxCost.
func (c *createContext) anyCheaper(specs []InstanceSpec, maxCost float64) bool {
	for _, spec := range specs {
		if cost, ok := c.hourlyCost(spec); ok && cost < maxCost {
			return true
		}
	}
	return false
}

// hourlyCost estimates what the billing checks charge per hour for spec.
func (c *createContext) hourlyCost(spec InstanceSpec) (float64, bool) {
	if c.allInstanceTypes == nil {
		return 0, false
	}
	return c.allInstanceTypes.HourlyCost(spec.Type, spec.DiskGB)
}

// createWorkspace creates a workspace with the specified instance type and name
func (c *createContext) createWorkspace(name string, spec InstanceSpec) (*entity.Workspace, error) {
	clusterID := config.GlobalConfig.GetDefaultClusterID()
	cwOptions := store.NewCreateWorkspacesOptions(clusterID, name)
	cwOptions.WithInstanceType(spec.Type)
	cwOptions = resolveWorkspaceOptions(cwOptions)

	if spec.DiskGB > 0 {
		cwOptions.DiskStorage = fmt.Sprintf("%.0fGi", spec.DiskGB)
	}

	if c.allInstanceTypes != nil {
		if cloudCredID := c.allInstanceTypes.GetCloudCredID(spec.Type); cloudCredID != "" {
			cwOptions.WithCloudCredID(cloudCredID)
		}
	}

	// Apply launchable config or build mode
	if c.opts.LaunchableID != "" {
		applyLaunchableConfig(cwOptions, c.opts.LaunchableID, c.opts.LaunchableInfo, c.opts.ParameterBindings)
	} else {
		err := applyBuildMode(cwOptions, c.opts)
		if err != nil {
			return nil, breverrors.WrapAndTrace(err)
		}
	}

	if cwOptions.CloudCredID == "" {
		if c.allInstanceTypes == nil {
			return nil, breverrors.NewValidationError(fmt.Sprintf(
				"could not resolve cloud credential for %q (instance-type listing was unavailable); please retry",
				spec.Type,
			))
		}
		return nil, breverrors.NewValidationError(fmt.Sprintf(
			"instance type %q is invalid or unavailable; run 'brev search' to see available types",
			spec.Type,
		))
	}

	workspace, err := c.store.CreateWorkspace(c.org.ID, cwOptions)
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}

	return workspace, nil
}

func validateBuildMode(mode, containerImage, composeFile string) error {
	switch mode {
	case "vm", "k8s", "container", "compose":
		// valid
	default:
		return breverrors.NewValidationError(fmt.Sprintf("invalid mode %q: must be one of vm, k8s, container, compose", mode))
	}
	if mode == "container" && containerImage == "" {
		return breverrors.NewValidationError("--container-image is required for container mode")
	}
	if mode == "compose" && composeFile == "" {
		return breverrors.NewValidationError("--compose-file is required for compose mode")
	}
	return nil
}

// applyBuildMode configures the workspace options based on the selected build mode.
// The server determines the mode from which build field is present (vmBuild, customContainer,
// dockerCompose) — we do NOT send vmOnlyMode or onContainer, matching the UI behavior.
func applyBuildMode(cwOptions *store.CreateWorkspacesOptions, opts GPUCreateOptions) error {
	mode := opts.Mode
	if mode == "" {
		mode = "vm"
	}

	switch mode {
	case "vm":
		jupyter := true
		if opts.JupyterSet {
			jupyter = opts.Jupyter
		}
		cwOptions.VMBuild = &store.VMBuild{
			ForceJupyterInstall: jupyter,
		}
		if opts.StartupScript != "" {
			cwOptions.VMBuild.LifeCycleScriptAttr = &store.LifeCycleScriptAttr{
				Script: opts.StartupScript,
			}
		}

	case "k8s":
		jupyter := false // UI defaults to false for k8s
		if opts.JupyterSet {
			jupyter = opts.Jupyter
		}
		cwOptions.VMBuild = &store.VMBuild{
			ForceJupyterInstall: jupyter,
			K8s: &store.K8sConfig{
				IsDisabled:         false,
				IsDashboardEnabled: true,
			},
		}
		if opts.StartupScript != "" {
			cwOptions.VMBuild.LifeCycleScriptAttr = &store.LifeCycleScriptAttr{
				Script: opts.StartupScript,
			}
		}

	case "container":
		cwOptions.VMBuild = nil
		cwOptions.CustomContainer = &store.CustomContainer{
			ContainerURL: opts.ContainerImage,
		}

	case "compose":
		cwOptions.VMBuild = nil
		composeConfig := &store.DockerCompose{}

		if strings.HasPrefix(opts.ComposeFile, "http://") || strings.HasPrefix(opts.ComposeFile, "https://") {
			composeConfig.FileURL = opts.ComposeFile
		} else {
			content, err := os.ReadFile(opts.ComposeFile)
			if err != nil {
				return breverrors.WrapAndTrace(fmt.Errorf("could not read compose file %s: %w", opts.ComposeFile, err))
			}
			composeConfig.YamlString = string(content)
		}

		jupyter := false
		if opts.JupyterSet {
			jupyter = opts.Jupyter
		}
		composeConfig.JupyterInstall = jupyter
		cwOptions.DockerCompose = composeConfig
	}

	return nil
}

// applyLaunchableConfig populates the workspace create request with all launchable
// configuration, mirroring what the web UI sends when deploying a launchable.
func applyLaunchableConfig(cwOptions *store.CreateWorkspacesOptions, launchableID string, info *store.LaunchableResponse, parameterBindings []store.ParameterBinding) {
	cwOptions.LaunchableConfig = &store.LaunchableConfig{
		ID:                launchableID,
		ParameterBindings: parameterBindings,
	}

	if info == nil {
		return
	}

	applyLaunchableWorkspaceRequest(cwOptions, info.CreateWorkspaceRequest)
	applyLaunchableBuildRequest(cwOptions, info.BuildRequest)
	applyLaunchableFile(cwOptions, info.File)
	applyLaunchableLabels(cwOptions, launchableID, info)
}

func applyLaunchableWorkspaceRequest(cwOptions *store.CreateWorkspacesOptions, wsReq store.LaunchableWorkspaceRequest) {
	// Use launchable's cloud credential if not already resolved from instance types.
	if cwOptions.CloudCredID == "" && wsReq.CloudCredID != "" {
		cwOptions.WithCloudCredID(wsReq.CloudCredID)
	}
	// Location / sub-location
	if wsReq.Location != "" {
		cwOptions.Location = wsReq.Location
	}
	if wsReq.SubLocation != "" {
		cwOptions.SubLocation = wsReq.SubLocation
	}
	if wsReq.ImageID != "" {
		cwOptions.BaseImage = wsReq.ImageID
	}

	// Disk storage — the API may return a bare number (e.g., "256") or with
	// a unit suffix (e.g., "256Gi"). The server's ParseDiskStorage expects a
	// Kubernetes quantity suffix, so append "Gi" only when the value is purely numeric.
	if wsReq.Storage != "" {
		cwOptions.DiskStorage = normalizeDiskStorage(wsReq.Storage)
	}

	if len(wsReq.FirewallRules) > 0 {
		cwOptions.FirewallRules = resolveFirewallRulesClientIP(wsReq.FirewallRules, publicIPLookup)
	}
}

func applyLaunchableBuildRequest(cwOptions *store.CreateWorkspacesOptions, build store.LaunchableBuildRequest) {
	// Build configuration from launchable
	switch {
	case build.VMBuild != nil:
		cwOptions.VMBuild = build.VMBuild
	case build.CustomContainer != nil:
		cwOptions.VMBuild = nil
		cwOptions.CustomContainer = build.CustomContainer
	case build.DockerCompose != nil:
		cwOptions.VMBuild = nil
		cwOptions.DockerCompose = normalizeLaunchableDockerCompose(build.DockerCompose)
	}

	// Port mappings from build request ports
	if len(build.Ports) > 0 {
		portMappings := make(map[string]string)
		for _, p := range build.Ports {
			portMappings[p.Name] = p.Port
		}
		cwOptions.PortMappings = portMappings
	}
}

func normalizeLaunchableDockerCompose(dockerCompose *store.DockerCompose) *store.DockerCompose {
	normalized := *dockerCompose
	if normalized.FileURL != "" {
		normalized.YamlString = ""
	}
	return &normalized
}

func applyLaunchableFile(cwOptions *store.CreateWorkspacesOptions, file *store.LaunchableFile) {
	// Files from launchable
	if file != nil {
		cwOptions.Files = []map[string]string{
			{"url": file.URL, "path": file.Path},
		}
	}
}

func applyLaunchableLabels(cwOptions *store.CreateWorkspacesOptions, launchableID string, info *store.LaunchableResponse) {
	// Labels for tracking and UI rendering — merge with any existing labels
	var labels map[string]string
	if existing, ok := cwOptions.Labels.(map[string]string); ok && existing != nil {
		labels = existing
	} else {
		labels = make(map[string]string)
	}
	labels["launchableId"] = launchableID
	labels["launchableInstanceType"] = info.CreateWorkspaceRequest.InstanceType
	labels["cloudCredId"] = cwOptions.CloudCredID
	labels["launchableCreatedByUserId"] = info.CreatedByUserID
	labels["launchableCreatedByOrgId"] = info.CreatedByOrgID
	labels["launchableRawURL"] = "/launchable/deploy/now?launchableID=" + launchableID
	cwOptions.Labels = labels
}

// resolveFirewallRulesClientIP fills ClientIPs on any "user-ip" rule that
// doesn't already have one, calling lookupIP at most once. Rules are left
// unchanged on lookup failure or unparseable IPs.
func resolveFirewallRulesClientIP(rules []store.CreateFirewallRule, lookupIP func() (string, error)) []store.CreateFirewallRule {
	out := make([]store.CreateFirewallRule, len(rules))
	copy(out, rules)

	var (
		ip     string
		ipErr  error
		looked bool
	)
	for i := range out {
		if out[i].AllowedIPs != "user-ip" || len(out[i].ClientIPs) > 0 {
			continue
		}
		if !looked {
			ip, ipErr = lookupIP()
			looked = true
		}
		if ipErr != nil || ip == "" {
			continue
		}
		cidr := toHostCIDR(ip)
		if cidr == "" {
			continue
		}
		out[i].ClientIPs = []string{cidr}
	}
	return out
}

// toHostCIDR returns the single-host CIDR for an IP literal: /32 for IPv4,
// /128 for IPv6. Returns "" if raw isn't a valid IP.
func toHostCIDR(raw string) string {
	parsed := net.ParseIP(strings.TrimSpace(raw))
	if parsed == nil {
		return ""
	}
	if v4 := parsed.To4(); v4 != nil {
		return v4.String() + "/32"
	}
	return parsed.String() + "/128"
}

// publicIPLookup is a var so tests can stub it.
var publicIPLookup = resolvePublicIP

// publicIPEndpoints are tried in order until one returns a valid IP.
// All return the IP as a plain-text body.
var publicIPEndpoints = []string{
	"https://api.ipify.org",
	"https://ifconfig.me/ip",
	"https://checkip.amazonaws.com",
}

func resolvePublicIP() (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	var lastErr error
	for _, url := range publicIPEndpoints {
		ip, err := fetchPublicIP(client, url)
		if err == nil {
			return ip, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no public IP endpoints configured")
	}
	return "", lastErr
}

func fetchPublicIP(client *http.Client, url string) (string, error) {
	resp, err := client.Get(url)
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	defer resp.Body.Close() //nolint:errcheck // best-effort
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s returned status %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil {
		return "", breverrors.WrapAndTrace(err)
	}
	ipStr := strings.TrimSpace(string(body))
	if net.ParseIP(ipStr) == nil {
		return "", fmt.Errorf("%s returned non-IP response: %q", url, ipStr)
	}
	return ipStr, nil
}

// normalizeDiskStorage ensures a disk storage value has a Kubernetes quantity suffix.
// If the value is purely numeric (e.g., "256"), appends "Gi". Otherwise passes through
// as-is, trusting the server's ParseDiskStorage to handle formats like "256Gi", "100G", etc.
func normalizeDiskStorage(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	// Check if the string is purely numeric (digits and optional decimal point)
	allDigits := true
	for _, c := range s {
		if c != '.' && (c < '0' || c > '9') {
			allDigits = false
			break
		}
	}
	if allDigits {
		return s + "Gi"
	}
	return s
}

// resolveWorkspaceOptions sets standard workspace template and class defaults.
func resolveWorkspaceOptions(options *store.CreateWorkspacesOptions) *store.CreateWorkspacesOptions {
	if options.WorkspaceTemplateID == "" {
		options.WorkspaceTemplateID = store.UserWorkspaceTemplateID
	}
	if options.WorkspaceClassID == "" {
		options.WorkspaceClassID = store.UserWorkspaceClassID
	}
	return options
}

// pollUntilReady waits for a workspace to reach the running state
func (c *createContext) pollUntilReady(parentCtx context.Context, wsID string) error {
	deadline := time.Now().Add(c.opts.Timeout)

	pollCtx, cancel := context.WithDeadline(parentCtx, deadline)
	defer cancel()

	for {
		// An expired parent deadline (or cancellation) must propagate as an
		// error, not be classified as this instance's nonfatal readiness
		// timeout — the caller's context ran out, not the per-instance wait.
		if err := parentCtx.Err(); err != nil {
			return breverrors.WrapAndTrace(err)
		}
		if err := pollCtx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return errReadyTimeout
			}
			return breverrors.WrapAndTrace(err)
		}

		env, err := c.store.GetEnvironment(pollCtx, wsID)
		if err != nil {
			return breverrors.WrapAndTrace(err)
		}

		name := wsID

		switch {
		case env.GetStatus() == devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_RUNNING:
			c.logf("  %s: %s\n", name, c.colorize("Ready", c.t.Green))
			return nil
		case environment.IsFailed(env):
			return &workspaceFailedError{message: instanceFailureMessage(name, environment.FailureMessage(env))}
		}

		// Wait for the next poll interval; cancellation and deadline are
		// handled by the pollCtx check at the top of the loop.
		select {
		case <-time.After(5 * time.Second):
		case <-pollCtx.Done():
		}
	}
}

func instanceFailureMessage(name, statusMessage string) string {
	if statusMessage != "" {
		return fmt.Sprintf("instance %s failed: %s", name, statusMessage)
	}
	return fmt.Sprintf("instance %s failed", name)
}

// displayConnectBreadCrumb shows connection instructions
func displayConnectBreadCrumb(t *terminal.Terminal, workspace *entity.Workspace) {
	t.Vprintf("  Connect:\n")
	t.Vprintf("    %s\n", t.Yellow(fmt.Sprintf("brev open %s", workspace.Name)))
	t.Vprintf("    %s\n", t.Yellow(fmt.Sprintf("brev shell %s", workspace.Name)))
}
