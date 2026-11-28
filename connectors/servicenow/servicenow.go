package main

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/archie-platform/archipelago/sdk/connector"
)

// servicenow is the connector: one Table API client shared by every area,
// plus the poll interval the listener waits between reads.
type servicenow struct {
	client *client
	poll   time.Duration
}

func newServiceNow(cfg connector.Config) (*servicenow, error) {
	base := cfg.Settings["instance_url"]
	if base == "" {
		return nil, errors.New("the instance_url setting is required")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("instance_url %q must be an http or https URL", base)
	}
	token := cfg.Secrets["api.token"]
	username, password := cfg.Secrets["api.username"], cfg.Secrets["api.password"]
	basic := username != "" || password != ""
	var auth string
	switch {
	case token != "" && basic:
		return nil, errors.New("the api credential slot takes a basic username and password or a bearer token, not both")
	case token != "":
		auth = "Bearer " + token
	case basic && (username == "" || password == ""):
		return nil, errors.New("the api credential slot needs both a username and a password for basic auth")
	case !basic:
		return nil, errors.New("the api credential slot needs a basic username and password or a bearer token")
	default:
		auth = basicAuth(username, password)
	}
	poll := 30 * time.Second
	if s := cfg.Settings["poll_interval_seconds"]; s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("poll_interval_seconds %q must be a positive number", s)
		}
		poll = time.Duration(n) * time.Second
	}
	return &servicenow{client: newClient(base, auth), poll: poll}, nil
}

// Describe declares everything the connector does, gathered from each area so
// a reader sees one list here and the detail in the area's file.
func (s *servicenow) Describe() connector.Description {
	return connector.Description{
		Deliveries: slices.Concat(incidentDeliveries(), changeDeliveries()),
		Events:     slices.Concat(changeEvents(), incidentEvents()),
		Lookups:    slices.Concat(cmdbLookups(), calendarLookups()),
	}
}

// Deliver runs one delivery by name. The host retries a failed delivery with
// the same idempotency key, so every delivery here honours the key.
func (s *servicenow) Deliver(ctx context.Context, delivery string, input jsontext.Value, idempotencyKey string) (string, error) {
	switch delivery {
	case incidentDelivery:
		return s.deliverIncident(ctx, input, idempotencyKey)
	case changeRequestDelivery:
		return s.deliverChangeRequest(ctx, input, idempotencyKey)
	case changeWithdrawDelivery:
		return s.deliverChangeWithdraw(ctx, input, idempotencyKey)
	default:
		return "", fmt.Errorf("no delivery named %q", delivery)
	}
}

// Lookup answers one read-only lookup by name. found=false means the CMDB or
// calendar had nothing for the target.
func (s *servicenow) Lookup(ctx context.Context, name string, input jsontext.Value) (jsontext.Value, bool, error) {
	switch name {
	case ownerLookup:
		return s.lookupOwner(ctx, input)
	case environmentLookup:
		return s.lookupCIField(ctx, input, "environment", "u_environment")
	case dataClassLookup:
		return s.lookupCIField(ctx, input, "data_class", "u_data_class")
	case blackoutsLookup:
		return s.lookupBlackouts(ctx, input)
	default:
		return nil, false, fmt.Errorf("no lookup named %q", name)
	}
}

// marshalFields packs a lookup's output as the event-style JSON value the
// contract expects.
func marshalFields(v any) (jsontext.Value, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsontext.Value(b), nil
}

// requireKey returns the idempotency key or an error, since every changing
// delivery must be resumable.
func requireKey(key string) error {
	if key == "" {
		return errors.New("an idempotency key is required")
	}
	return nil
}
