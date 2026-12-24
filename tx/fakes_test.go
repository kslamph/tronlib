package tx

// Bufconn fake for the tx package tests. v2/rpc's fake lives in rpc's test
// files (unexported, not importable from here), so this is a minimal
// same-pattern mirror covering only the RPCs the tx package touches: the
// builders' two block reads, BroadcastTransaction and GetTransactionInfoById on both
// the Wallet and WalletSolidity services. Tests customize behavior through
// typed handler fields; nil fields fall back to canned success defaults.

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// testAddresses: two distinct, valid 0x41-prefixed 21-byte addresses.
var (
	testFrom = mustAddr(0x11)
	testTo   = mustAddr(0x22)
)

// testKeyHex is a fixed secp256k1 private key for Sign tests (in-range, so
// PrivateKeyFromHex accepts it).
const testKeyHex = "0101010101010101010101010101010101010101010101010101010101010101"
const testKeyHex2 = "0202020202020202020202020202020202020202020202020202020202020202"

func mustAddr(fill byte) tron.Address {
	a, err := tron.AddressFromBytes(append([]byte{0x41}, repeat(fill, 20)...))
	if err != nil {
		panic(err)
	}
	return a
}

func repeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}

// fakeWalletServer implements api.WalletServer (plus the WalletSolidity
// GetTransactionInfoById path through the solidity delegator) with
// per-test typed handlers over canned defaults.
type fakeWalletServer struct {
	api.UnimplementedWalletServer

	TriggerConstant func(ctx context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error)
	EstimateEnerg   func(ctx context.Context, in *core.TriggerSmartContract) (*api.EstimateEnergyMessage, error)
	AccountResource func(ctx context.Context, in *core.Account) (*api.AccountResourceMessage, error)
	EnergyPrices    func(ctx context.Context, in *api.EmptyMessage) (*api.PricesResponseMessage, error)
	BandwidthPrices func(ctx context.Context, in *api.EmptyMessage) (*api.PricesResponseMessage, error)
	ChainParameters func(ctx context.Context, in *api.EmptyMessage) (*core.ChainParameters, error)
	Account         func(ctx context.Context, in *core.Account) (*core.Account, error)
	Broadcast       func(ctx context.Context, in *core.Transaction) (*api.Return, error)
	TxInfo          func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error)
	TxInfoSolidity  func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error)
	ContractInfo    func(ctx context.Context, in *api.BytesMessage) (*core.SmartContractDataWrapper, error)

	// Block reads the builders make; nil answers a coherent current block.
	NowBlock   func(ctx context.Context, in *api.EmptyMessage) (*api.BlockExtention, error)
	BlockByNum func(ctx context.Context, in *api.NumberMessage) (*api.BlockExtention, error)

	// Native reads.
	CanDelegateMax  func(ctx context.Context, in *api.CanDelegatedMaxSizeRequestMessage) (*api.CanDelegatedMaxSizeResponseMessage, error)
	UnfreezeCount   func(ctx context.Context, in *api.GetAvailableUnfreezeCountRequestMessage) (*api.GetAvailableUnfreezeCountResponseMessage, error)
	CanWithdraw     func(ctx context.Context, in *api.CanWithdrawUnfreezeAmountRequestMessage) (*api.CanWithdrawUnfreezeAmountResponseMessage, error)
	DelegatedRes    func(ctx context.Context, in *api.DelegatedResourceMessage) (*api.DelegatedResourceList, error)
	DelegationIndex func(ctx context.Context, in *api.BytesMessage) (*core.DelegatedResourceAccountIndex, error)
	RewardInfo      func(ctx context.Context, in *api.BytesMessage) (*api.NumberMessage, error)
	SignWeight      func(ctx context.Context, in *core.Transaction) (*api.TransactionSignWeight, error)
	ApprovedList    func(ctx context.Context, in *core.Transaction) (*api.TransactionApprovedList, error)

	// simulateCalls / estimateCalls / accountResourceCalls / energyPricesCalls
	// count invocations, for asserting the CostPreview read sequence.
	simulateCalls        atomic.Int32
	bandwidthPricesCalls atomic.Int32
	estimateCalls        atomic.Int32
	accountResourceCalls atomic.Int32
	energyPricesCalls    atomic.Int32

	// broadcastCalls / txInfoCalls / txInfoSolidityCalls count invocations,
	// for asserting the single-reconciliation-poll behavior.
	broadcastCalls      atomic.Int32
	txInfoCalls         atomic.Int32
	txInfoSolidityCalls atomic.Int32
}

// fakeHeadNumber is the default head block height.
const fakeHeadNumber = 1000

// fakeBlock is a well-formed block: the id starts with the big-endian number.
func fakeBlock(number, timestampMS int64) *api.BlockExtention {
	id := repeat(0xab, 32)
	binary.BigEndian.PutUint64(id, uint64(number)) //nolint:gosec // test data
	return &api.BlockExtention{
		Blockid:     id,
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: number, Timestamp: timestampMS}},
	}
}

