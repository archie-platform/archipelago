// vault resolves a field of a KV secret over the Vault or OpenBao API on KV
// version 1 or 2 mounts alike. It supports Kubernetes ServiceAccount auth,
// AppRole auth, Vault/OpenBao namespaces, and static tokens, and caches the
// authenticated client across remote gRPC requests with automatic re-login on
// token expiry.
package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	vault "github.com/hashicorp/vault/api"

	"github.com/archie-platform/archipelago/sdk/secretengine"
)

const defaultK8sTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token" //nolint:gosec // standard Kubernetes ServiceAccount token mount path

type authConfig struct {
	addr         string
	namespace    string
	k8sRole      string
	k8sMount     string
	k8sTokenFile string
	roleID       string
	secretID     string
	secretIDFile string
	appRoleMount string
	token        string
	tokenFile    string
}

type engine struct {
	mu      sync.Mutex
	client  *vault.Client
	cfg     authConfig
	dynamic bool
}

var defaultEngine = &engine{}

func resolve(ctx context.Context, key string) (string, error) {
	return defaultEngine.resolve(ctx, key)
}

func (e *engine) resolve(ctx context.Context, key string) (string, error) {
	path, field, err := target(key)
	if err != nil {
		return "", err
	}
	client, dynamic, err := e.ensureClient(ctx)
	if err != nil {
		return "", err
	}
	data, err := read(ctx, client.Logical(), path)
	if err != nil && dynamic && isForbidden(err) {
		e.invalidate(client)
		client, _, err = e.ensureClient(ctx)
		if err != nil {
			return "", err
		}
		data, err = read(ctx, client.Logical(), path)
	}
	if err != nil {
		return "", err
	}
	value, ok := data[field].(string)
	if !ok || value == "" {
		return "", secretengine.ErrNotFound
	}
	return value, nil
}

func isForbidden(err error) bool {
	respErr, ok := errors.AsType[*vault.ResponseError](err)
	return ok && respErr.StatusCode == http.StatusForbidden
}

func loadAuthConfig() (authConfig, error) {
	addr := strings.TrimSpace(os.Getenv("VAULT_ADDR"))
	if addr == "" {
		return authConfig{}, errors.New("VAULT_ADDR must be set")
	}
	token, err := envOrFile("VAULT_TOKEN", "VAULT_TOKEN_FILE")
	if err != nil {
		return authConfig{}, err
	}
	secretID, err := envOrFile("VAULT_SECRET_ID", "VAULT_SECRET_ID_FILE")
	if err != nil {
		return authConfig{}, err
	}
	cfg := authConfig{
		addr:         addr,
		namespace:    strings.TrimSpace(os.Getenv("VAULT_NAMESPACE")),
		k8sRole:      strings.TrimSpace(os.Getenv("VAULT_K8S_ROLE")),
		k8sMount:     cmp.Or(strings.Trim(strings.TrimSpace(os.Getenv("VAULT_K8S_MOUNT")), "/"), "kubernetes"),
		k8sTokenFile: cmp.Or(strings.TrimSpace(os.Getenv("VAULT_K8S_TOKEN_FILE")), defaultK8sTokenFile),
		roleID:       strings.TrimSpace(os.Getenv("VAULT_ROLE_ID")),
		secretID:     secretID,
		secretIDFile: strings.TrimSpace(os.Getenv("VAULT_SECRET_ID_FILE")),
		appRoleMount: cmp.Or(strings.Trim(strings.TrimSpace(os.Getenv("VAULT_APPROLE_MOUNT")), "/"), "approle"),
		token:        token,
		tokenFile:    strings.TrimSpace(os.Getenv("VAULT_TOKEN_FILE")),
	}
	return cfg, nil
}

