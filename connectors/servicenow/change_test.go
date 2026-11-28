package main

import (
	"context"
	"testing"
)

func TestDeliverChangeRequestRaisesThenFindsOnRetry(t *testing.T) {
	s, fake := newTestConnector(t)
	ctx := context.Background()
	in := raw(map[string]any{
		"short_description": "delete runner directories older than 24h on lab-1",
		"description":       "verdicts: impact ok, timing ok. actions: semaphore cleanup template on lab-1",
	})
	first, err := s.Deliver(ctx, changeRequestDelivery, in, "run-42")
	if err != nil {
		t.Fatalf("deliver: %v", err)
	}
	second, err := s.Deliver(ctx, changeRequestDelivery, in, "run-42")
	if err != nil {
		t.Fatalf("retry: %v", err)
	}
	if first != second {
		t.Fatalf("retry returned %q, want %q", second, first)
	}
	if n := len(fake.tables[changeTable]); n != 1 {
		t.Fatalf("changes = %d, want 1", n)
	}
	if fake.tables[changeTable][0]["correlation_id"] != "run-42" {
		t.Fatalf("correlation_id = %v", fake.tables[changeTable][0]["correlation_id"])
	}
}

func TestDeliverChangeWithdrawCancelsRaisedChange(t *testing.T) {
	s, fake := newTestConnector(t)
	ctx := context.Background()
	in := raw(map[string]any{
		"short_description": "snapshot then delete the container cache",
		"description":       "unknown impact on the container, change-request rule applies",
	})
	number, err := s.Deliver(ctx, changeRequestDelivery, in, "run-7")
	if err != nil {
		t.Fatalf("raise: %v", err)
	}
	got, err := s.Deliver(ctx, changeWithdrawDelivery, raw(map[string]any{"reason": "the approval expired"}), "run-7")
	if err != nil {
		t.Fatalf("withdraw: %v", err)
	}
	if got != number {
		t.Fatalf("withdraw returned %q, want %q", got, number)
	}
	row := fake.tables[changeTable][0]
	if row["state"] != canceledState {
		t.Fatalf("state = %v, want %q", row["state"], canceledState)
	}
}

func TestDeliverChangeWithdrawUnknownKeyFails(t *testing.T) {
	s, _ := newTestConnector(t)
	_, err := s.Deliver(context.Background(), changeWithdrawDelivery, raw(map[string]any{"reason": "expired"}), "nope")
	if err == nil {
		t.Fatal("expected an error withdrawing a change that was never raised")
	}
}

func TestPollChangesEmitsApprovalEvents(t *testing.T) {
	s, fake := newTestConnector(t)
	fake.tables[changeTable] = []map[string]any{
		{"sys_id": "0000000000000010", "number": "CHG0000010", "approval": "Not Yet Requested", "state": "-5", "sys_updated_on": "2026-11-16 10:00:00"},
		{"sys_id": "0000000000000011", "number": "CHG0000011", "approval": "Approved", "state": "-3", "sys_updated_on": "2026-11-16 10:01:00"},
		{"sys_id": "0000000000000012", "number": "CHG0000012", "approval": "Rejected", "state": "7", "sys_updated_on": "2026-11-16 10:02:00"},
	}
	events, cursor, err := s.pollChanges(context.Background(), "")
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2 (the unanswered change emits nothing)", len(events))
	}
	if events[0].Type != changeApproved || events[0].LinkKey != "CHG0000011" {
		t.Fatalf("events[0] = %+v", events[0])
	}
	if events[1].Type != changeRejected || events[1].LinkKey != "CHG0000012" {
		t.Fatalf("events[1] = %+v", events[1])
	}
	if cursor != "2026-11-16 10:02:00|0000000000000012" {
		t.Fatalf("cursor = %q", cursor)
	}
}

// An approver's decision updates the change in place, so its sys_id does not
// move. The cursor is sys_updated_on, and a re-poll must still emit the event.
func TestPollChangesCatchesInPlaceApproval(t *testing.T) {
	s, fake := newTestConnector(t)
	fake.tables[changeTable] = []map[string]any{
		{"sys_id": "0000000000000011", "number": "CHG0000011", "approval": "Not Yet Requested", "state": "-5", "sys_updated_on": "2026-11-16 10:00:00"},
	}
	ctx := context.Background()
	if _, cursor, err := s.pollChanges(ctx, ""); err != nil {
		t.Fatalf("first poll: %v", err)
	} else if cursor != "2026-11-16 10:00:00|0000000000000011" {
		t.Fatalf("cursor after first poll = %q", cursor)
	}
	fake.tables[changeTable][0]["approval"] = "Approved"
	fake.tables[changeTable][0]["sys_updated_on"] = "2026-11-16 10:05:00"
	events, cursor, err := s.pollChanges(ctx, "2026-11-16 10:00:00|0000000000000011")
	if err != nil {
		t.Fatalf("second poll: %v", err)
	}
	if len(events) != 1 || events[0].Type != changeApproved || events[0].LinkKey != "CHG0000011" {
		t.Fatalf("events = %+v, want one change.approved for CHG0000011", events)
	}
	if cursor != "2026-11-16 10:05:00|0000000000000011" {
		t.Fatalf("cursor = %q", cursor)
	}
}