func (f *fakeWalletServer) GetNowBlock2(ctx context.Context, in *api.EmptyMessage) (*api.BlockExtention, error) {
	if f.NowBlock != nil {
		return f.NowBlock(ctx, in)
	}
	return fakeBlock(fakeHeadNumber, time.Now().UnixMilli()), nil
}

func (f *fakeWalletServer) GetBlockByNum2(ctx context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
	if f.BlockByNum != nil {
		return f.BlockByNum(ctx, in)
	}
	return fakeBlock(in.GetNum(), time.Now().UnixMilli()), nil
}

func (f *fakeWalletServer) TriggerConstantContract(ctx context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error) {
	f.simulateCalls.Add(1)
	if f.TriggerConstant != nil {
		return f.TriggerConstant(ctx, in)
	}
	return triggerExt(), nil
}

func (f *fakeWalletServer) EstimateEnergy(ctx context.Context, in *core.TriggerSmartContract) (*api.EstimateEnergyMessage, error) {
	f.estimateCalls.Add(1)
	if f.EstimateEnerg != nil {
		return f.EstimateEnerg(ctx, in)
	}
	return &api.EstimateEnergyMessage{Result: okResult(), EnergyRequired: 5000}, nil
}

func (f *fakeWalletServer) GetAccountResource(ctx context.Context, in *core.Account) (*api.AccountResourceMessage, error) {
	f.accountResourceCalls.Add(1)
	if f.AccountResource != nil {
		return f.AccountResource(ctx, in)
	}
	return &api.AccountResourceMessage{}, nil
}

func (f *fakeWalletServer) GetEnergyPrices(ctx context.Context, in *api.EmptyMessage) (*api.PricesResponseMessage, error) {
	f.energyPricesCalls.Add(1)
	if f.EnergyPrices != nil {
		return f.EnergyPrices(ctx, in)
	}
	return &api.PricesResponseMessage{Prices: "1691400000000:410,1691500000000:420"}, nil
}

func (f *fakeWalletServer) GetBandwidthPrices(ctx context.Context, in *api.EmptyMessage) (*api.PricesResponseMessage, error) {
	f.bandwidthPricesCalls.Add(1)
	if f.BandwidthPrices != nil {
		return f.BandwidthPrices(ctx, in)
	}
	return &api.PricesResponseMessage{Prices: "1627279200000:1000"}, nil
}

func (f *fakeWalletServer) GetChainParameters(ctx context.Context, in *api.EmptyMessage) (*core.ChainParameters, error) {
	if f.ChainParameters != nil {
		return f.ChainParameters(ctx, in)
	}
	return &core.ChainParameters{}, nil
}

func (f *fakeWalletServer) GetAccount(ctx context.Context, in *core.Account) (*core.Account, error) {
	if f.Account != nil {
		return f.Account(ctx, in)
	}
	// Default: the queried account exists with zero balance.
	return &core.Account{Address: in.GetAddress()}, nil
}

func (f *fakeWalletServer) BroadcastTransaction(ctx context.Context, in *core.Transaction) (*api.Return, error) {
	f.broadcastCalls.Add(1)
	if f.Broadcast != nil {
		return f.Broadcast(ctx, in)
	}
	return &api.Return{Result: true, Code: api.Return_SUCCESS}, nil
}

func (f *fakeWalletServer) GetTransactionInfoById(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
	f.txInfoCalls.Add(1)
	if f.TxInfo != nil {
		return f.TxInfo(ctx, in)
	}
	// Default: not found (empty info — no Id), the "still unconfirmed" answer.
	return &core.TransactionInfo{}, nil
}

func (f *fakeWalletServer) GetContractInfo(ctx context.Context, in *api.BytesMessage) (*core.SmartContractDataWrapper, error) {
	if f.ContractInfo != nil {
		return f.ContractInfo(ctx, in)
	}
	// Default: a fresh contract — deployed (SmartContract present) but with
	// no state row yet, which the node reports as an absent ContractState
	// (DynamicEnergyOf maps it to zero).
	return &core.SmartContractDataWrapper{SmartContract: &core.SmartContract{}}, nil
}

func (f *fakeWalletServer) GetCanDelegatedMaxSize(ctx context.Context, in *api.CanDelegatedMaxSizeRequestMessage) (*api.CanDelegatedMaxSizeResponseMessage, error) {
	if f.CanDelegateMax != nil {
		return f.CanDelegateMax(ctx, in)
	}
	return &api.CanDelegatedMaxSizeResponseMessage{MaxSize: 0}, nil
}

func (f *fakeWalletServer) GetAvailableUnfreezeCount(ctx context.Context, in *api.GetAvailableUnfreezeCountRequestMessage) (*api.GetAvailableUnfreezeCountResponseMessage, error) {
	if f.UnfreezeCount != nil {
		return f.UnfreezeCount(ctx, in)
	}
	return &api.GetAvailableUnfreezeCountResponseMessage{Count: 32}, nil
}

func (f *fakeWalletServer) GetCanWithdrawUnfreezeAmount(ctx context.Context, in *api.CanWithdrawUnfreezeAmountRequestMessage) (*api.CanWithdrawUnfreezeAmountResponseMessage, error) {
	if f.CanWithdraw != nil {
		return f.CanWithdraw(ctx, in)
	}
	return &api.CanWithdrawUnfreezeAmountResponseMessage{}, nil
}