func (e *engine) ensureClient(ctx context.Context) (*vault.Client, bool, error) {
	cfg, err := loadAuthConfig()
	if err != nil {
		return nil, false, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if e.client != nil && e.client.Token() != "" && e.cfg == cfg {
		return e.client, e.dynamic, nil
	}

	vcfg := vault.DefaultConfig()
	if vcfg.Error != nil {
		return nil, false, fmt.Errorf("vault config: %w", vcfg.Error)
	}
	vcfg.Address = cfg.addr
	client, err := vault.NewClient(vcfg)
	if err != nil {
		return nil, false, fmt.Errorf("vault client: %w", err)
	}
	if cfg.namespace != "" {
		client.SetNamespace(cfg.namespace)
	}

	dynamic, err := authenticate(ctx, client, cfg)
	if err != nil {
		return nil, false, err
	}
	e.client = client
	e.cfg = cfg
	e.dynamic = dynamic
	return client, dynamic, nil
}

func (e *engine) invalidate(failed *vault.Client) {
	e.mu.Lock()
	if e.client == failed {
		e.client = nil
	}
	e.mu.Unlock()
}

func authenticate(ctx context.Context, client *vault.Client, cfg authConfig) (dynamic bool, err error) {
	switch {
	case cfg.k8sRole != "":
		jwtBytes, err := os.ReadFile(filepath.Clean(cfg.k8sTokenFile)) //nolint:gosec // operator-configured ServiceAccount JWT path
		if err != nil {
			return false, fmt.Errorf("read kubernetes JWT %s: %w", cfg.k8sTokenFile, err)
		}
		jwt := strings.TrimSpace(string(jwtBytes))
		if jwt == "" {
			return false, fmt.Errorf("kubernetes JWT %s is empty", cfg.k8sTokenFile)
		}
		secret, err := client.Logical().WriteWithContext(ctx, "auth/"+cfg.k8sMount+"/login", map[string]any{
			"role": cfg.k8sRole,
			"jwt":  jwt,
		})
		if err != nil {
			return false, fmt.Errorf("vault kubernetes login: %w", err)
		}
		if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
			return false, errors.New("vault kubernetes login returned no client token")
		}
		client.SetToken(secret.Auth.ClientToken)
		return true, nil

	case cfg.roleID != "":
		if cfg.secretID == "" {
			return false, errors.New("VAULT_SECRET_ID or VAULT_SECRET_ID_FILE must be set with VAULT_ROLE_ID")
		}
		secret, err := client.Logical().WriteWithContext(ctx, "auth/"+cfg.appRoleMount+"/login", map[string]any{
			"role_id":   cfg.roleID,
			"secret_id": cfg.secretID,
		})
		if err != nil {
			return false, fmt.Errorf("vault approle login: %w", err)
		}
		if secret == nil || secret.Auth == nil || secret.Auth.ClientToken == "" {
			return false, errors.New("vault approle login returned no client token")
		}
		client.SetToken(secret.Auth.ClientToken)
		return true, nil

	case cfg.token != "":
		client.SetToken(cfg.token)
		return false, nil

	default:
		return false, errors.New("set VAULT_K8S_ROLE, VAULT_ROLE_ID, or VAULT_TOKEN[_FILE]")
	}
}

func envOrFile(envKey, fileKey string) (string, error) {
	val := strings.TrimSpace(os.Getenv(envKey))
	filePath := strings.TrimSpace(os.Getenv(fileKey))
	if val != "" && filePath != "" {
		return "", fmt.Errorf("set either %s or %s, not both", envKey, fileKey)
	}
	if filePath != "" {
		raw, err := os.ReadFile(filepath.Clean(filePath)) //nolint:gosec // operator-configured *_FILE secret path
		if err != nil {
			return "", fmt.Errorf("read %s (%s): %w", fileKey, filePath, err)
		}
		return strings.TrimSpace(string(raw)), nil
	}
	return val, nil
}

// read returns a KV secret's fields, finding the mount and its KV version the
// way the vault CLI does. A secret that does not exist is ErrNotFound.
func read(ctx context.Context, logical *vault.Logical, path string) (map[string]any, error) {
	mount, version, err := kvMount(ctx, logical, path)
	if err != nil {
		return nil, err
	}
	readPath := path
	if version == "2" {
		readPath = mount + "data/" + strings.TrimPrefix(path, mount)
	}
	secret, err := logical.ReadWithContext(ctx, readPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if secret == nil || secret.Data == nil {
		return nil, secretengine.ErrNotFound
	}
	if version != "2" {
		return secret.Data, nil
	}
	data, _ := secret.Data["data"].(map[string]any)
	if data == nil {
		return nil, secretengine.ErrNotFound // deleted or destroyed version
	}
	return data, nil
}

// kvMount returns the mount path (with its trailing slash) holding path and
// its KV version, "1" or "2".
func kvMount(ctx context.Context, logical *vault.Logical, path string) (string, string, error) {
	secret, err := logical.ReadWithContext(ctx, "sys/internal/ui/mounts/"+path)
	if err != nil {
		return "", "", fmt.Errorf("find the mount for %s: %w", path, err)
	}
	if secret == nil || secret.Data == nil {
		return "", "", fmt.Errorf("find the mount for %s: no mount holds it", path)
	}
	mount, _ := secret.Data["path"].(string)
	version := "1"
	if options, ok := secret.Data["options"].(map[string]any); ok {
		if v, ok := options["version"].(string); ok && v != "" {
			version = v
		}
	}
	return mount, version, nil
}

// target splits key into a secret path and field. A path with a leading "-"
// or a ".." segment is refused: neither names a KV secret.
func target(key string) (path, field string, err error) {
	path, field = os.Getenv("VAULT_SECRET_PATH"), key
	if i := strings.LastIndex(key, "/"); i >= 0 {
		path, field = key[:i], key[i+1:]
	}
	if path == "" || field == "" || strings.HasPrefix(path, "-") || strings.Contains("/"+path+"/", "/../") {
		return "", "", fmt.Errorf("key %q is not a valid path/field (a key with no path needs VAULT_SECRET_PATH)", key)
	}
	return path, field, nil
}

func main() { secretengine.ServeFunc(resolve) }
