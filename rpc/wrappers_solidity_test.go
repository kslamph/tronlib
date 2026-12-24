package rpc

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// The server registers ONLY WalletSolidity, so a wrapper that strayed to the
// Wallet service would fail.
func TestSolidityWrappersRouteToWalletSolidity(t *testing.T) {
	ws := &testWalletServer{}
	lis := bufconn.Listen(bufSize)
	srv := grpc.NewServer()
	api.RegisterWalletSolidityServer(srv, &testWalletSolidityServer{ws: ws})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })
	c, err := NewClientWithDialer("passthrough:///bufnet", func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}, WithTimeout(5*time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	calls := map[string]func(cp ConnProvider, ctx context.Context) error{
		"GetNowBlock2": func(cp ConnProvider, ctx context.Context) error {
			_, err := GetNowBlock2Solidity(cp, ctx, &api.EmptyMessage{})
			return err
		},
		"GetBlockByNum2": func(cp ConnProvider, ctx context.Context) error {
			_, err := GetBlockByNum2Solidity(cp, ctx, &api.NumberMessage{Num: 1})
			return err
		},
		"GetTransactionInfoByBlockNum": func(cp ConnProvider, ctx context.Context) error {
			_, err := GetTransactionInfoByBlockNumSolidity(cp, ctx, &api.NumberMessage{Num: 1})
			return err
		},
		"TriggerConstantContract": func(cp ConnProvider, ctx context.Context) error {
			_, err := TriggerConstantContractSolidity(cp, ctx, &core.TriggerSmartContract{})
			return err
		},
		"GetAccount": func(cp ConnProvider, ctx context.Context) error {
			_, err := GetAccountSolidity(cp, ctx, &core.Account{})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			assert.NoError(t, call(c, t.Context()))
			err := call(nil, t.Context())
			assert.True(t, tron.HasCode(err, tron.CodeChainConnection), "nil provider: %v", err)
		})
	}
}
