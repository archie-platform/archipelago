package main

import (
	"context"
	"testing"
)

func TestDeliverIncidentCreatesThenFindsOnRetry(t *testing.T) {
	s, fake := newTestConnector(t)
	ctx := context.Background()
	in := raw(map[string]any{
		"short_description": "demo: /tmp at 85%",
		"description":       "runner leftovers older than 24h",
		"note":              "first note",
	})
	first, err := s.Deliver(ctx, incidentDelivery, in, "key-1")
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	second, err := s.Deliver(ctx, incidentDelivery, in, "key-1")
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if first != second {
		t.Fatalf("retry returned %q, want %q", second, first)
	}
	if n := len(fake.tables[incidentTable]); n != 1 {
		t.Fatalf("incidents = %d, want 1", n)
	}
}

func TestDeliverIncidentUpdatesNamedIncident(t *testing.T) {
	s, fake := newTestConnector(t)
	ctx := context.Background()
	fake.tables[incidentTable] = []map[string]any{{
		"sys_id": "0000000000000001", "number": "INC0000001", "state": "1",
	}}
	_, err := s.Deliver(ctx, incidentDelivery, raw(map[string]any{
		"number": "INC0000001", "short_description": "demo", "state": "2", "note": "semaphore ran it",
	}), "key-2")
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	row := fake.tables[incidentTable][0]
	if row["state"] != "2" || row["comments"] != "semaphore ran it" {
		t.Fatalf("row = %v", row)
	}
	if n := len(fake.tables[incidentTable]); n != 1 {
		t.Fatalf("incidents = %d, want 1: an update must not create", n)
	}
}

func TestDeliverIncidentUnknownNumberFails(t *testing.T) {
	s, _ := newTestConnector(t)
	_, err := s.Deliver(context.Background(), incidentDelivery, raw(map[string]any{
		"number": "INC9999999", "short_description": "demo",
	}), "key-3")
	if err == nil {
		t.Fatal("expected an error for an unknown incident number")
	}
}

func TestPollIncidentsEmitsUpdates(t *testing.T) {
	s, fake := newTestConnector(t)
	fake.tables[incidentTable] = []map[string]any{
		{"sys_id": "0000000000000001", "number": "INC0000001", "state": "2", "short_description": "demo", "sys_updated_on": "2026-11-16 10:00:00"},
	}
	events, cursor, err := s.pollIncidents(context.Background(), "")
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if len(events) != 1 || events[0].Type != incidentUpdated || events[0].LinkKey != "INC0000001" {
		t.Fatalf("events = %+v", events)
	}
	if cursor != "2026-11-16 10:00:00|0000000000000001" {
		t.Fatalf("cursor = %q", cursor)
	}
}
