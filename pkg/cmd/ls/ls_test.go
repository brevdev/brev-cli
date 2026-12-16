package ls

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"

	authpkg "github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/cmd/gpusearch"
	"github.com/brevdev/brev-cli/pkg/config"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
	"github.com/brevdev/brev-cli/pkg/store"
	"github.com/brevdev/brev-cli/pkg/terminal"
	"github.com/stretchr/testify/assert"
)

const testAPIKey = authpkg.BrevAPIKeyPrefix + "test-key"

func TestApplyStatusesFeedsDisplayFromEnvironment(t *testing.T) {
	workspaces := []entity.Workspace{
		{ID: "env-failed", Name: "failed", Status: entity.Running},
		{ID: "env-running", Name: "running", Status: entity.Deploying},
		{ID: "env-unknown", Name: "unknown", Status: entity.Deploying},
	}
	failedEnv := &devplanev1.Environment{EnvironmentId: "env-failed", Status: devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_PROVISIONING_FAILED}
	failedEnv.Instance = &devplanev1.Instance{
		ProvisionStatus: &devplanev1.CreateAttemptStatus{Message: "out of quota"},
	}
	environments := []*devplanev1.Environment{
		failedEnv,
		{EnvironmentId: "env-running", Status: devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_RUNNING},
	}

	applyStatuses(workspaces, environments)

	// The environment status wins even when the workspace row said otherwise.
	assert.Equal(t, entity.Failure, workspaces[0].Status)
	assert.Equal(t, "out of quota", workspaces[0].StatusMessage)
	assert.Equal(t, entity.Running, workspaces[1].Status)
	// Workspaces without a matching environment keep their (stale) row status.
	assert.Equal(t, entity.Deploying, workspaces[2].Status)
}

// mockLsStore implements LsStore (including the embedded hello.HelloStore) for
// testing the ls command routing without real API calls.
type mockLsStore struct {
	user                 *entity.User
	org                  *entity.Organization
	orgs                 []entity.Organization
	workspaces           []entity.Workspace
	authTokens           *entity.AuthTokens
	workspaceOrgID       string
	currentUserCalls     int
	getOrganizationsCall int
}

func (m *mockLsStore) GetCurrentUser() (*entity.User, error) {
	m.currentUserCalls++
	return m.user, nil
}

func (m *mockLsStore) GetAuthTokens() (*entity.AuthTokens, error) {
	return m.authTokens, nil
}

func (m *mockLsStore) GetAccessToken() (string, error) {
	return "tok", nil
}

func (m *mockLsStore) DevPlane() *store.DevPlaneClient {
	return store.NewDevPlaneClient(m, config.GlobalConfig.GetBrevPublicAPIURL())
}

func (m *mockLsStore) GetEnvironmentsByOrg(_ context.Context, _ string) ([]*devplanev1.Environment, error) {
	return nil, nil
}

func (m *mockLsStore) GetWorkspace(_ string) (*entity.Workspace, error) {
	return nil, nil
}

func (m *mockLsStore) GetActiveOrganizationOrDefault() (*entity.Organization, error) {
	if m.authTokens != nil && authpkg.IsBrevAPIKey(m.authTokens.APIKey) {
		orgID, err := authpkg.GetAPIKeyOrgID(m)
		if err != nil {
			return nil, breverrors.WrapAndTrace(err)
		}
		return &entity.Organization{ID: orgID, Name: m.org.Name}, nil
	}
	return m.org, nil
}

func (m *mockLsStore) GetWorkspaces(orgID string, _ *store.GetWorkspacesOptions) ([]entity.Workspace, error) {
	m.workspaceOrgID = orgID
	return m.workspaces, nil
}

func (m *mockLsStore) GetOrganizations(_ *store.GetOrganizationsOptions) ([]entity.Organization, error) {
	m.getOrganizationsCall++
	return m.orgs, nil
}

func (m *mockLsStore) GetInstanceTypes(_ bool) (*gpusearch.InstanceTypesResponse, error) {
	return &gpusearch.InstanceTypesResponse{}, nil
}

// hello.HelloStore methods
func (m *mockLsStore) GetAllWorkspaces(_ *store.GetWorkspacesOptions) ([]entity.Workspace, error) {
	return m.workspaces, nil
}

func (m *mockLsStore) UpdateUser(_ string, _ *entity.UpdateUser) (*entity.User, error) {
	return m.user, nil
}
func (m *mockLsStore) GetCurrentWorkspaceID() (string, error) { return "", nil }

