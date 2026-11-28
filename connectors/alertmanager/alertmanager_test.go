package main

import (
	json "encoding/json/v2"
	"testing"
)

const firing = `{"version":"4","status":"firing","receiver":"archie","groupKey":"{}:{alertname=\"DiskPressure\"}",
 "alerts":[{"status":"firing","labels":{"alertname":"DiskPressure","instance":"web-1","mountpoint":"/tmp"},
 "annotations":{"summary":"/tmp is 85% full"},"startsAt":"2026-11-15T06:00:00Z","endsAt":"0001-01-01T00:00:00Z",
 "fingerprint":"a1b2c3"}]}`

const resolved = `{"version":"4","status":"resolved","receiver":"archie","groupKey":"g",
 "alerts":[{"status":"resolved","labels":{"alertname":"DiskPressure"},"startsAt":"2026-11-15T06:00:00Z",
 "endsAt":"2026-11-15T06:20:00Z","fingerprint":"a1b2c3"}]}`

// TestParseKeepsTheDedupeAndLinkContract guards R1 and R5 at the source: the
// same firing alert always yields the same source event id, a resolve carries
// its firing's link key under a different id, and malformed or foreign input
// is refused rather than turned into events.
func TestParseKeepsTheDedupeAndLinkContract(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantErr  bool
		wantID   string
		wantLink string
	}{
		{name: "firing alert", body: firing, wantID: "a1b2c3:2026-11-15T06:00:00Z:firing", wantLink: "a1b2c3:2026-11-15T06:00:00Z"},
		{name: "resolve links to its firing", body: resolved, wantID: "a1b2c3:2026-11-15T06:00:00Z:resolved", wantLink: "a1b2c3:2026-11-15T06:00:00Z"},
		{name: "not JSON", body: `not json`, wantErr: true},
		{name: "wrong webhook version", body: `{"version":"3","alerts":[]}`, wantErr: true},
		{name: "alert without a fingerprint", body: `{"version":"4","alerts":[{"status":"firing","startsAt":"2026-11-15T06:00:00Z"}]}`, wantErr: true},
		{name: "alert with an unknown status", body: `{"version":"4","alerts":[{"status":"pending","fingerprint":"x","startsAt":"2026-11-15T06:00:00Z"}]}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events, err := alertmanager{}.Parse(t.Context(), []byte(tt.body), nil)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Parse accepted %s", tt.body)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if len(events) != 1 {
				t.Fatalf("events = %d, want 1", len(events))
			}
			e := events[0]
			if e.SourceEventID != tt.wantID || e.LinkKey != tt.wantLink {
				t.Fatalf("id, link = %q, %q; want %q, %q", e.SourceEventID, e.LinkKey, tt.wantID, tt.wantLink)
			}
			var fields map[string]any
			if err := json.Unmarshal(e.Fields, &fields); err != nil || fields["fingerprint"] != "a1b2c3" {
				t.Fatalf("fields = %s (%v)", e.Fields, err)
			}
		})
	}
}
