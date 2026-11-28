// Package remote lets Archipelago extensions run as standalone remote gRPC
// servers over mutual TLS or a sidecar Unix domain socket when configured via
// ARCHIE_EXTENSION_LISTEN, falling back to go-plugin subprocesses otherwise.
package remote

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
)

const shutdownGrace = 5 * time.Second

// Config configures the standalone remote gRPC extension listener.
type Config struct {
	Listen   string
	CAFile   string
	CertFile string
	KeyFile  string
}

// LoadConfigFromEnv reads standalone listener configuration from
// ARCHIE_EXTENSION_LISTEN and ARCHIE_EXTENSION_TLS_{CA,CERT,KEY}.
func LoadConfigFromEnv() Config {
	return Config{
		Listen:   strings.TrimSpace(os.Getenv("ARCHIE_EXTENSION_LISTEN")),
		CAFile:   strings.TrimSpace(os.Getenv("ARCHIE_EXTENSION_TLS_CA")),
		CertFile: strings.TrimSpace(os.Getenv("ARCHIE_EXTENSION_TLS_CERT")),
		KeyFile:  strings.TrimSpace(os.Getenv("ARCHIE_EXTENSION_TLS_KEY")),
	}
}

// Serve checks ARCHIE_EXTENSION_LISTEN. When unset, it returns (false, nil) so
// the caller can start go-plugin over stdio. When set, it serves gRPC over
// TLS 1.3 mTLS (TCP) or a Unix domain socket until SIGINT or SIGTERM, and
// returns (true, err).
func Serve(register func(*grpc.Server)) (bool, error) {
	cfg := LoadConfigFromEnv()
	if cfg.Listen == "" {
		return false, nil
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return true, ListenAndServe(ctx, cfg, register)
}

// ListenAndServe runs the remote gRPC server described by cfg until ctx is
// cancelled or serving fails.
func ListenAndServe(ctx context.Context, cfg Config, register func(*grpc.Server)) error {
	addr := strings.TrimSpace(cfg.Listen)
	if addr == "" {
		return errors.New("listen address is required")
	}

	network, target, cleanup, err := prepareEndpoint(addr)
	if err != nil {
		return err
	}

	opts, err := serverOptions(cfg, network == "unix")
	if err != nil {
		return err
	}

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, network, target)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Listen, err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	if network == "unix" {
		// Allow shared-volume sidecars running under fsGroup or OpenShift GID 0
		// to connect to the socket.
		if err := os.Chmod(target, 0o660); err != nil {
			_ = ln.Close()
			return fmt.Errorf("chmod unix socket %s: %w", target, err)
		}
	}

	srv := grpc.NewServer(opts...)
	hs := health.NewServer()
	hs.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
	grpc_health_v1.RegisterHealthServer(srv, hs)
	if register != nil {
		register(srv)
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	select {
	case err := <-serveErr:
		if err == nil || errors.Is(err, grpc.ErrServerStopped) {
			return nil
		}
		return err
	case <-ctx.Done():
		hs.SetServingStatus("", grpc_health_v1.HealthCheckResponse_NOT_SERVING)
		done := make(chan struct{})
		go func() {
			srv.GracefulStop()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(shutdownGrace):
			srv.Stop()
		}
		<-serveErr
		return nil
	}
}

func prepareEndpoint(addr string) (network, target string, cleanup func(), err error) {
	if after, ok := strings.CutPrefix(addr, "unix://"); ok {
		sock := after
		if !strings.HasPrefix(sock, "/") || filepath.Clean(sock) != sock {
			return "", "", nil, fmt.Errorf("unix socket path %q must be clean and absolute", sock)
		}
		if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", nil, fmt.Errorf("remove stale socket %s: %w", sock, err)
		}
		return "unix", sock, func() { _ = os.Remove(sock) }, nil
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return "", "", nil, fmt.Errorf("listen address %q must be host:port or unix://path: %w", addr, err)
	}
	return "tcp", addr, nil, nil
}

func serverOptions(cfg Config, isUnix bool) ([]grpc.ServerOption, error) {
	hasAnyTLS := cfg.CAFile != "" || cfg.CertFile != "" || cfg.KeyFile != ""
	if !isUnix && (cfg.CAFile == "" || cfg.CertFile == "" || cfg.KeyFile == "") {
		return nil, errors.New("remote TCP listener requires ARCHIE_EXTENSION_TLS_CA, ARCHIE_EXTENSION_TLS_CERT, and ARCHIE_EXTENSION_TLS_KEY")
	}
	if !hasAnyTLS {
		return nil, nil
	}
	if cfg.CAFile == "" || cfg.CertFile == "" || cfg.KeyFile == "" {
		return nil, errors.New("remote mTLS requires ARCHIE_EXTENSION_TLS_CA, ARCHIE_EXTENSION_TLS_CERT, and ARCHIE_EXTENSION_TLS_KEY together")
	}
	tlsCfg, err := loadMutualTLS(cfg.CAFile, cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	return []grpc.ServerOption{grpc.Creds(credentials.NewTLS(tlsCfg))}, nil
}

func loadMutualTLS(caFile, certFile, keyFile string) (*tls.Config, error) {
	caPEM, err := os.ReadFile(filepath.Clean(caFile))
	if err != nil {
		return nil, fmt.Errorf("read client CA %s: %w", caFile, err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, fmt.Errorf("parse client CA %s: no certificates found", caFile)
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load server keypair: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		Certificates: []tls.Certificate{cert},
	}, nil
}
