package store

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/go-resty/resty/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/brevdev/brev-cli/pkg/cmd/version"
)

type failingAuth struct{}

func (failingAuth) GetAccessToken() (string, error) {
	return "", errors.New("token unavailable")
}

type requestTestAuth string

func (a requestTestAuth) GetAccessToken() (string, error) {
	return string(a), nil
}

func TestBrevAPIRequestIdentity(t *testing.T) {
	for _, token := range []string{"", "jwt-token", "bak-test-key"} {
		t.Run("REST/"+token, func(t *testing.T) {
			server := newIdentityTestServer(t, token)
			client := newIdentityTestRESTClient(server.URL, token)
			resp, err := client.R().Get("/api?protocol=rest")
			require.NoError(t, err)
			assert.Equal(t, http.StatusNoContent, resp.StatusCode())
		})
		t.Run("ConnectRPC/"+token, func(t *testing.T) {
			server := newIdentityTestServer(t, token)
			client := newIdentityTestRPCClient(token)
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
				server.URL+"/devplaneapi.v1.ExternalNodeService/ListNodes?connect=v1", nil)
			require.NoError(t, err)
			resp, err := client.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close() //nolint:errcheck // test
			assert.Equal(t, http.StatusNoContent, resp.StatusCode)
		})
	}
}

func newIdentityTestRESTClient(baseURL, token string) *resty.Client {
	if token == "" {
		return NewNoAuthHTTPClient(baseURL).restyClient
	}
	return NewAuthHTTPClient(requestTestAuth(token), baseURL).restyClient
}

func newIdentityTestRPCClient(token string) *http.Client {
	if token == "" {
		return NewPublicHTTPClient()
	}
	return NewAuthenticatedHTTPClient(requestTestAuth(token))
}

func newIdentityTestServer(t *testing.T, token string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantAuthorization := ""
		if token != "" {
			wantAuthorization = "Bearer " + token
		}
		assert.Equal(t, wantAuthorization, r.Header.Get("Authorization"))
		assert.Equal(t, "cli", r.Header.Get("X-Brev-Client"))
		assert.Equal(t, []string{version.Version}, r.Header.Values("X-Brev-Client-Version"))
		query := r.URL.Query()
		assert.Equal(t, "cli", query.Get("utm_source"))
		assert.Equal(t, version.Version, query.Get("cli_version"))
		assert.Equal(t, runtime.GOOS, query.Get("os"))
		if r.URL.Path == "/api" {
			assert.Equal(t, "rest", query.Get("protocol"))
		} else {
			assert.Equal(t, "v1", query.Get("connect"))
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestBrevAPIRedirectStaysOnOrigin(t *testing.T) {
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("Brev API client followed a redirect to a different origin")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer external.Close()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/same-origin" {
			assert.Equal(t, "cli", r.Header.Get("X-Brev-Client"))
			assert.Equal(t, "Bearer bak-test-key", r.Header.Get("Authorization"))
			http.Redirect(w, r, external.URL, http.StatusTemporaryRedirect)
			return
		}
		http.Redirect(w, r, "/same-origin", http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	restResp, err := newIdentityTestRESTClient(server.URL, "bak-test-key").R().Get("/api")
	require.NoError(t, err)
	assert.Equal(t, http.StatusTemporaryRedirect, restResp.StatusCode())
	assert.Equal(t, external.URL, restResp.Header().Get("Location"))

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/api", nil)
	require.NoError(t, err)
	rpcResp, err := newIdentityTestRPCClient("bak-test-key").Do(req)
	require.NoError(t, err)
	defer rpcResp.Body.Close() //nolint:errcheck // test
	assert.Equal(t, http.StatusTemporaryRedirect, rpcResp.StatusCode)
	assert.Equal(t, external.URL, rpcResp.Header.Get("Location"))
}

func TestAuthenticatedHTTPClientPropagatesTokenError(t *testing.T) {
	client := NewAuthenticatedHTTPClient(failingAuth{})

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://localhost", nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close() //nolint:errcheck // test
		t.Fatal("expected error from token provider")
	}
}
