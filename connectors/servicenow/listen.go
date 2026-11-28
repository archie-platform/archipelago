package main

import (
	"context"
	"strings"
	"time"

	"github.com/archie-platform/archipelago/sdk/connector"
)

// listen.go is the event source: a poll over the change and incident tables.
// The cursor holds both tables' last seen "sys_updated_on|sys_id", as
// "chg:<ts>|<id>;inc:<ts>|<id>", so a resumed listener picks up where the last
// batch ended and an in-place update (an approval) is not missed.

// Listen polls until ctx ends. Events are emitted in batches, and the cursor
// only advances once a batch is stored, so a failed store replays the batch.
func (s *servicenow) Listen(ctx context.Context, cursor string, emit func(events []connector.Event, cursor string) error) error {
	chg, inc := parseCursor(cursor)
	for ctx.Err() == nil {
		events, nextChg, err := s.pollChanges(ctx, chg)
		if err != nil {
			return err
		}
		more, nextInc, err := s.pollIncidents(ctx, inc)
		if err != nil {
			return err
		}
		events = append(events, more...)
		if len(events) > 0 {
			if err := emit(events, formatCursor(nextChg, nextInc)); err != nil {
				return err
			}
			chg, inc = nextChg, nextInc
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s.poll):
		}
	}
	return ctx.Err()
}

func parseCursor(cursor string) (chg, inc string) {
	for part := range strings.SplitSeq(cursor, ";") {
		if v, ok := strings.CutPrefix(part, "chg:"); ok {
			chg = v
		}
		if v, ok := strings.CutPrefix(part, "inc:"); ok {
			inc = v
		}
	}
	return chg, inc
}

func formatCursor(chg, inc string) string {
	return "chg:" + chg + ";inc:" + inc
}

// splitCursor splits one table's "<sys_updated_on>|<sys_id>" cursor.
func splitCursor(cursor string) (ts, id string) {
	ts, id, _ = strings.Cut(cursor, "|")
	return ts, id
}

func formatTableCursor(ts, id string) string {
	return ts + "|" + id
}

// afterCursor reports whether a row is newer than the cursor, comparing
// sys_updated_on first and sys_id to break same-second ties.
func afterCursor(rts, rid, ts, id string) bool {
	if rts != ts {
		return rts > ts
	}
	return rid > id
}
