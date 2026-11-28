package remote

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	grpc_health_v1 "google.golang.org/grpc/health/grpc_health_v1"
)

func TestServeUnsetReturnsFalse(t *testing.T) {
	t.Setenv("ARCHIE_EXTENSION_LISTEN", "")
	handled, err := Serve(nil)
	if handled || err != nil {
		t.Fatalf("Serve() = (%v, %v), want (false, nil)", handled, err)
	}
}

func TestListenAndServeRefusesPlaintextTCP(t *testing.T) {
	err := ListenAndServe(t.Context(), Config{Listen: "127.0.0.1:0"}, nil)
	if err == nil {
		t.Fatal("expected error when starting TCP listener without mTLS credentials")
	}
}

func TestListenAndServeMutualTLSAndUnix(t *testing.T) {
	dir := t.TempDir()
	caFile, srvCertFile, srvKeyFile, cliCertFile, cliKeyFile := writeTestPKI(t, dir)

	t.Run("mTLS TCP accepts trusted client and rejects untrusted client", func(t *testing.T) {
		port := freeTCPPort(t)
		addr := "127.0.0.1:" + port
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			errCh <- ListenAndServe(ctx, Config{
				Listen:   addr,
				CAFile:   caFile,
				CertFile: srvCertFile,
				KeyFile:  srvKeyFile,
			}, nil)
		}()

		caPEM, err := os.ReadFile(caFile)
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM(caPEM)
		cliCert, err := tls.LoadX509KeyPair(cliCertFile, cliKeyFile)
		if err != nil {
			t.Fatal(err)
		}

		conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion:   tls.VersionTLS13,
			ServerName:   "127.0.0.1",
			RootCAs:      pool,
			Certificates: []tls.Certificate{cliCert},
		})))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()

		hc := grpc_health_v1.NewHealthClient(conn)
		var resp *grpc_health_v1.HealthCheckResponse
		deadline := time.Now().Add(3 * time.Second)
		for {
			checkCtx, checkCancel := context.WithTimeout(t.Context(), time.Second)
			resp, err = hc.Check(checkCtx, &grpc_health_v1.HealthCheckRequest{})
			checkCancel()
			if err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if err != nil || resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
			t.Fatalf("trusted health check = (%v, %v), want SERVING", resp, err)
		}

		// A client without a client certificate must fail mTLS verification.
		unauthConn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS13,
			ServerName: "127.0.0.1",
			RootCAs:    pool,
		})))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = unauthConn.Close() }()
		failCtx, failCancel := context.WithTimeout(t.Context(), time.Second)
		defer failCancel()
		if _, err := grpc_health_v1.NewHealthClient(unauthConn).Check(failCtx, &grpc_health_v1.HealthCheckRequest{}); err == nil {
			t.Fatal("expected unauthenticated client check to fail")
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("ListenAndServe exit error: %v", err)
		}
	})

	t.Run("unix socket serves and cleans up on shutdown", func(t *testing.T) {
		sock := filepath.Join(dir, "ext.sock")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			errCh <- ListenAndServe(ctx, Config{Listen: "unix://" + sock}, nil)
		}()

		conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()

		hc := grpc_health_v1.NewHealthClient(conn)
		deadline := time.Now().Add(3 * time.Second)
		var resp *grpc_health_v1.HealthCheckResponse
		for {
			checkCtx, checkCancel := context.WithTimeout(t.Context(), time.Second)
			resp, err = hc.Check(checkCtx, &grpc_health_v1.HealthCheckRequest{})
			checkCancel()
			if err == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if err != nil || resp.GetStatus() != grpc_health_v1.HealthCheckResponse_SERVING {
			t.Fatalf("unix health check = (%v, %v), want SERVING", resp, err)
		}

		cancel()
		if err := <-errCh; err != nil {
			t.Fatalf("ListenAndServe unix exit error: %v", err)
		}
		if _, err := os.Stat(sock); !os.IsNotExist(err) {
			t.Fatalf("unix socket %s was not removed after shutdown", sock)
		}
	})
}

func freeTCPPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func writeTestPKI(t *testing.T, dir string) (caFile, srvCert, srvKey, cliCert, cliKey string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caFile = filepath.Join(dir, "ca.crt")
	writePEM(t, caFile, "CERTIFICATE", caDER)

	issue := func(name string, serial int64, isServer bool) (string, string) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: name},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		}
		if isServer {
			tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
			tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kDER, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		cPath := filepath.Join(dir, name+".crt")
		kPath := filepath.Join(dir, name+".key")
		writePEM(t, cPath, "CERTIFICATE", der)
		writePEM(t, kPath, "EC PRIVATE KEY", kDER)
		return cPath, kPath
	}

	srvCert, srvKey = issue("server", 2, true)
	cliCert, cliKey = issue("client", 3, false)
	return caFile, srvCert, srvKey, cliCert, cliKey
}

func writePEM(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}
