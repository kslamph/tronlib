package rpc

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

func getNowBlock(ctx context.Context, cp ConnProvider) (*core.Block, error) {
	return Call(cp, ctx, "op", func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
		return cl.GetNowBlock(ctx, &api.EmptyMessage{})
	})
}

// serveTCP serves impl on addr (loopback) until the test ends.
func serveTCP(t *testing.T, addr string, impl api.WalletServer, opts ...grpc.ServerOption) (*grpc.Server, string) {
	t.Helper()
	lis, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	s := grpc.NewServer(opts...)
	api.RegisterWalletServer(s, impl)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return s, lis.Addr().String()
}

func TestSharedConnection(t *testing.T) {
	c := newBufconnClient(t, &testWalletServer{}, time.Second)
	first, err := c.GetConnection(t.Context())
	require.NoError(t, err)
	second, err := c.GetConnection(t.Context())
	require.NoError(t, err)
	assert.Same(t, first, second)
	require.NoError(t, c.Close())
	assert.Equal(t, connectivity.Shutdown, first.GetState())
}

func TestCallsAreAllInFlightAtOnce(t *testing.T) {
	const n = 100
	var arrived atomic.Int32
	all := make(chan struct{})
	c := newBufconnClient(t, &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, _ *api.EmptyMessage) (*core.Block, error) {
			if arrived.Add(1) == n {
				close(all)
			}
			select {
			case <-all:
				return &core.Block{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}, 10*time.Second)

	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			_, err := getNowBlock(context.Background(), c)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	assert.EqualValues(t, n, arrived.Load())
}

func TestCallsRecoverAfterServerRestart(t *testing.T) {
	s, addr := serveTCP(t, "127.0.0.1:0", &testWalletServer{})
	c, err := Dial(t.Context(), "grpc://"+addr, WithTimeout(time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = getNowBlock(t.Context(), c)
	require.NoError(t, err)

	s.Stop()
	_, err = getNowBlock(t.Context(), c)
	require.True(t, tron.HasCode(err, tron.CodeChainUnavailable), "%v", err)

	serveTCP(t, addr, &testWalletServer{})
	require.Eventually(t, func() bool {
		_, err := getNowBlock(t.Context(), c)
		return err == nil
	}, 15*time.Second, 50*time.Millisecond)
}

// blockingServer holds every call until its context ends.
func blockingServer(entered chan<- struct{}) *testWalletServer {
	block := func(ctx context.Context) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, _ *api.EmptyMessage) (*core.Block, error) {
			return nil, block(ctx)
		},
		GetTxInfoByIdHandler: func(ctx context.Context, _ *api.BytesMessage) (*core.TransactionInfo, error) {
			return nil, block(ctx)
		},
		BroadcastHandler: func(ctx context.Context, _ *core.Transaction) (*api.Return, error) {
			return nil, block(ctx)
		},
	}
}

func TestCloseDuringCallIsClosed(t *testing.T) {
	calls := map[string]func(*Client) error{
		"wallet": func(c *Client) error {
			_, err := getNowBlock(context.Background(), c)
			return err
		},
		"solidity": func(c *Client) error {
			_, err := GetTransactionInfoByIdSolidity(c, context.Background(), &api.BytesMessage{})
			return err
		},
		"broadcast": func(c *Client) error {
			_, invoked, err := BroadcastTransactionWithInvocation(c, context.Background(), &core.Transaction{})
			assert.True(t, invoked)
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			c := newBufconnClient(t, blockingServer(entered), 10*time.Second)
			result := make(chan error, 1)
			go func() { result <- call(c) }()
			<-entered
			require.NoError(t, c.Close())
			err := <-result
			assert.True(t, tron.HasCode(err, tron.CodeChainClosed), "%v", err)
			assert.False(t, tron.HasCode(err, tron.CodeChainTimeout), "%v", err)
			assert.Contains(t, []codes.Code{codes.Canceled, codes.Unavailable}, status.Code(err))
		})
	}
}

