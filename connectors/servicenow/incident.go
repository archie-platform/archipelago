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

// incident.go is the incident area: the incident delivery (create or update,
// with a note) and the incident.updated event.

const (
	incidentTable    = "incident"
	incidentDelivery = "incident"
	incidentUpdated  = "incident.updated"
)

var incidentInputSchema = []byte(`{"type":"object","additionalProperties":false,"required":["short_description"],"properties":{` +
	`"number":{"type":"string","description":"Incident number to update. Empty creates a new incident."},` +
	`"short_description":{"type":"string"},` +
	`"description":{"type":"string"},` +
	`"state":{"type":"string","description":"Incident state as a number, for example 2 for Active."},` +
	`"note":{"type":"string","description":"Recorded as the incident's customer-visible comment."}}}`)

var incidentEventSchema = []byte(`{"type":"object","required":["number","state"],"properties":{` +
	`"number":{"type":"string"},"state":{"type":"string"},"short_description":{"type":"string"}}}`)

func incidentDeliveries() []*connectorv1.DeliveryType {
	return []*connectorv1.DeliveryType{{
		Name:        incidentDelivery,
		Description: "Create an incident, or update the named one, optionally recording a note.",
		InputSchema: incidentInputSchema,
	}}
}

func incidentEvents() []*connectorv1.EventType {
	return []*connectorv1.EventType{{
		Name:        incidentUpdated,
		Description: "An incident was created or updated on the instance.",
		Schema:      incidentEventSchema,
	}}
}

type incidentInput struct {
	Number           string `json:"number"`
	ShortDescription string `json:"short_description"`
	Description      string `json:"description"`
	State            string `json:"state"`
	Note             string `json:"note"`
}

// deliverIncident creates or updates one incident. A create carries the
// idempotency key as the correlation id, so a retried delivery finds the
// incident it already raised instead of opening a second one. An update
// sets its fields, which a retry overwrites rather than repeats.
func (s *servicenow) deliverIncident(ctx context.Context, raw jsontext.Value, key string) (string, error) {
	if err := requireKey(key); err != nil {
		return "", err
	}
	var in incidentInput
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
		return "", fmt.Errorf("incident: %w", err)
	}
	if in.ShortDescription == "" {
		return "", fmt.Errorf("incident: short_description is required")
	}
	if in.Number != "" {
		row, err := s.client.one(ctx, incidentTable, url.Values{
			"sysparm_query":  {"number=" + in.Number},
			"sysparm_fields": {"sys_id,number"},
		})
		if err != nil {
			return "", err
		}
		if row == nil {
			return "", fmt.Errorf("incident: no incident %q", in.Number)
		}
		body := map[string]any{"correlation_id": key}
		if in.ShortDescription != "" {
			body["short_description"] = in.ShortDescription
		}
		if in.Description != "" {
			body["description"] = in.Description
		}
		if in.State != "" {
			body["state"] = in.State
		}
		if in.Note != "" {
			body["comments"] = in.Note
		}
		updated, err := s.client.update(ctx, incidentTable, str(row["sys_id"]), body)
		if err != nil {
			return "", err
		}
		return str(updated["number"]), nil
	}
	existing, err := s.client.one(ctx, incidentTable, url.Values{
		"sysparm_query":  {"correlation_id=" + key},
		"sysparm_fields": {"sys_id,number"},
	})
	if err != nil {
		return "", err
	}
	if existing != nil {
		return str(existing["number"]), nil
	}
	created, err := s.client.create(ctx, incidentTable, map[string]any{
		"correlation_id":    key,
		"short_description": in.ShortDescription,
		"description":       in.Description,
		"state":             orDefault(in.State, "1"),
		"comments":          in.Note,
	})
	if err != nil {
		return "", err
	}
	return str(created["number"]), nil
}

// pollIncidents reads incidents updated at or after the cursor and turns each
// into an incident.updated event. The cursor works like pollChanges'.
func (s *servicenow) pollIncidents(ctx context.Context, cursor string) ([]connector.Event, string, error) {
	ts, id := splitCursor(cursor)
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	q := url.Values{
		"sysparm_query":  {"sys_updated_on>=" + ts + "^sys_updated_on<=" + now + "^ORDERBYsys_updated_on^ORDERBYsys_id"},
		"sysparm_fields": {"sys_id,number,state,short_description,sys_updated_on"},
	}
	rows, err := s.client.rows(ctx, incidentTable, q)
	if err != nil {
		return nil, cursor, err
	}
	var events []connector.Event
	for _, row := range rows {
		rts, rid := str(row["sys_updated_on"]), str(row["sys_id"])
		if !afterCursor(rts, rid, ts, id) {
			continue
		}
		fields, err := json.Marshal(map[string]any{
			"number":            str(row["number"]),
			"state":             str(row["state"]),
			"short_description": str(row["short_description"]),
		})
		if err != nil {
			return nil, cursor, err
		}
		events = append(events, connector.Event{
			Type:          incidentUpdated,
			SourceEventID: rid,
			Fields:        fields,
			LinkKey:       str(row["number"]),
			OccurredAt:    parseTime(rts),
		})
		ts, id = rts, rid
		cursor = formatTableCursor(ts, id)
	}
	return events, cursor, nil
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// display reads a field read with sysparm_display_value=true: a reference comes
// back as {"display_value": ..., "link": ...}, a plain field as a string.
func display(v any) string {
	if m, ok := v.(map[string]any); ok {
		return str(m["display_value"])
	}
	return str(v)
}

func parseTime(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
