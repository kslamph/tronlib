package tronlib

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

type keyRecorder struct {
	api.UnimplementedWalletServer
	got chan []string
}

func (s keyRecorder) GetNowBlock2(ctx context.Context, _ *api.EmptyMessage) (*api.BlockExtention, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.got <- md.Get("tron-pro-api-key")
	return &api.BlockExtention{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: 1}}}, nil
}

func TestFacadeAPIKeyReachesServer(t *testing.T) {
	cert := httptest.NewTLSServer(http.NotFoundHandler())
	defer cert.Close()
	roots := x509.NewCertPool()
	roots.AddCert(cert.Certificate())

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: cert.TLS.Certificates, MinVersion: tls.VersionTLS12})))
	recorder := keyRecorder{got: make(chan []string, 1)}
	api.RegisterWalletServer(server, recorder)
	go func() { _ = server.Serve(lis) }()
	defer server.Stop()

	c, err := Dial(t.Context(), "grpcs://"+lis.Addr().String(),
		WithTLSConfig(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}), WithAPIKey("k-123"))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.ChainTip(t.Context()); err != nil {
		t.Fatalf("ChainTip: %v", err)
	}
	if got := <-recorder.got; len(got) != 1 || got[0] != "k-123" {
		t.Errorf("tron-pro-api-key = %q, want k-123", got)
	}
}

func TestFacadeTransportOptions(t *testing.T) {
	for name, opt := range map[string]DialOption{
		"key": WithAPIKey("k"),
		"tls": WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}),
	} {
		if _, err := Dial(t.Context(), "grpc://127.0.0.1:1", opt); !tron.HasCode(err, tron.CodeTxInvalidArgument) {
			t.Errorf("%s over grpc://: err = %v, want tx.invalid_argument", name, err)
		}
	}
	if _, err := Dial(t.Context(), "grpcs://127.0.0.1:1", WithAPIKey("")); !tron.HasCode(err, tron.CodeTxInvalidArgument) {
		t.Errorf("empty key: err = %v, want tx.invalid_argument", err)
	}
	for _, opts := range [][]DialOption{
		{WithAPIKey("k"), WithTLSConfig(nil), WithGRPCDialOptions(grpc.WithUserAgent("t"))},
		{WithPool(3, 1)},
	} {
		c, err := Dial(t.Context(), "grpcs://127.0.0.1:1", opts...)
		if err != nil {
			t.Fatalf("Dial: %v", err)
		}
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
}