func TestCloseWhileConnectingIsClosed(t *testing.T) {
	dialing := make(chan struct{}, 1)
	c, err := NewClientWithDialer("passthrough:///bufnet", func(ctx context.Context, _ string) (net.Conn, error) {
		select {
		case dialing <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	require.NoError(t, err)
	result := make(chan error, 1)
	go func() {
		_, err := getNowBlock(context.Background(), c)
		result <- err
	}()
	<-dialing
	require.NoError(t, c.Close())
	err = <-result
	assert.True(t, tron.HasCode(err, tron.CodeChainClosed), "%v", err)
}

func TestCallerCancelStaysTimeout(t *testing.T) {
	entered := make(chan struct{}, 1)
	c := newBufconnClient(t, blockingServer(entered), 10*time.Second)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { <-entered; cancel() }()
	_, err := getNowBlock(ctx, c)
	assert.True(t, tron.HasCode(err, tron.CodeChainTimeout), "%v", err)
}

func TestConcurrentCloseAndCall(t *testing.T) {
	c := newBufconnClient(t, &testWalletServer{}, time.Second)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			_, err := getNowBlock(context.Background(), c)
			if err != nil {
				assert.True(t, tron.HasCode(err, tron.CodeChainClosed), "%v", err)
			}
		})
		wg.Go(func() { assert.NoError(t, c.Close()) })
	}
	wg.Wait()
}

func TestWithPoolIsNoOp(t *testing.T) {
	c, err := Dial(t.Context(), "grpc://127.0.0.1:1", WithPool(5, 3))
	require.NoError(t, err)
	require.NoError(t, c.Close())
}

// testTLS borrows the httptest certificate, valid for 127.0.0.1.
func testTLS(t *testing.T) (grpc.ServerOption, *tls.Config) {
	t.Helper()
	s := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(s.Close)
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	server := &tls.Config{Certificates: s.TLS.Certificates, MinVersion: tls.VersionTLS12}
	return grpc.Creds(credentials.NewTLS(server)), &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
}

func TestAPIKeyArrivesInMetadataOverTLS(t *testing.T) {
	got := make(chan []string, 1)
	serverTLS, clientTLS := testTLS(t)
	_, addr := serveTCP(t, "127.0.0.1:0", &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, _ *api.EmptyMessage) (*core.Block, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			got <- md.Get("tron-pro-api-key")
			return &core.Block{}, nil
		},
	}, serverTLS)
	option := WithTLSConfig(clientTLS)
	clientTLS.RootCAs = x509.NewCertPool() // the option holds a clone
	c, err := Dial(t.Context(), "grpcs://"+addr, option, WithAPIKey("k-123"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = getNowBlock(t.Context(), c)
	require.NoError(t, err)
	assert.Equal(t, []string{"k-123"}, <-got)
	assert.True(t, apiKeyCredentials("k").RequireTransportSecurity())
}

func TestInvalidTransportOptions(t *testing.T) {
	const secret = "s3cretkey"
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	for name, tc := range map[string]struct {
		endpoint string
		opt      DialOption
	}{
		"empty key":            {"grpcs://127.0.0.1:1", WithAPIKey("")},
		"unprintable key":      {"grpcs://127.0.0.1:1", WithAPIKey(secret + "\n")},
		"key with plaintext":   {"grpc://127.0.0.1:1", WithAPIKey(secret)},
		"empty with plaintext": {"grpc://127.0.0.1:1", WithAPIKey("")},
		"tls with plaintext":   {"grpc://127.0.0.1:1", WithTLSConfig(cfg)},
		"nil tls, plaintext":   {"grpc://127.0.0.1:1", WithTLSConfig(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Dial(t.Context(), tc.endpoint, tc.opt)
			require.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
			assert.NotContains(t, err.Error(), secret)
			assert.NotContains(t, tron.ErrorOf(err).Hint, secret)
		})
	}
	for name, opt := range map[string]DialOption{"key": WithAPIKey(secret), "tls": WithTLSConfig(cfg)} {
		_, err := NewClientWithDialer("passthrough:///bufnet", nil, opt)
		assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%s: %v", name, err)
	}
}

func TestMaxReceiveMessageSize(t *testing.T) {
	big := &testWalletServer{
		GetNowBlockHandler: func(context.Context, *api.EmptyMessage) (*core.Block, error) {
			return &core.Block{BlockHeader: &core.BlockHeader{WitnessSignature: []byte(strings.Repeat("x", 8<<20))}}, nil
		},
	}
	_, err := getNowBlock(t.Context(), newBufconnClient(t, big, 10*time.Second))
	require.NoError(t, err)

	// User dial options are applied last, so they override the default.
	lis := newBufconnServer(t, big)
	c, err := NewClientWithDialer("passthrough:///bufnet",
		func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) },
		WithGRPCDialOptions(grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(1<<20))))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = getNowBlock(t.Context(), c)
	assert.Equal(t, codes.ResourceExhausted, status.Code(err), "%v", err)
}
