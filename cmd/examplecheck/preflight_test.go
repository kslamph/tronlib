package main

// Hermetic regression: a permission preflight that does not come back OK must
// stop the broadcast. The node is an in-process gRPC server on loopback.

import (
	"context"
	"encoding/binary"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	tronlib "github.com/kslamph/tronlib/v2"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
)

type preflightNode struct {
	api.UnimplementedWalletServer
	balance        int64
	noBandwidth    bool // no free quota: with no balance, a NOTE-worthy preflight
	notEnough      bool
	signWeightFail bool
	broadcasts     atomic.Int32
}

func ownerPermission(owner []byte) *core.Permission {
	return &core.Permission{PermissionName: "owner", Threshold: 1, Keys: []*core.Key{{Address: owner, Weight: 1}}}
}

func (n *preflightNode) GetAccount(_ context.Context, in *core.Account) (*core.Account, error) {
	return &core.Account{Address: in.GetAddress(), Balance: n.balance, OwnerPermission: ownerPermission(in.GetAddress())}, nil
}

// The builder's two block reads answer a coherent current block.
func currentBlock(number int64) *api.BlockExtention {
	id := make([]byte, 32)
	binary.BigEndian.PutUint64(id, uint64(number)) //nolint:gosec // test data
	return &api.BlockExtention{
		Blockid: id,
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Number:    number,
			Timestamp: time.Now().UnixMilli(),
		}},
	}
}

func (n *preflightNode) GetNowBlock2(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
	return currentBlock(1000), nil
}

func (n *preflightNode) GetBlockByNum2(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
	return currentBlock(in.GetNum()), nil
}

func (n *preflightNode) GetAccountResource(context.Context, *core.Account) (*api.AccountResourceMessage, error) {
	if n.noBandwidth {
		return &api.AccountResourceMessage{}, nil
	}
	return &api.AccountResourceMessage{FreeNetLimit: 100_000}, nil
}

func (n *preflightNode) GetBandwidthPrices(context.Context, *api.EmptyMessage) (*api.PricesResponseMessage, error) {
	return &api.PricesResponseMessage{Prices: "1:1000"}, nil
}

func (n *preflightNode) GetChainParameters(context.Context, *api.EmptyMessage) (*core.ChainParameters, error) {
	return &core.ChainParameters{ChainParameter: []*core.ChainParameters_ChainParameter{
		{Key: "getUpdateAccountPermissionFee", Value: 100_000_000},
		{Key: "getMultiSignFee", Value: 1_000_000},
	}}, nil
}

func (n *preflightNode) GetTransactionSignWeight(_ context.Context, in *core.Transaction) (*api.TransactionSignWeight, error) {
	if n.signWeightFail {
		return &api.TransactionSignWeight{}, nil // no result: a FAIL
	}
	update := new(core.AccountPermissionUpdateContract)
	if err := in.GetRawData().GetContract()[0].GetParameter().UnmarshalTo(update); err != nil {
		return nil, err
	}
	owner := update.GetOwnerAddress()
	perm := ownerPermission(owner)
	code := api.TransactionSignWeight_Result_ENOUGH_PERMISSION
	if n.notEnough {
		code = api.TransactionSignWeight_Result_NOT_ENOUGH_PERMISSION
		other := append([]byte{0x41}, make([]byte, 20)...)
		other[20] = 1
		perm.Threshold = 2
		perm.Keys = append(perm.Keys, &core.Key{Address: other, Weight: 1})
	}
	return &api.TransactionSignWeight{
		Permission:    perm,
		ApprovedList:  [][]byte{owner},
		CurrentWeight: 1,
		Result:        &api.TransactionSignWeight_Result{Code: code},
	}, nil
}

func (n *preflightNode) BroadcastTransaction(context.Context, *core.Transaction) (*api.Return, error) {
	n.broadcasts.Add(1)
	return &api.Return{Code: api.Return_CONTRACT_VALIDATE_ERROR, Message: []byte("fake node never accepts")}, nil
}

func runPermissionCycle(t *testing.T, n *preflightNode) *checker {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	api.RegisterWalletServer(srv, n)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	cli, err := tronlib.Dial(ctx, "grpc://"+lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	signer, _, err := signerFrom("")
	if err != nil {
		t.Fatal(err)
	}
	payee, err := tronlib.ParseAddress(nileRecipient)
	if err != nil {
		t.Fatal(err)
	}
	c := &checker{ctx: ctx, cli: cli, signer: signer, owner: signer.Address(), payee: payee}
	c.permissionCycle(cli.Account(c.owner).Permissions())
	return c
}

func TestPermissionPreflightStopsBroadcast(t *testing.T) {
	const rich = 1_000_000_000
	for name, n := range map[string]*preflightNode{
		"unaffordable (FAIL)":        {balance: 1},
		"price step NOTE":            {balance: 1, noBandwidth: true},
		"weight not enough":          {balance: rich, notEnough: true},
		"sign weight unusable reply": {balance: rich, signWeightFail: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := runPermissionCycle(t, n)
			if got := n.broadcasts.Load(); got != 0 {
				t.Errorf("broadcasts = %d, want 0", got)
			}
			if c.failed+c.notes == 0 {
				t.Error("the preflight did not report a FAIL or NOTE")
			}
			if n.noBandwidth && c.notes == 0 {
				t.Error("the preflight did not report a NOTE")
			}
		})
	}
}

// The control: with every preflight OK the harness does reach the broadcast.
func TestPermissionPreflightOKBroadcasts(t *testing.T) {
	n := &preflightNode{balance: 1_000_000_000}
	runPermissionCycle(t, n)
	if n.broadcasts.Load() == 0 {
		t.Error("no broadcast although every preflight passed")
	}
}
