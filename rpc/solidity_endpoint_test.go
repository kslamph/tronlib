package rpc

import (
	"context"
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// serveSolidityTCP serves ws as WalletSolidity only, the counterpart of the
// Wallet-only serveTCP.
func serveSolidityTCP(t *testing.T, ws *testWalletServer, opts ...grpc.ServerOption) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	s := grpc.NewServer(opts...)
	api.RegisterWalletSolidityServer(s, &testWalletSolidityServer{ws: ws})
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return lis.Addr().String()
}

func dialPair(t *testing.T, wallet, solidity string, opts ...DialOption) *Client {
	t.Helper()
	if solidity != "" {
		opts = append(opts, WithSolidityEndpoint("grpc://"+solidity))
	}
	c, err := Dial(t.Context(), "grpc://"+wallet, opts...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func blockMarked(mark string) *testWalletServer {
	return &testWalletServer{
		GetNowBlockHandler: func(context.Context, *api.EmptyMessage) (*core.Block, error) {
			return &core.Block{BlockHeader: &core.BlockHeader{WitnessSignature: []byte(mark)}}, nil
		},
	}
}

func getNowBlockSolidity(ctx context.Context, cp ConnProvider) (*core.Block, error) {
	return callSolidity(cp, ctx, "op", func(cl api.WalletSolidityClient, ctx context.Context) (*core.Block, error) {
		return cl.GetNowBlock(ctx, &api.EmptyMessage{})
	})
}

func TestSolidityEndpointRouting(t *testing.T) {
	_, wallet := serveTCP(t, "127.0.0.1:0", blockMarked("wallet"))
	c := dialPair(t, wallet, serveSolidityTCP(t, blockMarked("solidity")))

	b, err := getNowBlock(t.Context(), c)
	require.NoError(t, err)
	assert.Equal(t, "wallet", string(b.GetBlockHeader().GetWitnessSignature()))
	b, err = getNowBlockSolidity(t.Context(), c)
	require.NoError(t, err)
	assert.Equal(t, "solidity", string(b.GetBlockHeader().GetWitnessSignature()))
}

func TestSolidityFallsBackToMainConnection(t *testing.T) {
	c := newBufconnClient(t, blockMarked("main"), time.Second)
	main, err := c.GetConnection(t.Context())
	require.NoError(t, err)
	solid, err := c.GetSolidityConnection(t.Context())
	require.NoError(t, err)
	assert.Same(t, main, solid)
	_, err = getNowBlockSolidity(t.Context(), c)
	require.NoError(t, err)
}

func TestSolidityUnimplemented(t *testing.T) {
	_, wallet := serveTCP(t, "127.0.0.1:0", &testWalletServer{})
	c := dialPair(t, wallet, "")

	_, err := getNowBlockSolidity(t.Context(), c)
	require.True(t, tron.HasCode(err, tron.CodeRPCMethodFailed), "%v", err)
	te := tron.ErrorOf(err)
	assert.Equal(t, tron.ActionFixCall, te.Action())
	for _, want := range []string{"WalletSolidity", "WithSolidityEndpoint", "50052", "50061"} {
		assert.Contains(t, te.Hint, want)
	}
	assert.Equal(t, codes.Unimplemented, status.Code(err))

	// The Wallet service's Unimplemented carries no solidity advice.
	sol := serveSolidityTCP(t, &testWalletServer{})
	_, err = getNowBlock(t.Context(), dialPair(t, sol, ""))
	require.True(t, tron.HasCode(err, tron.CodeRPCMethodFailed), "%v", err)
	assert.NotContains(t, tron.ErrorOf(err).Hint, "Solidity")
}

func TestCloseClosesBothConnections(t *testing.T) {
	entered := make(chan struct{}, 1)
	_, wallet := serveTCP(t, "127.0.0.1:0", &testWalletServer{})
	c := dialPair(t, wallet, serveSolidityTCP(t, &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, _ *api.EmptyMessage) (*core.Block, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}), WithTimeout(10*time.Second))
	main, err := c.GetConnection(t.Context())
	require.NoError(t, err)
	solid, err := c.GetSolidityConnection(t.Context())
	require.NoError(t, err)
	assert.NotSame(t, main, solid)

	result := make(chan error, 1)
	go func() {
		_, err := getNowBlockSolidity(context.Background(), c)
		result <- err
	}()
	<-entered
	require.NoError(t, c.Close())
	require.NoError(t, c.Close())
	err = <-result
	assert.True(t, tron.HasCode(err, tron.CodeChainClosed), "%v", err)
	assert.Equal(t, connectivity.Shutdown, main.GetState())
	assert.Equal(t, connectivity.Shutdown, solid.GetState())
	_, err = c.GetSolidityConnection(t.Context())
	assert.True(t, tron.HasCode(err, tron.CodeChainClosed), "%v", err)
}

func TestSolidityEndpointValidation(t *testing.T) {
	const secret = "s3cretkey"
	for name, endpoint := range map[string]string{
		"empty":     "",
		"no scheme": "127.0.0.1:1",
		"http":      "http://127.0.0.1:1",
		"userinfo":  "grpc://" + secret + "@127.0.0.1:1",
		"query":     "grpc://127.0.0.1:1?key=" + secret,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Dial(t.Context(), "grpc://127.0.0.1:1", WithSolidityEndpoint(endpoint))
			require.True(t, tron.HasCode(err, tron.CodeChainConnection), "%v", err)
			assert.Contains(t, tron.ErrorOf(err).Hint, "WithSolidityEndpoint")
			assert.NotContains(t, tron.ErrorOf(err).Hint, secret)
		})
	}
	for name, opt := range map[string]DialOption{
		"key": WithAPIKey(secret),
		"tls": WithTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12}),
	} {
		t.Run(name+" with plaintext solidity", func(t *testing.T) {
			_, err := Dial(t.Context(), "grpcs://127.0.0.1:1", opt, WithSolidityEndpoint("grpc://127.0.0.1:2"))
			require.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
			assert.NotContains(t, tron.ErrorOf(err).Hint, secret)
		})
	}
}

func TestSolidityEndpointTransportOptions(t *testing.T) {
	got := make(chan []string, 1)
	serverTLS, clientTLS := testTLS(t)
	_, wallet := serveTCP(t, "127.0.0.1:0", &testWalletServer{}, serverTLS)
	solidity := serveSolidityTCP(t, &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, _ *api.EmptyMessage) (*core.Block, error) {
			md, _ := metadata.FromIncomingContext(ctx)
			got <- md.Get("tron-pro-api-key")
			// Above gRPC's 4 MiB default: the client's limit must apply.
			return &core.Block{BlockHeader: &core.BlockHeader{WitnessSignature: []byte(strings.Repeat("x", 8<<20))}}, nil
		},
	}, serverTLS)
	c, err := Dial(t.Context(), "grpcs://"+wallet, WithTLSConfig(clientTLS), WithAPIKey("k-123"),
		WithSolidityEndpoint("grpcs://"+solidity))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	_, err = getNowBlockSolidity(t.Context(), c)
	require.NoError(t, err)
	assert.Equal(t, []string{"k-123"}, <-got)
}
