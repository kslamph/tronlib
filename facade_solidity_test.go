package tronlib

import (
	"context"
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

type solidityOnly struct {
	api.UnimplementedWalletSolidityServer
}

func (solidityOnly) GetNowBlock2(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
	id := make([]byte, 32)
	binary.BigEndian.PutUint64(id, 7)
	return &api.BlockExtention{
		Blockid:     id,
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: 7, ParentHash: make([]byte, 32)}},
	}, nil
}

func (solidityOnly) GetTransactionInfoById(_ context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
	return &core.TransactionInfo{Id: in.GetValue(), BlockNumber: 7}, nil
}

func serveLoopback(t *testing.T, register func(*grpc.Server)) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	register(s)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)
	return "grpc://" + lis.Addr().String()
}

func TestFacadeSolidityEndpoint(t *testing.T) {
	wallet := serveLoopback(t, func(s *grpc.Server) { api.RegisterWalletServer(s, api.UnimplementedWalletServer{}) })
	solidity := serveLoopback(t, func(s *grpc.Server) { api.RegisterWalletSolidityServer(s, solidityOnly{}) })
	txid := strings.Repeat("ab", 32)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Without the option WaitForSolid must stop on the error, not poll.
	c, err := Dial(ctx, wallet)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c.Close() }()
	_, err = c.WaitForSolid(ctx, txid)
	if te := tron.ErrorOf(err); ctx.Err() != nil || te == nil || te.Code != tron.CodeRPCMethodFailed ||
		te.Action() != tron.ActionFixCall || !strings.Contains(te.Hint, "WithSolidityEndpoint") {
		t.Fatalf("WaitForSolid without a solidity endpoint: err = %v", err)
	}

	c2, err := Dial(ctx, wallet, WithSolidityEndpoint(solidity))
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer func() { _ = c2.Close() }()
	rec, err := c2.WaitForSolid(ctx, txid)
	if err != nil || !rec.Solidified() {
		t.Fatalf("WaitForSolid: rec = %v, err = %v", rec, err)
	}
	if n, err := c2.SolidHead(ctx); err != nil || n != 7 {
		t.Fatalf("SolidHead = %d, %v", n, err)
	}
}

type genesisWallet struct {
	api.UnimplementedWalletServer
	id []byte
}

func (g genesisWallet) GetBlockByNum2(context.Context, *api.NumberMessage) (*api.BlockExtention, error) {
	return &api.BlockExtention{Blockid: g.id}, nil
}

type genesisSolidity struct {
	api.UnimplementedWalletSolidityServer
	id []byte
}

func (g genesisSolidity) GetBlockByNum2(context.Context, *api.NumberMessage) (*api.BlockExtention, error) {
	return &api.BlockExtention{Blockid: g.id}, nil
}

// A solidity endpoint on another network would credit deposits from it.
func TestVerifyNetworkChecksSolidityEndpoint(t *testing.T) {
	nile, mainnet := mustHex(t, genesisID[Nile]), mustHex(t, genesisID[Mainnet])
	wallet := serveLoopback(t, func(s *grpc.Server) {
		api.RegisterWalletServer(s, genesisWallet{id: nile})
	})
	for name, tc := range map[string]struct {
		id []byte
		ok bool
	}{"same network": {nile, true}, "other network": {mainnet, false}} {
		solidity := serveLoopback(t, func(s *grpc.Server) {
			api.RegisterWalletSolidityServer(s, genesisSolidity{id: tc.id})
		})
		c, err := Dial(t.Context(), wallet, WithNetwork(Nile), WithSolidityEndpoint(solidity))
		if err != nil {
			t.Fatal(err)
		}
		err = c.VerifyNetwork(t.Context())
		if tc.ok != (err == nil) || (!tc.ok && !tron.HasCode(err, tron.CodeChainNetworkMismatch)) {
			t.Errorf("%s: err = %v", name, err)
		}
		_ = c.Close()
	}
}
