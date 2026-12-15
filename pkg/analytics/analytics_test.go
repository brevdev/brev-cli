package analytics

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/brevdev/brev-cli/pkg/cmd/version"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTrackEventSendsCLIIdentity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("BREV_NO_ANALYTICS", "")

	called := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/api/brevent", r.URL.Path)
		assert.Equal(t, "cli", r.Header.Get("X-Brev-Client"))
		assert.Equal(t, []string{version.Version}, r.Header.Values("X-Brev-Client-Version"))
		assert.Empty(t, r.Header.Get("Authorization"))
		called <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	t.Setenv("BREV_API_URL", server.URL)

	require.NoError(t, TrackEvent(EventData{EventName: "test"}))
	assert.Len(t, called, 1)
}
