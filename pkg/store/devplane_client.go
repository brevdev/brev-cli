package store

import (
	"net/http"

	devplanev1connect "buf.build/gen/go/brevdev/devplane/connectrpc/go/devplaneapi/v1/devplaneapiv1connect"

	"github.com/brevdev/brev-cli/pkg/brevhttp"
	breverrors "github.com/brevdev/brev-cli/pkg/errors"
)

// DevPlaneClient bundles dev-plane's ConnectRPC service clients over a single HTTP client
type DevPlaneClient struct {
	Instances      devplanev1connect.InstanceServiceClient
	Environments   devplanev1connect.EnvironmentServiceClient
	Organizations  devplanev1connect.OrganizationServiceClient
	ExternalNodes  devplanev1connect.ExternalNodeServiceClient
	ManagedSecrets devplanev1connect.ManagedSecretServiceClient
}

// NewAuthenticatedHTTPClient builds the HTTP client shared by every authenticated
// dev-plane ConnectRPC service. It injects the bearer token from auth and the CLI
// identity and legacy attribution on each request.
func NewAuthenticatedHTTPClient(auth Auth) *http.Client {
	return &http.Client{
		Transport:     &authenticatedTransport{provider: auth, base: http.DefaultTransport},
		CheckRedirect: brevhttp.CheckRedirect,
	}
}

// NewPublicHTTPClient builds the HTTP client used by unauthenticated dev-plane
// public routes. It adds CLI identity and legacy attribution.
func NewPublicHTTPClient() *http.Client {
	return &http.Client{
		Transport:     attributionTransport{base: http.DefaultTransport},
		CheckRedirect: brevhttp.CheckRedirect,
	}
}

// NewDevPlaneClient builds an authenticated bundle over one shared HTTP client.
func NewDevPlaneClient(auth Auth, baseURL string) *DevPlaneClient {
	return newDevPlaneClient(NewAuthenticatedHTTPClient(auth), baseURL)
}

// NewPublicDevPlaneClient builds an unauthenticated bundle for dev-plane's public routes.
func NewPublicDevPlaneClient(baseURL string) *DevPlaneClient {
	return newDevPlaneClient(NewPublicHTTPClient(), baseURL)
}

func newDevPlaneClient(httpClient *http.Client, baseURL string) *DevPlaneClient {
	return &DevPlaneClient{
		Instances:      devplanev1connect.NewInstanceServiceClient(httpClient, baseURL),
		Environments:   devplanev1connect.NewEnvironmentServiceClient(httpClient, baseURL),
		Organizations:  devplanev1connect.NewOrganizationServiceClient(httpClient, baseURL),
		ExternalNodes:  devplanev1connect.NewExternalNodeServiceClient(httpClient, baseURL),
		ManagedSecrets: devplanev1connect.NewManagedSecretServiceClient(httpClient, baseURL),
	}
}

// DevPlane returns the store's authenticated dev-plane client bundle. It is
// built in WithAuthHTTPClient, so commands and store methods share one HTTP
// client and one base URL. Expected to have been created via WithAuthHTTPClient
func (s *AuthHTTPStore) DevPlane() *DevPlaneClient {
	return s.devPlaneClient
}

type authenticatedTransport struct {
	provider Auth
	base     http.RoundTripper
}

func (t *authenticatedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.provider.GetAccessToken()
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+token)
	brevhttp.SetCLIIdentityHeaders(req.Header)
	AddCLIAttributionParams(req)
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, breverrors.WrapAndTrace(err)
	}
	return resp, nil
}
