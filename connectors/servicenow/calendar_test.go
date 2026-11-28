package main

import (
	"context"
	json "encoding/json/v2"
	"testing"
)

func TestLookupBlackoutsReturnsActiveWindow(t *testing.T) {
	s, fake := newTestConnector(t)
	fake.tables[spanTable] = []map[string]any{
		{"name": "release freeze", "schedule.type": "blackout", "schedule": "sched-1", "start": "2026-11-16 08:00:00", "end": "2026-11-16 18:00:00"},
		{"name": "old freeze", "schedule.type": "blackout", "schedule": "sched-2", "start": "2026-11-15 08:00:00", "end": "2026-11-15 18:00:00"},
	}
	out, found, err := s.Lookup(context.Background(), blackoutsLookup, raw(map[string]any{"at": "2026-11-16T12:00:00Z"}))
	if err != nil || !found {
		t.Fatalf("lookup: found=%v err=%v", found, err)
	}
	var got struct {
		Blackouts []blackout `json:"blackouts"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Blackouts) != 1 || got.Blackouts[0].Name != "release freeze" || got.Blackouts[0].Schedule != "sched-1" {
		t.Fatalf("blackouts = %+v, want only the active one", got.Blackouts)
	}
}

func TestLookupBlackoutsNoneActiveStillFound(t *testing.T) {
	s, _ := newTestConnector(t)
	out, found, err := s.Lookup(context.Background(), blackoutsLookup, raw(map[string]any{"at": "2026-11-20T12:00:00Z"}))
	if err != nil || !found {
		t.Fatalf("lookup: found=%v err=%v", found, err)
	}
	var got struct {
		Blackouts []blackout `json:"blackouts"`
	}
	_ = json.Unmarshal(out, &got)
	if len(got.Blackouts) != 0 {
		t.Fatalf("blackouts = %+v, want none", got.Blackouts)
	}
}

func TestLookupBlackoutsBadTimeFails(t *testing.T) {
	s, _ := newTestConnector(t)
	_, _, err := s.Lookup(context.Background(), blackoutsLookup, raw(map[string]any{"at": "next tuesday"}))
	if err == nil {
		t.Fatal("expected an error for a non-RFC 3339 time")
	}
}
