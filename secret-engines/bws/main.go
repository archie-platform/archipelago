// bws serves Bitwarden Secrets Manager as an archie-core secret engine. It
// wraps the bws CLI, which must be installed on the host, and reads
// BWS_ACCESS_TOKEN from the environment archie-core passes it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/archie-platform/archipelago/sdk/secretengine"
	secretenginev1 "github.com/archie-platform/archipelago/sdk/secretengine/v1"
)

const (
	listTimeout = 30 * time.Second
	// cacheTTL bounds how long a rotated secret keeps its old value.
	cacheTTL = 5 * time.Minute
	// missRefresh bounds how often a key the cache lacks re-reads the list, so
	// a secret added a moment ago resolves without hammering the API.
	missRefresh = 30 * time.Second
)

type engine struct {
	secretenginev1.UnimplementedSecretEngineServiceServer
	list func(context.Context) (map[string]string, error)

	mu      sync.Mutex
	secrets map[string]string
	fetched time.Time
}

func (*engine) Configure(context.Context, *secretenginev1.ConfigureRequest) (*secretenginev1.ConfigureResponse, error) {
	return &secretenginev1.ConfigureResponse{}, nil
}

// Resolve serves a key from the cached list, re-reading the list when it is
// stale or lacks the key. A failed read is never cached: the next call tries
// again, and a stale value it already holds is served meanwhile.
func (e *engine) Resolve(ctx context.Context, r *secretenginev1.ResolveRequest) (*secretenginev1.ResolveResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	key := r.GetKey()
	value, ok := e.secrets[key]
	age := time.Since(e.fetched)
	if e.secrets == nil || age > cacheTTL || (!ok && age > missRefresh) {
		secrets, err := e.list(ctx)
		switch {
		case err == nil:
			e.secrets, e.fetched = secrets, time.Now()
			value, ok = secrets[key]
		case !ok:
			return nil, status.Error(codes.Unavailable, err.Error())
		}
	}
	if !ok {
		return nil, status.Errorf(codes.NotFound, "bws secret %q not found", key)
	}
	return &secretenginev1.ResolveResponse{Value: value}, nil
}

// runner runs the bws CLI and returns its stdout and stderr.
type runner func(context.Context) (stdout, stderr []byte, err error)

func list(ctx context.Context) (map[string]string, error) { return listWith(ctx, runBws) }

func runBws(ctx context.Context) ([]byte, []byte, error) {
	command, err := find()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, command, "secret", "list", "--output", "json")
	cmd.Env = os.Environ()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

func listWith(ctx context.Context, run runner) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	raw, stderr, err := run(ctx)
	if err != nil {
		if reason := bytes.TrimSpace(stderr); len(reason) > 0 {
			return nil, fmt.Errorf("list bws secrets: %w: %.300s", err, reason)
		}
		return nil, fmt.Errorf("list bws secrets: %w", err)
	}
	var records []struct{ Key, Value string }
	if err := json.Unmarshal(raw, &records); err != nil {
		return nil, fmt.Errorf("decode bws secrets: %w", err)
	}
	secrets := make(map[string]string, len(records))
	for _, record := range records {
		if record.Key != "" && record.Value != "" {
			secrets[record.Key] = record.Value
		}
	}
	return secrets, nil
}

func find() (string, error) {
	if command, err := exec.LookPath("bws"); err == nil {
		return command, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		command := filepath.Join(home, ".local", "bin", "bws")
		if info, statErr := os.Stat(command); statErr == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return command, nil
		}
	}
	return "", errors.New("bws executable not found")
}

func main() { secretengine.Serve(&engine{list: list}) }
