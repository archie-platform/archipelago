package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/archie-platform/archipelago/sdk/secretengine"
)

func TestTarget(t *testing.T) {
	t.Setenv("VAULT_SECRET_PATH", "")
	for _, tc := range []struct {
		key, path, field string
		ok               bool
	}{
		{"secret/app/token", "secret/app", "token", true},
		{"-address=http://evil/x", "", "", false},
		{"secret/../sys/token", "", "", false},
		{"secret/app/", "", "", false},
		{"token", "", "", false},
	} {
		path, field, err := target(tc.key)
		if (err == nil) != tc.ok || path != tc.path || field != tc.field {
			t.Errorf("target(%q) = %q, %q, %v", tc.key, path, field, err)
		}
	}
}

// A missing secret or field is not found, on either KV version; the CLI this
// replaced reported both as the engine being unavailable.
func TestResolve(t *testing.T) {
	mounts := map[string]string{
		"/v1/sys/internal/ui/mounts/kv2/app":  `{"data":{"path":"kv2/","options":{"version":"2"}}}`,
		"/v1/sys/internal/ui/mounts/kv1/app":  `{"data":{"path":"kv1/","options":null}}`,
		"/v1/sys/internal/ui/mounts/kv2/gone": `{"data":{"path":"kv2/","options":{"version":"2"}}}`,
	}
	secrets := map[string]string{"/v1/kv2/data/app": `{"data":{"data":{"token":"v2"}}}`, "/v1/kv1/app": `{"data":{"token":"v1"}}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := mounts[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		if body, ok := secrets[r.URL.Path]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[]}`))
	}))
	defer srv.Close()
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "t")
	for _, tc := range []struct {
		key, want string
		missing   bool
	}{
		{key: "kv2/app/token", want: "v2"},
		{key: "kv1/app/token", want: "v1"},
		{key: "kv2/app/absent", missing: true},
		{key: "kv2/gone/token", missing: true},
	} {
		got, err := resolve(t.Context(), tc.key)
		if tc.missing != errors.Is(err, secretengine.ErrNotFound) || got != tc.want {
			t.Errorf("resolve(%q) = %q, %v", tc.key, got, err)
		}
	}
}

func TestResolveEnterpriseAuthModes(t *testing.T) {
	t.Run("kubernetes auth caches token, sends namespace, and re-logins on 403", func(t *testing.T) {
		var logins atomic.Int32
		var failFirstRead atomic.Bool
		failFirstRead.Store(false)

		jwtPath := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(jwtPath, []byte("k8s-sa-jwt\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Vault-Namespace") != "prod-ns" {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"errors":["missing namespace"]}`))
				return
			}
			switch r.URL.Path {
			case "/v1/auth/k8s-prod/login":
				var req struct {
					Role string `json:"role"`
					JWT  string `json:"jwt"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Role != "archie-prod" || req.JWT != "k8s-sa-jwt" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				n := logins.Add(1)
				_, _ = w.Write([]byte(`{"auth":{"client_token":"tok-` + string(rune('0'+n)) + `"}}`))
			case "/v1/sys/internal/ui/mounts/kv/db":
				if failFirstRead.Swap(false) {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"errors":["permission denied"]}`))
					return
				}
				if r.Header.Get("X-Vault-Token") == "" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(`{"data":{"path":"kv/","options":{"version":"2"}}}`))
			case "/v1/kv/data/db":
				_, _ = w.Write([]byte(`{"data":{"data":{"pass":"s3cr3t"}}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		t.Setenv("VAULT_ADDR", srv.URL)
		t.Setenv("VAULT_NAMESPACE", "prod-ns")
		t.Setenv("VAULT_K8S_ROLE", "archie-prod")
		t.Setenv("VAULT_K8S_MOUNT", "k8s-prod")
		t.Setenv("VAULT_K8S_TOKEN_FILE", jwtPath)
		t.Setenv("VAULT_TOKEN", "")

		e := &engine{}
		got, err := e.resolve(t.Context(), "kv/db/pass")
		if err != nil || got != "s3cr3t" {
			t.Fatalf("first resolve = (%q, %v), want s3cr3t", got, err)
		}
		if logins.Load() != 1 {
			t.Fatalf("logins = %d, want 1", logins.Load())
		}

		// Second call with valid cached token must not re-login.
		if _, err := e.resolve(t.Context(), "kv/db/pass"); err != nil {
			t.Fatalf("second resolve: %v", err)
		}
		if logins.Load() != 1 {
			t.Fatalf("expected cached token reuse, got %d logins", logins.Load())
		}

		// Simulated 403 token expiry triggers one automatic re-login and succeeds.
		failFirstRead.Store(true)
		if _, err := e.resolve(t.Context(), "kv/db/pass"); err != nil {
			t.Fatalf("retry after 403 failed: %v", err)
		}
		if logins.Load() != 2 {
			t.Fatalf("logins after 403 retry = %d, want 2", logins.Load())
		}
	})

	t.Run("approle auth reads secret_id_file", func(t *testing.T) {
		secretPath := filepath.Join(t.TempDir(), "secret_id")
		if err := os.WriteFile(secretPath, []byte("my-secret-id\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/auth/approle/login":
				var req struct {
					RoleID   string `json:"role_id"`
					SecretID string `json:"secret_id"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.RoleID != "role-1" || req.SecretID != "my-secret-id" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte(`{"auth":{"client_token":"approle-tok"}}`))
			case "/v1/sys/internal/ui/mounts/kv/api":
				if r.Header.Get("X-Vault-Token") != "approle-tok" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				_, _ = w.Write([]byte(`{"data":{"path":"kv/","options":{"version":"1"}}}`))
			case "/v1/kv/api":
				_, _ = w.Write([]byte(`{"data":{"key":"openbao-ok"}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		t.Setenv("VAULT_ADDR", srv.URL)
		t.Setenv("VAULT_ROLE_ID", "role-1")
		t.Setenv("VAULT_SECRET_ID_FILE", secretPath)
		t.Setenv("VAULT_K8S_ROLE", "")
		t.Setenv("VAULT_TOKEN", "")

		e := &engine{}
		got, err := e.resolve(t.Context(), "kv/api/key")
		if err != nil || got != "openbao-ok" {
			t.Fatalf("approle resolve = (%q, %v), want openbao-ok", got, err)
		}
	})

	t.Run("token file and missing auth", func(t *testing.T) {
		tokPath := filepath.Join(t.TempDir(), "vault_token")
		if err := os.WriteFile(tokPath, []byte("file-tok\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Vault-Token") != "file-tok" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			switch r.URL.Path {
			case "/v1/sys/internal/ui/mounts/kv/app":
				_, _ = w.Write([]byte(`{"data":{"path":"kv/","options":{"version":"1"}}}`))
			case "/v1/kv/app":
				_, _ = w.Write([]byte(`{"data":{"secret":"from-file"}}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		t.Setenv("VAULT_ADDR", srv.URL)
		t.Setenv("VAULT_TOKEN", "")
		t.Setenv("VAULT_TOKEN_FILE", tokPath)
		t.Setenv("VAULT_K8S_ROLE", "")
		t.Setenv("VAULT_ROLE_ID", "")

		e := &engine{}
		got, err := e.resolve(t.Context(), "kv/app/secret")
		if err != nil || got != "from-file" {
			t.Fatalf("token file resolve = (%q, %v), want from-file", got, err)
		}

		t.Setenv("VAULT_TOKEN_FILE", "")
		if _, err := (&engine{}).resolve(t.Context(), "kv/app/secret"); err == nil {
			t.Fatal("expected error when no auth method is configured")
		}
	})
}
