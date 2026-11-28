package main

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"time"

	"github.com/archie-platform/archipelago/sdk/connector"
	connectorv1 "github.com/archie-platform/archipelago/sdk/connector/v1"
)

// calendar.go is the change-calendar area: the blackouts lookup the Timing
// guard reads to hold changing actions during a freeze.

const (
	// spanTable holds the schedule spans; a span of a blackout schedule is one
	// blackout window. Dot-walking schedule.type keeps this one query.
	spanTable       = "cmn_schedule_span"
	blackoutsLookup = "blackouts"
)

var blackoutsInputSchema = []byte(`{"type":"object","additionalProperties":false,"properties":{` +
	`"at":{"type":"string","description":"RFC 3339 time to check, for example 2026-11-16T12:00:00Z. Empty means now."}}}`)

func calendarLookups() []*connectorv1.LookupType {
	return []*connectorv1.LookupType{{
		Name:        blackoutsLookup,
		Description: "Active change-calendar blackouts, which the Timing guard reads as a freeze.",
		InputSchema: blackoutsInputSchema,
		Effect:      connector.NoPrivilegedEffects(),
	}}
}

type blackoutsInput struct {
	At string `json:"at"`
}

type blackout struct {
	Name     string `json:"name"`
	Schedule string `json:"schedule"`
	Start    string `json:"start"`
	End      string `json:"end"`
}

// lookupBlackouts lists the blackouts in force at the given time, or now when
// none is given. A blackout in force means the Timing guard holds every
// changing action at propose and wait.
func (s *servicenow) lookupBlackouts(ctx context.Context, raw jsontext.Value) (jsontext.Value, bool, error) {
	var in blackoutsInput
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
		return nil, false, fmt.Errorf("blackouts: %w", err)
	}
	at := time.Now().UTC()
	if in.At != "" {
		parsed, err := time.Parse(time.RFC3339, in.At)
		if err != nil {
			return nil, false, fmt.Errorf("blackouts: at %q isn't RFC 3339: %w", in.At, err)
		}
		at = parsed.UTC()
	}
	stamp := at.Format("2006-01-02 15:04:05")
	q := url.Values{
		"sysparm_query":         {"schedule.type=blackout^start<=" + stamp + "^end>=" + stamp},
		"sysparm_fields":        {"name,start,end,schedule"},
		"sysparm_display_value": {"true"},
	}
	rows, err := s.client.rows(ctx, spanTable, q)
	if err != nil {
		return nil, false, err
	}
	out := []blackout{}
	for _, row := range rows {
		out = append(out, blackout{
			Name:     str(row["name"]),
			Schedule: display(row["schedule"]),
			Start:    str(row["start"]),
			End:      str(row["end"]),
		})
	}
	res, err := marshalFields(map[string]any{"blackouts": out})
	if err != nil {
		return nil, false, err
	}
	return res, true, nil
}
