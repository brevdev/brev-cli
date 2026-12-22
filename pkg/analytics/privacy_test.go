package analytics

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/brevdev/brev-cli/pkg/files"
	"github.com/posthog/posthog-go"
	"github.com/spf13/cobra"
)

type privacyRecorder struct {
	posthog.Client
	events []posthog.Message
	flags  []posthog.FeatureFlagPayload
}

func (r *privacyRecorder) Enqueue(m posthog.Message) error {
	r.events = append(r.events, m)
	return nil
}
func (r *privacyRecorder) IsFeatureEnabled(p posthog.FeatureFlagPayload) (interface{}, error) {
	r.flags = append(r.flags, p)
	return true, nil
}

type privacyUserStore struct{}

func (privacyUserStore) GetCurrentUserID() (string, error) { return "secret-account", nil }

func TestPrivacyCommandAndFeedbackNeverLinkAccounts(t *testing.T) {
	t.Setenv("DO_NOT_TRACK", "")
	t.Setenv("BREV_NO_ANALYTICS", "")
	// Use an isolated settings file to cover migration from an already-aliased ID.
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if err := files.WritePersonalSettings(files.AppFs, dir, &files.PersonalSettings{AnalyticsID: "secret-old-aliased-id"}); err != nil {
		t.Fatal(err)
	}
	r := &privacyRecorder{}
	clientOnce = sync.Once{}
	clientOnce.Do(func() { client = r })
	userStore = privacyUserStore{}
	t.Cleanup(func() { client = nil; clientOnce = sync.Once{}; userStore = nil; storedCmd = nil; storedUser = "" })
	id := GetOrCreateAnalyticsID()
	if strings.Contains(id, "secret") || id != GetOrCreateAnalyticsID() {
		t.Fatal("analytics ID is linked or unstable within invocation")
	}
	cmd := &cobra.Command{Use: "test"}
	cmd.Flags().String("name", "secret-person", "")
	if err := cmd.Flags().Set("name", "secret-person"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", "/Users/secret-person/bin/shell")
	CaptureCommand("secret-account", cmd)
	CaptureCommandError()
	CaptureFeedback("secret-account", "my email is secret@example.com")
	IdentifyUser("secret-account")
	if !IsSSHCertRequired() {
		t.Fatal("functional flag was not evaluated")
	}
	if len(r.events) != 3 {
		t.Fatalf("events: %d", len(r.events))
	}
	for _, event := range r.events {
		capture, ok := event.(posthog.Capture)
		if !ok {
			t.Fatalf("unexpected identity event %T", event)
		}
		if capture.DistinctId != id || capture.Properties["$process_person_profile"] != false {
			t.Fatal("capture is account-linked")
		}
		data, err := json.Marshal(capture.APIfy())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "secret") {
			t.Fatalf("PII reached SDK serialization: %s", data)
		}
	}
	if len(r.flags) != 4 {
		t.Fatalf("flag lookups: %d", len(r.flags))
	}
	for _, p := range r.flags {
		if p.DistinctId != "secret-account" || p.SendFeatureFlagEvents == nil || *p.SendFeatureFlagEvents {
			t.Fatal("functional flag identity or analytics suppression changed")
		}
	}
	if err := SetAnalyticsPreference(false); err != nil {
		t.Fatal(err)
	}
	CaptureCommand("secret-account", cmd)
	CaptureFeedback("secret-account", "secret message")
	if len(r.events) != 3 {
		t.Fatal("opt-out did not suppress telemetry")
	}
}
