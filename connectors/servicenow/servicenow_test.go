package main

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/archie-platform/archipelago/sdk/connector"
)

// fakeServiceNow is a minimal Table API: rows per table, addressed by sys_id,
// with just enough sysparm_query to exercise the connector (=, >, STARTSWITH,
// <=, >= and ^-joined clauses, ORDERBY ignored since rows keep insertion
// order).
type fakeServiceNow struct {
	mu     sync.Mutex
	tables map[string][]map[string]any
	nextID int
}

func newFakeServiceNow() *fakeServiceNow {
	return &fakeServiceNow{tables: map[string][]map[string]any{}, nextID: 1}
}

func (f *fakeServiceNow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Basic "+fakeAuth {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/now/table/"), "/")
	table := parts[0]
	rows := f.tables[table]
	switch r.Method {
	case http.MethodGet:
		var matched []map[string]any
		for _, row := range rows {
			if matchesQuery(row, r.URL.Query().Get("sysparm_query")) {
				matched = append(matched, row)
			}
		}
		if limit := r.URL.Query().Get("sysparm_limit"); limit != "" {
			n, _ := strconv.Atoi(limit)
			if len(matched) > n {
				matched = matched[:n]
			}
		}
		_ = json.MarshalWrite(w, map[string]any{"result": matched})
	case http.MethodPost:
		var body map[string]any
		_ = json.UnmarshalRead(r.Body, &body)
		body["sys_id"] = fmt.Sprintf("%016d", f.nextID)
		f.nextID++
		if body["number"] == nil {
			body["number"] = strings.ToUpper(table[:3]) + fmt.Sprintf("%07d", f.nextID)
		}
		f.tables[table] = append(rows, body)
		w.WriteHeader(http.StatusCreated)
		_ = json.MarshalWrite(w, map[string]any{"result": body})
	case http.MethodPatch:
		sysID := parts[1]
		for i, row := range rows {
			if row["sys_id"] == sysID {
				var body map[string]any
				_ = json.UnmarshalRead(r.Body, &body)
				for k, v := range body {
					row[k] = v
				}
				f.tables[table][i] = row
				_ = json.MarshalWrite(w, map[string]any{"result": row})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

const fakeAuth = "ZmFrZTpmYWtl"

// matchesQuery evaluates a sysparm_query: ^OR-joined groups of ^-joined
// clauses, each field=value, field>value, field<=value, field>=value or
// fieldSTARTSWITHvalue. ORDERBY is ignored; rows keep insertion order.
func matchesQuery(row map[string]any, query string) bool {
	if query == "" {
		return true
	}
	for group := range strings.SplitSeq(query, "^OR") {
		if matchesGroup(row, group) {
			return true
		}
	}
	return false
}

func matchesGroup(row map[string]any, group string) bool {
	for clause := range strings.SplitSeq(group, "^") {
		if strings.HasPrefix(clause, "ORDERBY") {
			continue
		}
		op, field, rest := "=", clause, ""
		for _, cand := range []string{"STARTSWITH", "<=", ">=", ">"} {
			if i := strings.Index(clause, cand); i > 0 {
				op, field, rest = cand, clause[:i], clause[i+len(cand):]
				break
			}
		}
		if op == "=" {
			var ok bool
			field, rest, ok = strings.Cut(clause, "=")
			if !ok {
				return false
			}
		}
		v := str(row[field])
		switch op {
		case "=":
			if v != rest {
				return false
			}
		case ">":
			if !(v > rest) {
				return false
			}
		case "<=":
			if !(v <= rest) {
				return false
			}
		case ">=":
			if !(v >= rest) {
				return false
			}
		case "STARTSWITH":
			if !strings.HasPrefix(v, rest) {
				return false
			}
		}
	}
	return true
}

func newTestConnector(t *testing.T) (*servicenow, *fakeServiceNow) {
	t.Helper()
	fake := newFakeServiceNow()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return &servicenow{
		client: &client{base: srv.URL, auth: "Basic " + fakeAuth, http: srv.Client()},
		poll:   time.Millisecond,
	}, fake
}

func raw(v any) jsontext.Value {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return jsontext.Value(b)
}

func TestNewServiceNowConfig(t *testing.T) {
	if _, err := newServiceNow(connector.Config{Settings: map[string]string{}, Secrets: map[string]string{}}); err == nil {
		t.Fatal("expected an error without instance_url")
	}
	base := map[string]string{"instance_url": "https://dev12345.service-now.com/"}
	if _, err := newServiceNow(connector.Config{Settings: base, Secrets: map[string]string{}}); err == nil {
		t.Fatal("expected an error without the api credential")
	}
	if _, err := newServiceNow(connector.Config{Settings: base, Secrets: map[string]string{
		"api.username": "admin", "api.token": "tok",
	}}); err == nil {
		t.Fatal("expected an error when both basic and bearer are set")
	}
	if _, err := newServiceNow(connector.Config{Settings: base, Secrets: map[string]string{
		"api.username": "admin",
	}}); err == nil {
		t.Fatal("expected an error with a username but no password")
	}
	basic, err := newServiceNow(connector.Config{
		Settings: map[string]string{"instance_url": "https://dev12345.service-now.com/", "poll_interval_seconds": "5"},
		Secrets:  map[string]string{"api.username": "admin", "api.password": "secret"},
	})
	if err != nil {
		t.Fatalf("basic: unexpected error: %v", err)
	}
	if basic.client.base != "https://dev12345.service-now.com" {
		t.Fatalf("base = %q", basic.client.base)
	}
	if basic.client.auth != basicAuth("admin", "secret") {
		t.Fatalf("auth = %q, want basic", basic.client.auth)
	}
	if basic.poll != 5*time.Second {
		t.Fatalf("poll = %v", basic.poll)
	}
	bearer, err := newServiceNow(connector.Config{
		Settings: base,
		Secrets:  map[string]string{"api.token": "tok"},
	})
	if err != nil {
		t.Fatalf("bearer: unexpected error: %v", err)
	}
	if bearer.client.auth != "Bearer tok" {
		t.Fatalf("auth = %q, want bearer", bearer.client.auth)
	}
}

func TestDescribeDeclaresEveryArea(t *testing.T) {
	s, _ := newTestConnector(t)
	d := s.Describe()
	if len(d.Deliveries) != 3 {
		t.Fatalf("deliveries = %d, want 3", len(d.Deliveries))
	}
	if len(d.Events) != 3 {
		t.Fatalf("events = %d, want 3", len(d.Events))
	}
	if len(d.Lookups) != 4 {
		t.Fatalf("lookups = %d, want 4", len(d.Lookups))
	}
	if len(d.Actions) != 0 {
		t.Fatalf("actions = %d, want 0: ServiceNow records, it doesn't change targets", len(d.Actions))
	}
}

// TestEveryToolDeclaresItsEffects guards the chat prohibition: chat offers only
// lookups and actions that state whether they change privileges or access
// secrets.
func TestEveryToolDeclaresItsEffects(t *testing.T) {
	s, _ := newTestConnector(t)
	if names := connector.UndeclaredEffects(s.Describe()); len(names) > 0 {
		t.Fatalf("no declared effects for %v", names)
	}
}
