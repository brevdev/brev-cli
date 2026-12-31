package analytics

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/brevdev/brev-cli/pkg/files"
	"github.com/posthog/posthog-go"
	"github.com/spf13/afero"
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
	if strings.Contains(id, "secret") || id == GetOrCreateAnalyticsID() {
		t.Fatal("analytics identity was reused")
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
	if len(r.events) != 4 {
		t.Fatalf("events: %d", len(r.events))
	}
	ids := map[string]bool{}
	profiles := 0
	for _, event := range r.events {
		if profile, ok := event.(posthog.Identify); ok {
			profiles++
			if profile.DistinctId != "secret-account" || !profile.DisableGeoIP {
				t.Fatal("functional profile identity changed")
			}
			continue
		}
		capture, ok := event.(posthog.Capture)
		if !ok {
			t.Fatalf("unexpected message %T", event)
		}
		if capture.DistinctId == "" || capture.DistinctId == id || ids[capture.DistinctId] || capture.Properties["$process_person_profile"] != false {
			t.Fatal("activity identity was reused or linked")
		}
		ids[capture.DistinctId] = true
		data, err := json.Marshal(capture.APIfy())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "secret") {
			t.Fatalf("PII reached SDK serialization: %s", data)
		}
	}
	if profiles != 1 {
		t.Fatal("functional profile write was lost")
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
	if len(r.events) != 4 {
		t.Fatal("opt-out did not suppress telemetry")
	}
	IdentifyUser("secret-account")
	if len(r.events) != 5 {
		t.Fatal("analytics opt-out suppressed functional profile writes")
	}
	userStore = nil
	if featureFlagID() != "secret-old-aliased-id" {
		t.Fatal("anonymous flag bucketing changed")
	}
	if GetOrCreateAnalyticsID() == featureFlagID() {
		t.Fatal("flag and activity identities overlap")
	}
}

func TestAnonymousFlagIdentityPersistsWithoutLinkingActivity(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	userStore = nil
	id := featureFlagID()
	if id == "" || id != featureFlagID() {
		t.Fatal("anonymous flag identity is not stable")
	}
	if id == GetOrCreateAnalyticsID() {
		t.Fatal("flag identity was used for activity")
	}
}

func TestAnonymousFlagEvaluationSupportsReadOnlySettings(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	userStore = nil
	original := files.AppFs
	files.AppFs = afero.NewReadOnlyFs(afero.NewMemMapFs())
	t.Cleanup(func() { files.AppFs = original })
	id := featureFlagID()
	if id == "" || id != featureFlagID() {
		t.Fatal("read-only settings prevented stable flag evaluation")
	}
	if id == GetOrCreateAnalyticsID() {
		t.Fatal("flag and activity identities overlap")
	}
}
