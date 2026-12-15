// Package brevhttp provides HTTP helpers for calls to Brev APIs.
package brevhttp

import (
	"errors"
	"net/http"
	"strings"

	"github.com/brevdev/brev-cli/pkg/cmd/version"
)

const CLIClientName = "cli"

// SetCLIIdentityHeaders identifies the CLI build on requests to Brev APIs.
func SetCLIIdentityHeaders(headers http.Header) {
	headers.Set("X-Brev-Client", CLIClientName)
	headers.Set("X-Brev-Client-Version", version.Version)
}

// CheckRedirect keeps Brev API metadata and credentials within the original origin.
func CheckRedirect(req *http.Request, via []*http.Request) error {
	origin := via[0].URL
	if req.URL.Scheme != origin.Scheme || !strings.EqualFold(req.URL.Host, origin.Host) {
		return http.ErrUseLastResponse
	}
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return nil
}
