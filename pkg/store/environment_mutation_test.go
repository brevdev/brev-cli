package store

import (
	"context"
	"net/http/httptest"
	"testing"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type environmentMutationService struct {
	devplanev1connect.UnimplementedEnvironmentServiceHandler
}

func (environmentMutationService) StopEnvironmentInstance(_ context.Context, req *connect.Request[devplanev1.StopEnvironmentInstanceRequest]) (*connect.Response[devplanev1.StopEnvironmentInstanceResponse], error) {
	if req.Msg.GetEnvironmentId() != "env-stop" || req.Header().Get("Authorization") != "Bearer token" {
		return nil, connect.NewError(connect.CodeInvalidArgument, nil)
	}
	return connect.NewResponse(&devplanev1.StopEnvironmentInstanceResponse{
		Environment: &devplanev1.Environment{Status: devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_STOPPING},
	}), nil
}

func (environmentMutationService) DeleteEnvironment(_ context.Context, req *connect.Request[devplanev1.DeleteEnvironmentRequest]) (*connect.Response[devplanev1.DeleteEnvironmentResponse], error) {
	if req.Msg.GetEnvironmentId() != "env-delete" || req.Header().Get("Authorization") != "Bearer token" {
		return nil, connect.NewError(connect.CodePermissionDenied, nil)
	}
	return connect.NewResponse(&devplanev1.DeleteEnvironmentResponse{}), nil
}

func TestWorkspaceMutationsUseDevPlane(t *testing.T) {
	_, handler := devplanev1connect.NewEnvironmentServiceHandler(environmentMutationService{})
	server := httptest.NewServer(handler)
	defer server.Close()
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	token := "token"
	fileStore, _, _ := newAuthTokenTestStore(t)
	s := fileStore.WithAuthHTTPClient(NewAuthHTTPClient(MockAuth{token: &token}, server.URL))

	require.NoError(t, s.StopWorkspace(t.Context(), "env-stop"))
	require.NoError(t, s.DeleteWorkspace(t.Context(), "env-delete"))
	assert.Equal(t, connect.CodePermissionDenied, connect.CodeOf(s.DeleteWorkspace(t.Context(), "env-forbidden")))
}