func newTestStore() *mockLsStore {
	user := &entity.User{ID: "u1", Name: "Test User"}
	org := &entity.Organization{ID: "org1", Name: "test-org"}
	return &mockLsStore{
		user: user,
		org:  org,
		orgs: []entity.Organization{*org},
	}
}

func resolveTestCLIAuth(t *testing.T, s *mockLsStore) authpkg.CLIAuth {
	t.Helper()
	cliAuth, err := authpkg.ResolveCLIAuth(s)
	if err != nil {
		t.Fatalf("ResolveCLIAuth returned error: %v", err)
	}
	return cliAuth
}

func runLs(t *testing.T, term *terminal.Terminal, s *mockLsStore, args []string, showAll bool) error {
	t.Helper()
	return RunLs(context.Background(), term, resolveTestCLIAuth(t, s), s, args, showAll, true)
}

func TestRunLs_APIKeyJSONSkipsUserAndOrgList(t *testing.T) {
	s := newTestStore()
	s.authTokens = &entity.AuthTokens{APIKey: testAPIKey, APIKeyOrgID: "org1"}
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "owned-by-someone",
			Status:          entity.Running,
			CreatedByUserID: "other-user",
		},
		{
			ID:              "ws2",
			Name:            "owned-by-user",
			Status:          entity.Stopped,
			CreatedByUserID: "u1",
		},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON output: %v\nraw output: %s", err, out)
	}
	if len(parsed.Workspaces) != 2 {
		t.Fatalf("expected API key ls to show all org workspaces, got %d", len(parsed.Workspaces))
	}
	if s.currentUserCalls != 0 {
		t.Fatalf("expected no GetCurrentUser calls, got %d", s.currentUserCalls)
	}
	if s.getOrganizationsCall != 0 {
		t.Fatalf("expected no GetOrganizations calls, got %d", s.getOrganizationsCall)
	}
}

func TestRunLs_APIKeyUsesCredentialOrgNotCachedActiveOrg(t *testing.T) {
	s := newTestStore()
	s.authTokens = &entity.AuthTokens{APIKey: testAPIKey, APIKeyOrgID: "org-login"}
	s.org = &entity.Organization{ID: "org-set", Name: "set-org"}
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "api-key-instance",
			Status:          entity.Running,
			CreatedByUserID: "other-user",
		},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})

	if !strings.Contains(out, "api-key-instance") {
		t.Fatalf("expected workspace output, got %s", out)
	}
	if s.workspaceOrgID != "org-login" {
		t.Fatalf("expected API key credential org org-login, got %s", s.workspaceOrgID)
	}
}

func TestGetOrgForRunLs_APIKeyUsesActiveOrgDisplayName(t *testing.T) {
	s := newTestStore()
	s.authTokens = &entity.AuthTokens{APIKey: testAPIKey, APIKeyOrgID: "org-login"}
	s.org = &entity.Organization{ID: "org-login", Name: "friendly-org"}

	org, err := getOrgForRunLs(s)
	if err != nil {
		t.Fatalf("getOrgForRunLs returned error: %v", err)
	}
	if org.ID != "org-login" {
		t.Fatalf("expected org-login, got %s", org.ID)
	}
	if org.Name != "friendly-org" {
		t.Fatalf("expected friendly org name, got %s", org.Name)
	}
}

func TestRunLs_APIKeyRequiresCredentialOrg(t *testing.T) {
	s := newTestStore()
	s.authTokens = &entity.AuthTokens{APIKey: testAPIKey}
	term := terminal.New()

	err := runLs(t, term, s, nil, false)

	if err == nil {
		t.Fatal("expected missing API key org error, got nil")
	}
	if s.workspaceOrgID != "" {
		t.Fatalf("expected no workspace call, got org %s", s.workspaceOrgID)
	}
}

// captureStdout runs fn while capturing stdout and returns the output.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}

	origStdout := os.Stdout
	os.Stdout = w

	fn()

	w.Close()
	os.Stdout = origStdout

	buf := make([]byte, 64*1024)
	n, _ := r.Read(buf)
	r.Close()
	return string(buf[:n])
}

