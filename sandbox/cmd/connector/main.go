// Command connector is an outbound-only client of the Panel and OpenSandbox.
// Its local key stays on the execution node.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/naluoxi/opscairn/proto/workspace"
	pb "github.com/naluoxi/opscairn/proto/workspace/v1"
	"github.com/naluoxi/opscairn/sandbox/internal/runtime"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
)

var version = "0.0.1-dev"

type config struct {
	Panel    string         `json:"panel"`
	GRPC     string         `json:"grpc"`
	StateDir string         `json:"state_dir"`
	Runtime  runtime.Config `json:"runtime"`
}

func openSandboxCredential() (string, error) {
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if !filepath.IsAbs(dir) {
		return "", errors.New("missing systemd credentials directory")
	}
	data, err := os.ReadFile(filepath.Join(dir, "opensandbox.key"))
	if err != nil || len(data) == 0 {
		return "", errors.New("missing OpenSandbox credential")
	}
	defer clear(data)
	return string(data), nil
}

func main() {
	filename := flag.String("config", "/etc/opscairn-sandbox/config.json", "Connector configuration")
	enrollOnly := flag.Bool("enroll-only", false, "Register or renew the node identity and exit")
	show := flag.Bool("version", false, "Print version and supported protocol")
	flag.Parse()
	if *show {
		fmt.Printf("%s (protocol %d)\n", version, workspace.Protocol)
		return
	}
	raw, err := os.ReadFile(*filename)
	var cfg config
	if err != nil || json.Unmarshal(raw, &cfg) != nil || !filepath.IsAbs(cfg.StateDir) {
		log.Fatal("Invalid connector configuration")
	}
	panel, err := url.Parse(cfg.Panel)
	if err != nil || panel.Hostname() == "" {
		log.Fatal("Invalid Panel address")
	}
	grpcHost, _, err := net.SplitHostPort(cfg.GRPC)
	if err != nil || grpcHost == "" {
		log.Fatal("Invalid Panel gRPC address")
	}
	if err = os.MkdirAll(cfg.StateDir, 0700); err != nil {
		log.Fatal("Cannot create state directory")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	token := os.Getenv("OPSCAIRN_SANDBOX_TOKEN")
	os.Unsetenv("OPSCAIRN_SANDBOX_TOKEN")
	if *enrollOnly && token == "" {
		log.Fatal("Missing registration token")
	}
	tlsConfig, err := identity(ctx, cfg, token)
	if err != nil {
		log.Fatalf("Cannot load sandbox identity: %v", err)
	}
	if *enrollOnly {
		return
	}
	cfg.Runtime.APIKey, err = openSandboxCredential()
	if err != nil {
		log.Fatal(err)
	}
	cfg.Runtime.ControlHosts = []string{panel.Hostname(), grpcHost}
	m, err := runtime.New(cfg.Runtime, cfg.StateDir)
	if err != nil {
		log.Fatal("Invalid OpenSandbox configuration")
	}
	go m.Run(ctx)
	cc, err := grpc.NewClient("passthrough:///"+cfg.GRPC, grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)), grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 15 * time.Second, Timeout: 10 * time.Second}))
	if err != nil {
		log.Fatal("Cannot initialize Panel channel")
	}
	defer cc.Close()
	log.Printf("Sandbox Connector %s protocol=%d", version, workspace.Protocol)
	marker := filepath.Join(cfg.StateDir, "connected")
	os.Remove(marker)
	for ctx.Err() == nil {
		err = connect(ctx, pb.NewSandboxChannelClient(cc), m, marker)
		os.Remove(marker)
		if ctx.Err() != nil {
			return
		}
		log.Printf("Panel connection ended (%s), reconnecting", status.Code(err))
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
		}
	}
}

func identity(ctx context.Context, cfg config, token string) (*tls.Config, error) {
	keyPath := filepath.Join(cfg.StateDir, "client.key")
	certPath := filepath.Join(cfg.StateDir, "identity.json")
	raw, err := os.ReadFile(keyPath)
	if errors.Is(err, os.ErrNotExist) && token != "" {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, err
		}
		raw, err = x509.MarshalECPrivateKey(key)
		if err != nil {
			return nil, err
		}
		f, err := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(raw)
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return nil, errors.New("cannot persist private key")
		}
	} else if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(raw)
	if err != nil {
		return nil, errors.New("invalid local key")
	}
	saved, err := os.ReadFile(certPath)
	if token != "" {
		pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
		if err != nil {
			return nil, err
		}
		saved, err = enroll(ctx, cfg.Panel, workspace.Enrollment{Token: token, PublicKey: pub})
		if err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	var id workspace.Identity
	roots := x509.NewCertPool()
	if json.Unmarshal(saved, &id) != nil || !roots.AppendCertsFromPEM([]byte(id.TrustBundle)) {
		return nil, errors.New("invalid Panel CA")
	}
	pair, err := tls.X509KeyPair([]byte(id.Certificate), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: raw}))
	if err != nil {
		return nil, errors.New("client certificate does not match local key")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || !strings.HasPrefix(leaf.Subject.CommonName, workspace.IdentityPrefix) {
		return nil, errors.New("invalid sandbox certificate")
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return nil, errors.New("sandbox certificate not valid, renew enrollment")
	}
	if token != "" {
		if err = os.WriteFile(certPath+".tmp", saved, 0600); err != nil {
			return nil, err
		}
		if err = os.Rename(certPath+".tmp", certPath); err != nil {
			return nil, err
		}
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{pair}, RootCAs: roots, ServerName: workspace.ServerName}, nil
}

func enroll(ctx context.Context, base string, in workspace.Enrollment) ([]byte, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return nil, errors.New("HTTPS is required for enrollment")
	}
	data, _ := json.Marshal(in)
	defer clear(data)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.JoinPath("api/sandbox/enroll").String(), bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("invalid Panel address")
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return nil, errors.New("Panel enrollment connection failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("enrollment refused (HTTP %d)", response.StatusCode)
	}
	return io.ReadAll(io.LimitReader(response.Body, 64<<10))
}
