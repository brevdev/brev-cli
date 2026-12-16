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

type environmentListService struct {
	devplanev1connect.UnimplementedOrganizationServiceHandler
	requests []*devplanev1.ListOrganizationComputeResourcesRequest
}

func (s *environmentListService) ListOrganizationComputeResources(_ context.Context, req *connect.Request[devplanev1.ListOrganizationComputeResourcesRequest]) (*connect.Response[devplanev1.ListOrganizationComputeResourcesResponse], error) {
	s.requests = append(s.requests, req.Msg)
	response := &devplanev1.ListOrganizationComputeResourcesResponse{}
	if req.Msg.GetPageParams().GetPageToken() == "" {
		response.NextPageToken = "second-page"
	}
	return connect.NewResponse(response), nil
}

func TestGetEnvironmentsByOrgRequestsTasksOnEveryPage(t *testing.T) {
	svc := &environmentListService{}
	_, handler := devplanev1connect.NewOrganizationServiceHandler(svc)
	server := httptest.NewServer(handler)
	defer server.Close()
	t.Setenv("BREV_PUBLIC_API_URL", server.URL)
	token := "token"
	fileStore, _, _ := newAuthTokenTestStore(t)
	s := fileStore.WithAuthHTTPClient(NewAuthHTTPClient(MockAuth{token: &token}, server.URL))
	_, err := s.GetEnvironmentsByOrg(t.Context(), "org-1")
	require.NoError(t, err)
	require.Len(t, svc.requests, 2)
	for _, req := range svc.requests {
		assert.Equal(t, "org-1", req.GetOrganizationId())
		assert.True(t, req.GetOptions().GetEnvironmentOptions().GetTasks())
		assert.True(t, req.GetOptions().GetEnvironmentOptions().GetInstance())
	}
}