// TestRunLs_DefaultJSON verifies that `brev ls --json` outputs workspace JSON
// with the expected fields and values.
func TestRunLs_DefaultJSON(t *testing.T) {
	s := newTestStore()
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "dev-box",
			Status:          entity.Running,
			HealthStatus:    "HEALTHY",
			CreatedByUserID: "u1",
			InstanceType:    "g5.xlarge",
		},
		{
			ID:              "ws2",
			Name:            "staging",
			Status:          entity.Stopped,
			CreatedByUserID: "u1",
		},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON output: %v\nraw output: %s", err, out)
	}
	results := parsed.Workspaces

	if len(results) != 2 {
		t.Fatalf("expected 2 workspaces, got %d", len(results))
	}

	// First workspace
	if results[0].Name != "dev-box" {
		t.Errorf("expected name 'dev-box', got %q", results[0].Name)
	}
	if results[0].ID != "ws1" {
		t.Errorf("expected id 'ws1', got %q", results[0].ID)
	}
	if results[0].Status != entity.Running {
		t.Errorf("expected status %q, got %q", entity.Running, results[0].Status)
	}
	if results[0].ShellStatus != entity.Ready {
		t.Errorf("expected shell status %q, got %q", entity.Ready, results[0].ShellStatus)
	}

	// Second workspace
	if results[1].Name != "staging" {
		t.Errorf("expected name 'staging', got %q", results[1].Name)
	}
	if results[1].Status != entity.Stopped {
		t.Errorf("expected status %q, got %q", entity.Stopped, results[1].Status)
	}
}

// TestRunLs_DefaultJSON_Empty verifies that `brev ls --json` with no
// workspaces outputs a valid empty JSON array.
func TestRunLs_DefaultJSON_Empty(t *testing.T) {
	s := newTestStore()
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON: %v\nraw: %s", err, out)
	}
	if len(parsed.Workspaces) != 0 {
		t.Fatalf("expected 0 workspaces, got %d", len(parsed.Workspaces))
	}
}

// TestRunLs_InstancesJSON verifies that `brev ls instances --json` produces
// the same workspace-only output as the default.
func TestRunLs_InstancesJSON(t *testing.T) {
	s := newTestStore()
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "my-instance",
			Status:          entity.Running,
			CreatedByUserID: "u1",
		},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, []string{"instances"}, false)
		if err != nil {
			t.Fatalf("RunLs instances returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON: %v\nraw: %s", err, out)
	}
	if len(parsed.Workspaces) != 1 {
		t.Fatalf("expected 1 workspace, got %d", len(parsed.Workspaces))
	}
	if parsed.Workspaces[0].Name != "my-instance" {
		t.Errorf("expected name 'my-instance', got %q", parsed.Workspaces[0].Name)
	}
}

// TestRunLs_OrgsJSON verifies that `brev ls orgs --json` outputs org data with
// the active org marked.
func TestRunLs_OrgsJSON(t *testing.T) {
	s := newTestStore()
	s.orgs = []entity.Organization{
		{ID: "org1", Name: "primary-org"},
		{ID: "org2", Name: "secondary-org"},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, []string{"orgs"}, false)
		if err != nil {
			t.Fatalf("RunLs orgs returned error: %v", err)
		}
	})

	var results []OrgInfo
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("failed to parse JSON: %v\nraw: %s", err, out)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 orgs, got %d", len(results))
	}
	if results[0].Name != "primary-org" {
		t.Errorf("expected name 'primary-org', got %q", results[0].Name)
	}
	if !results[0].IsActive {
		t.Error("expected first org to be active")
	}
	if results[1].IsActive {
		t.Error("expected second org to not be active")
	}
}

// TestRunLs_ShowAllTable verifies that --all lists every org instance in table output.
func TestRunLs_ShowAllTable(t *testing.T) {
	s := newTestStore()
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws-mine",
			Name:            "my-ws",
			Status:          entity.Running,
			CreatedByUserID: "u1",
		},
		{
			ID:              "ws-other",
			Name:            "other-ws",
			Status:          entity.Running,
			CreatedByUserID: "u2",
		},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := RunLs(context.Background(), term, resolveTestCLIAuth(t, s), s, nil, true, false)
		if err != nil {
			t.Fatalf("RunLs --all returned error: %v", err)
		}
	})
	if !strings.Contains(out, "my-ws") || !strings.Contains(out, "other-ws") {
		t.Fatalf("expected both workspaces in table output, got:\n%s", out)
	}
	if strings.Contains(out, "brev ls --all") {
		t.Fatal("should not suggest brev ls --all when already using --all")
	}
}

