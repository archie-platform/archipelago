package main

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/archie-platform/archipelago/sdk/connector"
	connectorv1 "github.com/archie-platform/archipelago/sdk/connector/v1"
)

// change.go is the change-request area: raising and withdrawing change
// requests as deliveries, and the change.approved and change.rejected events
// an approver's decision on the instance becomes.

const (
	changeTable            = "change_request"
	changeRequestDelivery  = "change_request"
	changeWithdrawDelivery = "change_request_withdraw"
	changeApproved         = "change.approved"
	changeRejected         = "change.rejected"

	// canceledState is the change_request state for Canceled.
	canceledState = "7"
)

var changeRequestInputSchema = []byte(`{"type":"object","additionalProperties":false,"required":["short_description","description"],"properties":{` +
	`"short_description":{"type":"string","description":"What the change does."},` +
	`"description":{"type":"string","description":"Findings, verdicts and the exact actions, so the approver sees what they approve."},` +
	`"assignment_group":{"type":"string","description":"Group the change is assigned to, as a display name."}}}`)

var changeWithdrawInputSchema = []byte(`{"type":"object","additionalProperties":false,"required":["reason"],"properties":{` +
	`"key":{"type":"string","description":"The idempotency key of the change_request delivery that raised it."},` +
	`"reason":{"type":"string","description":"Why it is withdrawn, recorded as a work note."}}}`)

var changeEventSchema = []byte(`{"type":"object","required":["number","approval","state"],"properties":{` +
	`"number":{"type":"string"},"approval":{"type":"string"},"state":{"type":"string"},"short_description":{"type":"string"}}}`)

func changeDeliveries() []*connectorv1.DeliveryType {
	return []*connectorv1.DeliveryType{
		{
			Name:        changeRequestDelivery,
			Description: "Raise a change request carrying findings, verdicts and the exact actions.",
			InputSchema: changeRequestInputSchema,
		},
		{
			Name:        changeWithdrawDelivery,
			Description: "Withdraw a raised change request, with a work note saying why.",
			InputSchema: changeWithdrawInputSchema,
		},
	}
}

func changeEvents() []*connectorv1.EventType {
	return []*connectorv1.EventType{
		{Name: changeApproved, Description: "A change request was approved on the instance.", Schema: changeEventSchema},
		{Name: changeRejected, Description: "A change request was rejected on the instance.", Schema: changeEventSchema},
	}
}

type changeRequestInput struct {
	ShortDescription string `json:"short_description"`
	Description      string `json:"description"`
	AssignmentGroup  string `json:"assignment_group"`
}

type changeWithdrawInput struct {
	Key    string `json:"key"`
	Reason string `json:"reason"`
}

// deliverChangeRequest raises one change request. The idempotency key is the
// correlation id, so a retried delivery finds the change it already raised
// instead of opening a second one. Returns the change number.
func (s *servicenow) deliverChangeRequest(ctx context.Context, raw jsontext.Value, key string) (string, error) {
	if err := requireKey(key); err != nil {
		return "", err
	}
	var in changeRequestInput
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
		return "", fmt.Errorf("change_request: %w", err)
	}
	if in.ShortDescription == "" || in.Description == "" {
		return "", fmt.Errorf("change_request: short_description and description are required")
	}
	existing, err := s.client.one(ctx, changeTable, url.Values{
		"sysparm_query":  {"correlation_id=" + key},
		"sysparm_fields": {"sys_id,number"},
	})
	if err != nil {
		return "", err
	}
	if existing != nil {
		return str(existing["number"]), nil
	}
	body := map[string]any{
		"correlation_id":    key,
		"short_description": in.ShortDescription,
		"description":       in.Description,
	}
	if in.AssignmentGroup != "" {
		body["assignment_group"] = in.AssignmentGroup
	}
	created, err := s.client.create(ctx, changeTable, body)
	if err != nil {
		return "", err
	}
	return str(created["number"]), nil
}

// deliverChangeWithdraw cancels the change the key raised and records the
// reason as a work note. Withdrawing a change that was never raised is an
// error, since the run that raised it is the only one that may withdraw it.
func (s *servicenow) deliverChangeWithdraw(ctx context.Context, raw jsontext.Value, key string) (string, error) {
	if err := requireKey(key); err != nil {
		return "", err
	}
	var in changeWithdrawInput
	if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
		return "", fmt.Errorf("change_request_withdraw: %w", err)
	}
	withdrawKey := in.Key
	if withdrawKey == "" {
		withdrawKey = key
	}
	row, err := s.client.one(ctx, changeTable, url.Values{
		"sysparm_query":  {"correlation_id=" + withdrawKey},
		"sysparm_fields": {"sys_id,number"},
	})
	if err != nil {
		return "", err
	}
	if row == nil {
		return "", fmt.Errorf("change_request_withdraw: no change raised with key %q", withdrawKey)
	}
	updated, err := s.client.update(ctx, changeTable, str(row["sys_id"]), map[string]any{
		"state":      canceledState,
		"work_notes": "Withdrawn by Archie: " + orDefault(in.Reason, "the approval expired"),
	})
	if err != nil {
		return "", err
	}
	return str(updated["number"]), nil
}

// pollChanges reads change requests updated at or after the cursor and turns an
// approval or rejection into an event. The cursor is "<sys_updated_on>|<sys_id>",
// because an approver's decision updates the row without changing its sys_id.
// Rows at the cursor's second are filtered client-side, so nothing is missed.
func (s *servicenow) pollChanges(ctx context.Context, cursor string) ([]connector.Event, string, error) {
	ts, id := splitCursor(cursor)
	// The upper bound keeps future-dated sample rows from pushing the cursor
	// past the present, which would hide later in-place updates.
	now := time.Now().UTC().Format("2006-01-02 15:04:05")
	q := url.Values{
		"sysparm_query":         {"sys_updated_on>=" + ts + "^sys_updated_on<=" + now + "^ORDERBYsys_updated_on^ORDERBYsys_id"},
		"sysparm_fields":        {"sys_id,number,approval,state,short_description,sys_updated_on"},
		"sysparm_display_value": {"true"},
	}
	rows, err := s.client.rows(ctx, changeTable, q)
	if err != nil {
		return nil, cursor, err
	}
	var events []connector.Event
	for _, row := range rows {
		rts, rid := str(row["sys_updated_on"]), str(row["sys_id"])
		if !afterCursor(rts, rid, ts, id) {
			continue
		}
		approval := display(row["approval"])
		if strings.EqualFold(approval, "approved") || strings.EqualFold(approval, "rejected") {
			fields, err := json.Marshal(map[string]any{
				"number":            str(row["number"]),
				"approval":          approval,
				"state":             str(row["state"]),
				"short_description": str(row["short_description"]),
			})
			if err != nil {
				return nil, cursor, err
			}
			eventType := changeApproved
			if strings.EqualFold(approval, "rejected") {
				eventType = changeRejected
			}
			events = append(events, connector.Event{
				Type:          eventType,
				SourceEventID: rid,
				Fields:        fields,
				LinkKey:       str(row["number"]),
				OccurredAt:    parseTime(rts),
			})
		}
		ts, id = rts, rid
		cursor = formatTableCursor(ts, id)
	}
	return events, cursor, nil
}