func (f *fakeWalletServer) GetDelegatedResourceV2(ctx context.Context, in *api.DelegatedResourceMessage) (*api.DelegatedResourceList, error) {
	if f.DelegatedRes != nil {
		return f.DelegatedRes(ctx, in)
	}
	return &api.DelegatedResourceList{}, nil
}

func (f *fakeWalletServer) GetDelegatedResourceAccountIndexV2(ctx context.Context, in *api.BytesMessage) (*core.DelegatedResourceAccountIndex, error) {
	if f.DelegationIndex != nil {
		return f.DelegationIndex(ctx, in)
	}
	return &core.DelegatedResourceAccountIndex{}, nil
}

func (f *fakeWalletServer) GetRewardInfo(ctx context.Context, in *api.BytesMessage) (*api.NumberMessage, error) {
	if f.RewardInfo != nil {
		return f.RewardInfo(ctx, in)
	}
	return &api.NumberMessage{Num: 0}, nil
}

func (f *fakeWalletServer) GetTransactionSignWeight(ctx context.Context, in *core.Transaction) (*api.TransactionSignWeight, error) {
	if f.SignWeight != nil {
		return f.SignWeight(ctx, in)
	}
	return &api.TransactionSignWeight{}, nil
}

func (f *fakeWalletServer) GetTransactionApprovedList(ctx context.Context, in *core.Transaction) (*api.TransactionApprovedList, error) {
	if f.ApprovedList != nil {
		return f.ApprovedList(ctx, in)
	}
	return &api.TransactionApprovedList{}, nil
}

// fakeSolidityServer serves the WalletSolidity service on the same bufconn
// listener, delegating to the shared fake's handlers.
type fakeSolidityServer struct {
	api.UnimplementedWalletSolidityServer
	ws *fakeWalletServer
}

func (s *fakeSolidityServer) GetTransactionInfoById(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
	s.ws.txInfoSolidityCalls.Add(1)
	if s.ws.TxInfoSolidity != nil {
		return s.ws.TxInfoSolidity(ctx, in)
	}
	return &core.TransactionInfo{}, nil
}

// newTxTestClient dials a bufconn-backed gRPC server (Wallet + WalletSolidity)
// with a real rpc.Client, which satisfies rpc.ConnProvider for the builders
// and Broadcast.
func newTxTestClient(t *testing.T, f *fakeWalletServer) *rpc.Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	api.RegisterWalletServer(srv, f)
	api.RegisterWalletSolidityServer(srv, &fakeSolidityServer{ws: f})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = lis.Close()
	})
	c, err := rpc.NewClientWithDialer("passthrough:///bufnet", func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}, rpc.WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("NewClientWithDialer: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// --- canned responses ---

// txID computes the hex txid of a transaction the same way baseTx.ID() does
// (sha256 of raw_data), so the canned ext's Txid matches what the tx layer
// reports.
func txID(raw *core.TransactionRaw) []byte {
	data, err := proto.Marshal(raw)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(data)
	return sum[:]
}

func baseExt(param *core.Transaction_Contract, result *api.Return) *api.TransactionExtention {
	raw := &core.TransactionRaw{
		// Broadcast's pre-flight requires a future expiration; the fake
		// emulates the server-side head+60s default.
		Expiration: time.Now().Add(60 * time.Second).UnixMilli(),
		// FeeLimit 0 lets tests pin the 150_000_000 default floor.
		FeeLimit: 0,
		Contract: []*core.Transaction_Contract{param},
	}
	return &api.TransactionExtention{
		Transaction: &core.Transaction{RawData: raw},
		Txid:        txID(raw),
		Result:      result,
	}
}

func okResult() *api.Return { return &api.Return{Result: true, Code: api.Return_SUCCESS} }

func contractAny(t core.Transaction_Contract_ContractType, msg proto.Message) *core.Transaction_Contract {
	v, err := anypb.New(msg)
	if err != nil {
		panic(err)
	}
	return &core.Transaction_Contract{Type: t, Parameter: v}
}

func transferExt() *api.TransactionExtention {
	return baseExt(contractAny(core.Transaction_Contract_TransferContract, &core.TransferContract{
		OwnerAddress: testFrom.Bytes(),
		ToAddress:    testTo.Bytes(),
		Amount:       1_000_000,
	}), okResult())
}

func triggerExt() *api.TransactionExtention {
	return baseExt(contractAny(core.Transaction_Contract_TriggerSmartContract, &core.TriggerSmartContract{
		OwnerAddress:    testFrom.Bytes(),
		ContractAddress: testTo.Bytes(),
		CallValue:       0,
	}), okResult())
}

// foundInfo builds a TransactionInfo "found on chain" answer echoing the
// requested txid, for Wait/WaitForSolid/reconciliation tests.
func foundInfo(id []byte) *core.TransactionInfo {
	return &core.TransactionInfo{
		Id:              id,
		BlockNumber:     12345,
		BlockTimeStamp:  1700000000000,
		Result:          core.TransactionInfo_SUCESS,
		ContractAddress: []byte{},
	}
}