// TestRunLs_ShowAll verifies that --all includes workspaces from other users.
func TestRunLs_ShowAllJSON(t *testing.T) {
	s := newTestStore()
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws-mine",
			Name:            "my-ws",
			Status:          entity.Running,
			CreatedByUserID: "u1",
		},
		{
			ID:              "ws-other",
			Name:            "other-ws",
			Status:          entity.Running,
			CreatedByUserID: "u2",
		},
	}
	term := terminal.New()

	// Without --all: only my workspaces
	outMine := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})
	var mineParsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(outMine), &mineParsed); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if len(mineParsed.Workspaces) != 1 {
		t.Fatalf("expected 1 workspace without --all, got %d", len(mineParsed.Workspaces))
	}
	if mineParsed.Workspaces[0].Name != "my-ws" {
		t.Errorf("expected 'my-ws', got %q", mineParsed.Workspaces[0].Name)
	}

	// With --all: output is always {workspaces, nodes} object.
	// Nodes fetch fails gracefully (no gRPC server), so nodes will be empty.
	outAll := captureStdout(t, func() {
		err := runLs(t, term, s, nil, true)
		if err != nil {
			t.Fatalf("RunLs --all returned error: %v", err)
		}
	})
	var allRes struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
		Nodes      []NodeInfo      `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(outAll), &allRes); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if len(allRes.Workspaces) != 2 {
		t.Fatalf("expected 2 workspaces with --all, got %d", len(allRes.Workspaces))
	}
	if len(allRes.Nodes) != 0 {
		t.Fatalf("expected 0 nodes (no gRPC server), got %d", len(allRes.Nodes))
	}
}

// TestRunLs_TooManyArgs verifies that more than one arg is rejected.
func TestRunLs_TooManyArgs(t *testing.T) {
	s := newTestStore()
	term := terminal.New()

	err := runLs(t, term, s, []string{"instances", "nodes"}, false)
	if err == nil {
		t.Fatal("expected error for too many args, got nil")
	}
}

// TestRunLs_WorkspaceGPULookup verifies that GPU info from instance types
// appears in the JSON output.
func TestRunLs_WorkspaceGPULookup(t *testing.T) {
	s := newTestStore()
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "gpu-box",
			Status:          entity.Running,
			CreatedByUserID: "u1",
			InstanceType:    "g5.xlarge",
		},
	}
	term := terminal.New()

	// The mock returns empty InstanceTypesResponse, so GPU should be "-".
	out := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON: %v\nraw: %s", err, out)
	}
	if parsed.Workspaces[0].GPU != "-" {
		t.Errorf("expected GPU '-' for unknown instance type, got %q", parsed.Workspaces[0].GPU)
	}
	if parsed.Workspaces[0].InstanceType != "g5.xlarge" {
		t.Errorf("expected instance_type 'g5.xlarge', got %q", parsed.Workspaces[0].InstanceType)
	}
}

// TestRunLs_UnhealthyStatus verifies that a running workspace with unhealthy
// status shows as UNHEALTHY.
func TestRunLs_UnhealthyStatus(t *testing.T) {
	s := newTestStore()
	s.workspaces = []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "sick-box",
			Status:          entity.Running,
			HealthStatus:    entity.Unhealthy,
			CreatedByUserID: "u1",
		},
	}
	term := terminal.New()

	out := captureStdout(t, func() {
		err := runLs(t, term, s, nil, false)
		if err != nil {
			t.Fatalf("RunLs returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON: %v", err)
	}
	if parsed.Workspaces[0].Status != entity.Unhealthy {
		t.Errorf("expected status %q, got %q", entity.Unhealthy, parsed.Workspaces[0].Status)
	}
}

// TestHandleLsArg_Routing verifies all valid arg variants route without error
// (except nodes which needs a gRPC client).
func TestHandleLsArg_Routing(t *testing.T) {
	s := newTestStore()
	term := terminal.New()
	ls := NewLs(s, term, true)

	// These should all succeed (workspace/org/instance paths use mock store).
	successArgs := []string{
		"instance", "instances",
		"org", "orgs", "organization", "organizations",
		"workspace", "workspaces",
	}
	for _, arg := range successArgs {
		if err := handleLsArg(context.Background(), ls, resolveTestCLIAuth(t, s), arg, s.org, false); err != nil {
			t.Errorf("handleLsArg(%q) returned unexpected error: %v", arg, err)
		}
	}

	// "node"/"nodes" route to RunNodes which calls the gRPC client — verify
	// it attempts the path (error expected due to no real client).
	for _, arg := range []string{"node", "nodes"} {
		_ = handleLsArg(context.Background(), ls, resolveTestCLIAuth(t, s), arg, s.org, false)
	}
}

// TestOutputWorkspacesJSON_WithNodes verifies that when nodes are present,
// the JSON output is a {workspaces, nodes} object.
func TestOutputWorkspacesJSON_WithNodes(t *testing.T) {
	s := newTestStore()
	term := terminal.New()
	ls := NewLs(s, term, true)

	workspaces := []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "dev-box",
			Status:          entity.Running,
			CreatedByUserID: "u1",
		},
	}
	nodes := []*devplanev1.ExternalNode{
		{
			Name:           "gpu-node-1",
			ExternalNodeId: "en-123",
			OrganizationId: "org1",
		},
		{
			Name:           "gpu-node-2",
			ExternalNodeId: "en-456",
			OrganizationId: "org1",
		},
	}

	out := captureStdout(t, func() {
		err := ls.outputWorkspacesJSON(workspaces, nil, nodes)
		if err != nil {
			t.Fatalf("outputWorkspacesJSON returned error: %v", err)
		}
	})

	var result struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
		Nodes      []NodeInfo      `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("failed to parse JSON: %v\nraw: %s", err, out)
	}
	if len(result.Workspaces) != 1 {
		t.Fatalf("expected 1 workspace, got %d", len(result.Workspaces))
	}
	if result.Workspaces[0].Name != "dev-box" {
		t.Errorf("expected workspace name 'dev-box', got %q", result.Workspaces[0].Name)
	}
	if len(result.Nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(result.Nodes))
	}
	if result.Nodes[0].Name != "gpu-node-1" {
		t.Errorf("expected node name 'gpu-node-1', got %q", result.Nodes[0].Name)
	}
	if result.Nodes[1].Name != "gpu-node-2" {
		t.Errorf("expected node name 'gpu-node-2', got %q", result.Nodes[1].Name)
	}
}

