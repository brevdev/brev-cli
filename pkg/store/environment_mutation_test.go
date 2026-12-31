package store

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"
	devplanev1 "buf.build/gen/go/brevdev/devplane/protocolbuffers/go/devplaneapi/v1"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/auth"
	"github.com/brevdev/brev-cli/pkg/entity"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
)

type environmentMutationService struct {
	devplanev1connect.UnimplementedEnvironmentServiceHandler
	token string
	err   error
}

func (s environmentMutationService) StopEnvironmentInstance(_ context.Context, req *connect.Request[devplanev1.StopEnvironmentInstanceRequest]) (*connect.Response[devplanev1.StopEnvironmentInstanceResponse], error) {
	if req.Msg.GetEnvironmentId() != "env-stop" || req.Header().Get("Authorization") != "Bearer "+s.token {
		return nil, connect.NewError(connect.CodeInvalidArgument, nil)
	}
	if s.err != nil {
		return nil, s.err
	}
	return connect.NewResponse(&devplanev1.StopEnvironmentInstanceResponse{
		Environment: &devplanev1.Environment{Status: devplanev1.EnvironmentStatus_ENVIRONMENT_STATUS_STOPPING},
	}), nil
}

func (s environmentMutationService) DeleteEnvironment(_ context.Context, req *connect.Request[devplanev1.DeleteEnvironmentRequest]) (*connect.Response[devplanev1.DeleteEnvironmentResponse], error) {
	if req.Msg.GetEnvironmentId() != "env-delete" || req.Header().Get("Authorization") != "Bearer "+s.token {
		return nil, connect.NewError(connect.CodeInvalidArgument, nil)
	}
	if s.err != nil {
		return nil, s.err
	}
	return connect.NewResponse(&devplanev1.DeleteEnvironmentResponse{}), nil
}

func newEnvironmentMutationTestStore(t *testing.T, service environmentMutationService) *AuthHTTPStore {
	t.Helper()
	_, handler := devplanev1connect.NewEnvironmentServiceHandler(service)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	t.Setenv(auth.APIKeyEnvVar, "")
	fileStore, _, _ := newAuthTokenTestStore(t)
	if auth.IsBrevAPIKey(service.token) {
		require.NoError(t, fileStore.SaveAuthTokens(entity.AuthTokens{APIKey: service.token}))
	}
	return fileStore.WithAuthHTTPClient(NewAuthHTTPClient(MockAuth{token: &service.token}, server.URL))
}

func TestWorkspaceMutationsUseDevPlane(t *testing.T) {
	s := newEnvironmentMutationTestStore(t, environmentMutationService{token: "token"})

	require.NoError(t, s.StopWorkspace(t.Context(), "env-stop"))
	require.NoError(t, s.DeleteWorkspace(t.Context(), "env-delete"))
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(s.DeleteWorkspace(t.Context(), "invalid-id")))
}

func TestWorkspaceMutationAuthErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		token   string
		code    connect.Code
		message string
	}{
		{
			name:    "API key without write access",
			token:   testAPIKey,
			code:    connect.CodePermissionDenied,
			message: "Permission denied. Use an API key with write access to this instance.",
		},
		{
			name:    "user without instance permission",
			token:   "token",
			code:    connect.CodePermissionDenied,
			message: "Permission denied. Ask your organization admin for access to modify this instance.",
		},
		{
			name:    "expired login",
			token:   "token",
			code:    connect.CodeUnauthenticated,
			message: "Authentication failed. Run 'brev login' and try again.",
		},
		{
			name:    "invalid API key",
			token:   testAPIKey,
			code:    connect.CodeUnauthenticated,
			message: "API key authentication failed. Check your Brev API key and try again.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newEnvironmentMutationTestStore(t, environmentMutationService{
				token: tc.token,
				err:   connect.NewError(tc.code, errors.New("auth rejected")),
			})

			stopErr := s.StopWorkspace(t.Context(), "env-stop")
			deleteErr := s.DeleteWorkspace(t.Context(), "env-delete")
			assert.EqualError(t, stopErr, tc.message)
			assert.EqualError(t, deleteErr, tc.message)
			var validationErr breverrors.ValidationError
			assert.ErrorAs(t, stopErr, &validationErr)
			assert.ErrorAs(t, deleteErr, &validationErr)
		})
	}
}

func TestWorkspaceMutationFailedPreconditionShowsMessage(t *testing.T) {
	s := newEnvironmentMutationTestStore(t, environmentMutationService{
		token: "token",
		err:   connect.NewError(connect.CodeFailedPrecondition, errors.New("instance can't be stopped in its current state")),
	})

	err := s.StopWorkspace(t.Context(), "env-stop")

	assert.EqualError(t, err, "instance can't be stopped in its current state")
	var validationErr breverrors.ValidationError
	assert.ErrorAs(t, err, &validationErr)
}
