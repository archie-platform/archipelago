package main

import (
	"context"
	"testing"
	"time"

	"github.com/archie-platform/archipelago/sdk/connector"
)

func TestListenEmitsBatchedEventsAndAdvancesCursor(t *testing.T) {
	s, fake := newTestConnector(t)
	fake.tables[changeTable] = []map[string]any{
		{"sys_id": "0000000000000011", "number": "CHG0000011", "approval": "Approved", "state": "-3", "sys_updated_on": "2026-11-16 10:01:00"},
	}
	fake.tables[incidentTable] = []map[string]any{
		{"sys_id": "0000000000000021", "number": "INC0000021", "state": "2", "short_description": "demo", "sys_updated_on": "2026-11-16 10:02:00"},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var got []connector.Event
	var cursor string
	done := make(chan error, 1)
	go func() {
		done <- s.Listen(ctx, "", func(events []connector.Event, c string) error {
			got = append(got, events...)
			cursor = c
			cancel()
			return nil
		})
	}()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("listen returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("listen did not emit")
	}
	if len(got) != 2 {
		t.Fatalf("events = %d, want 2", len(got))
	}
	if cursor != "chg:2026-11-16 10:01:00|0000000000000011;inc:2026-11-16 10:02:00|0000000000000021" {
		t.Fatalf("cursor = %q", cursor)
	}
}

func TestParseCursorRoundTrip(t *testing.T) {
	chg, inc := parseCursor(formatCursor("11", "21"))
	if chg != "11" || inc != "21" {
		t.Fatalf("parse = %q %q", chg, inc)
	}
	if chg, inc := parseCursor(""); chg != "" || inc != "" {
		t.Fatalf("empty cursor = %q %q", chg, inc)
	}
}
