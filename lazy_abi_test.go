package tronlib

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
)

// lazyABIServer is ownedServer that also publishes the contract's ABI.
type lazyABIServer struct{ *fakeFacadeServer }

func (s *lazyABIServer) GetContract(context.Context, *api.BytesMessage) (*core.SmartContract, error) {
	return &core.SmartContract{Abi: &core.SmartContract_ABI{Entrys: []*core.SmartContract_ABI_Entry{
		{Type: core.SmartContract_ABI_Entry_Function, Name: "noop"},
		{Type: core.SmartContract_ABI_Entry_Event, Name: "Owned", Inputs: []*core.SmartContract_ABI_Entry_Param{
			{Name: "lazy", Type: "uint256", Indexed: true},
		}},
	}}}, nil
}

func newLazyABIClient(t *testing.T, f *lazyABIServer) *Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	api.RegisterWalletServer(srv, f)
	api.RegisterWalletSolidityServer(srv, &facadeSolidityServer{ws: f.fakeFacadeServer})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	inner, err := rpc.NewClientWithDialer("passthrough:///bufnet", func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}, rpc.WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("dial fake: %v", err)
	}
	t.Cleanup(func() { _ = inner.Close() })
	return &Client{inner: inner, events: event.NewRegistry()}
}