// TestOutputWorkspacesJSON_NoNodes verifies that when nodes is nil (--all not used),
// the JSON output is still an object with a "workspaces" key.
func TestOutputWorkspacesJSON_NoNodes(t *testing.T) {
	s := newTestStore()
	term := terminal.New()
	ls := NewLs(s, term, true)

	workspaces := []entity.Workspace{
		{
			ID:              "ws1",
			Name:            "dev-box",
			Status:          entity.Running,
			CreatedByUserID: "u1",
		},
	}

	out := captureStdout(t, func() {
		err := ls.outputWorkspacesJSON(workspaces, nil, nil)
		if err != nil {
			t.Fatalf("outputWorkspacesJSON returned error: %v", err)
		}
	})

	var parsed struct {
		Workspaces []WorkspaceInfo `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("failed to parse JSON: %v\nraw: %s", err, out)
	}
	if len(parsed.Workspaces) != 1 {
		t.Fatalf("expected 1 workspace, got %d", len(parsed.Workspaces))
	}

	// Should not contain "nodes" key when nodes is nil
	if strings.Contains(out, `"nodes"`) {
		t.Error("nil nodes should not produce a nodes key in the output")
	}
}

type lsFakeNodeService struct {
	devplanev1connect.UnimplementedExternalNodeServiceHandler
	// getNodeStatus, when set, is returned as ConnectivityInfo.Status by GetNode.
	getNodeStatus devplanev1.NetworkMemberStatus
	// failNodeID, when set, makes GetNode return an error for that node.
	failNodeID string
	// stallNodeID, when set, makes GetNode hang until its request context is done.
	stallNodeID string
	// getNodeCalls counts GetNode invocations.
	getNodeCalls atomic.Int64
	// maxInFlightGetNode tracks peak concurrent GetNode handlers.
	maxInFlightGetNode atomic.Int64
	inFlightGetNode    atomic.Int64
}

func (f *lsFakeNodeService) ListNodes(_ context.Context, req *connect.Request[devplanev1.ListNodesRequest]) (*connect.Response[devplanev1.ListNodesResponse], error) {
	if req.Msg.GetOrganizationId() != "org1" {
		return connect.NewResponse(&devplanev1.ListNodesResponse{}), nil
	}
	return connect.NewResponse(&devplanev1.ListNodesResponse{
		Items: []*devplanev1.ExternalNode{
			{Name: "gpu-node-1", ExternalNodeId: "en-123", OrganizationId: "org1"},
			{Name: "gpu-node-2", ExternalNodeId: "en-456", OrganizationId: "org1"},
		},
	}), nil
}

func (f *lsFakeNodeService) GetNode(ctx context.Context, req *connect.Request[devplanev1.GetNodeRequest]) (*connect.Response[devplanev1.GetNodeResponse], error) {
	if req.Msg.GetExternalNodeId() == f.failNodeID {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("node %s not found", req.Msg.GetExternalNodeId()))
	}
	if req.Msg.GetExternalNodeId() == f.stallNodeID {
		<-ctx.Done() // hang until the caller's deadline cancels the request
		return nil, fmt.Errorf("stalled get node canceled: %w", ctx.Err())
	}
	f.getNodeCalls.Add(1)
	inFlight := f.inFlightGetNode.Add(1)
	defer f.inFlightGetNode.Add(-1)
	for {
		max := f.maxInFlightGetNode.Load()
		if inFlight <= max || f.maxInFlightGetNode.CompareAndSwap(max, inFlight) {
			break
		}
	}
	return connect.NewResponse(&devplanev1.GetNodeResponse{
		ExternalNode: &devplanev1.ExternalNode{
			Name:           "enriched-" + req.Msg.GetExternalNodeId(),
			ExternalNodeId: req.Msg.GetExternalNodeId(),
			OrganizationId: "org1",
			ConnectivityInfo: &devplanev1.ConnectivityInfo{
				Status: f.getNodeStatus,
			},
		},
	}), nil
}

func withFakeNodeAPI(t *testing.T, fn func()) {
	t.Helper()
	_, handler := devplanev1connect.NewExternalNodeServiceHandler(&lsFakeNodeService{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	fn()
}

func withFakeNodeAPIService(t *testing.T, svc *lsFakeNodeService, fn func()) {
	t.Helper()
	_, handler := devplanev1connect.NewExternalNodeServiceHandler(svc)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	fn()
}

// TestRunNodes_EnrichesConnectivity verifies brev ls nodes shows the live
// GetNode status, not the list-provided "Unknown".
func TestRunNodes_EnrichesConnectivity(t *testing.T) {
	term := terminal.New()

	t.Run("GetNode status wins over list status", func(t *testing.T) {
		svc := &lsFakeNodeService{getNodeStatus: devplanev1.NetworkMemberStatus_NETWORK_MEMBER_STATUS_CONNECTED}
		withFakeNodeAPIService(t, svc, func() {
			ls := NewLs(newTestStore(), term, false)
			if err := ls.RunNodes(&entity.Organization{ID: "org1", Name: "org1"}); err != nil {
				t.Fatalf("RunNodes: %v", err)
			}
			if svc.getNodeCalls.Load() != 2 {
				t.Fatalf("expected 2 GetNode calls, got %d", svc.getNodeCalls.Load())
			}
		})
	})

	t.Run("GetNode failure keeps node with Unknown status", func(t *testing.T) {
		svc := &lsFakeNodeService{getNodeStatus: devplanev1.NetworkMemberStatus_NETWORK_MEMBER_STATUS_CONNECTED, failNodeID: "en-missing"}
		withFakeNodeAPIService(t, svc, func() {
			ls := NewLs(newTestStore(), term, false)
			nodes := []*devplanev1.ExternalNode{{ExternalNodeId: "en-missing"}}
			got := ls.enrichNodesWithConnectivity(context.Background(), nodes)
			if len(got) != 1 || got[0] != nodes[0] {
				t.Fatalf("expected original node retained, got %+v", got)
			}
			if status := nodeConnectionStatus(got[0]); status != "Unknown" {
				t.Fatalf("expected Unknown status on failed enrichment, got %q", status)
			}
		})
	})

	t.Run("stalled GetNode does not block past the enrichment deadline", func(t *testing.T) {
		svc := &lsFakeNodeService{getNodeStatus: devplanev1.NetworkMemberStatus_NETWORK_MEMBER_STATUS_CONNECTED, stallNodeID: "en-slow"}
		withFakeNodeAPIService(t, svc, func() {
			ls := NewLs(newTestStore(), term, false)
			nodes := []*devplanev1.ExternalNode{
				{ExternalNodeId: "en-slow", ConnectivityInfo: &devplanev1.ConnectivityInfo{Status: devplanev1.NetworkMemberStatus_NETWORK_MEMBER_STATUS_UNSPECIFIED}},
				{ExternalNodeId: "en-fast"},
			}
			done := make(chan struct{})
			var got []*devplanev1.ExternalNode
			go func() {
				defer close(done)
				got = ls.enrichNodesWithConnectivity(context.Background(), nodes)
			}()
			select {
			case <-done:
			case <-time.After(nodeStatusFetchTimeout + 10*time.Second):
				t.Fatalf("enrichment still blocked after %v deadline", nodeStatusFetchTimeout)
			}
			if len(got) != 2 {
				t.Fatalf("expected all nodes returned, got %d", len(got))
			}
			// The stalled node keeps its list-provided status instead of hanging ls.
			if status := nodeConnectionStatus(got[0]); status != "Unknown" {
				t.Fatalf("expected stalled node to keep list status Unknown, got %q", status)
			}
			// Healthy nodes still get enriched before the deadline.
			if status := nodeConnectionStatus(got[1]); status != "Connected" {
				t.Fatalf("expected fast node enriched to Connected, got %q", status)
			}
		})
	})
}

// TestRunLs_ShowAllJSON_WithNodes verifies --all includes nodes from listNodes.
func TestRunLs_ShowAllJSON_WithNodes(t *testing.T) {
	term := terminal.New()

	t.Run("matching org returns nodes", func(t *testing.T) {
		s := newTestStore()
		s.workspaces = []entity.Workspace{
			{ID: "ws1", Name: "my-ws", Status: entity.Running, CreatedByUserID: "u1"},
		}
		withFakeNodeAPI(t, func() {
			out := captureStdout(t, func() {
				if err := runLs(t, term, s, nil, true); err != nil {
					t.Fatalf("RunLs --all: %v", err)
				}
			})
			var res struct {
				Workspaces []WorkspaceInfo `json:"workspaces"`
				Nodes      []NodeInfo      `json:"nodes"`
			}
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				t.Fatalf("parse JSON: %v\n%s", err, out)
			}
			if len(res.Nodes) != 2 || res.Nodes[0].Name != "enriched-en-123" {
				t.Fatalf("expected 2 enriched nodes from listNodes, got %+v", res.Nodes)
			}
		})
	})

	t.Run("other org returns no nodes", func(t *testing.T) {
		s := newTestStore()
		s.org = &entity.Organization{ID: "other-org", Name: "other-org"}
		s.orgs = []entity.Organization{*s.org}
		s.workspaces = []entity.Workspace{
			{ID: "ws1", Name: "my-ws", Status: entity.Running, CreatedByUserID: "u1"},
		}
		withFakeNodeAPI(t, func() {
			out := captureStdout(t, func() {
				if err := runLs(t, term, s, nil, true); err != nil {
					t.Fatalf("RunLs --all: %v", err)
				}
			})
			var res struct {
				Workspaces []WorkspaceInfo `json:"workspaces"`
				Nodes      []NodeInfo      `json:"nodes"`
			}
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				t.Fatalf("parse JSON: %v\n%s", err, out)
			}
			if len(res.Nodes) != 0 {
				t.Fatalf("expected 0 nodes for non-org1 org, got %+v", res.Nodes)
			}
		})
	})
}

func TestBuildStatusFromEnvironmentTasksReachesOutput(t *testing.T) {
	workspaces := []entity.Workspace{{ID: "env-build", Name: "building-box"}}
	applyStatuses(workspaces, []*devplanev1.Environment{{
		EnvironmentId: "env-build",
		Status:        devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_BUILDING,
		Tasks:         []*devplanev1.Task{{Name: "environment-build", Status: "running"}},
	}})
	out := captureStdout(t, func() {
		err := NewLs(newTestStore(), terminal.New(), true).outputWorkspacesJSON(workspaces, nil, nil)
		assert.NoError(t, err)
	})
	var result struct {
		Workspaces []map[string]any `json:"workspaces"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if assert.Len(t, result.Workspaces, 1) {
		assert.Equal(t, "BUILDING", result.Workspaces[0]["build_status"])
	}
	for _, render := range []func(){
		func() { displayWorkspacesTable(terminal.New(), workspaces, nil) },
		func() { displayWorkspacesTablePlain(workspaces, nil) },
	} {
		out := captureStdout(t, render)
		assert.Contains(t, out, "BUILD")
		assert.Contains(t, out, "BUILDING")
	}
}
