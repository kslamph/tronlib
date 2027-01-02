package shielded

// Bufconn fake for the shielded tests: one server serving both the Wallet
// service (constant calls at head, the builders' block reads) and the
// WalletSolidity service (the solidified block scan). The two services'
// block reads are told apart by block number: the solidified test block is
// solidNumber, every other number answers as a current head block.

import (
	"context"
	"encoding/binary"
	"math/big"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

const (
	solidNumber = 5555
	solidMillis = int64(1_700_000_100_000)
	headNumber  = int64(1000)
)

var (
	selScalingFactor = crypto.Keccak256([]byte("scalingFactor()"))[:4]
	selLeafCount     = crypto.Keccak256([]byte("leafCount()"))[:4]
	selGetPath       = crypto.Keccak256([]byte("getPath(uint256)"))[:4]
	selNullifiers    = crypto.Keccak256([]byte("nullifiers(bytes32)"))[:4]
)

// fakeServer holds the programmed behaviour; walletFake and solidityFake
// below expose it on the two services (embedding both Unimplemented servers
// in one struct would leave their shared method names ambiguous).
type fakeServer struct {

	// Constant-call programs; a nil raw answers the canned word.
	scalingRaw   []byte
	scalingErr   error
	leafCountRaw []byte
	leafCountErr error
	pathRaw      []byte
	pathErr      error
	nullifierRaw []byte
	nullifierErr error
	nullified    map[string]bool // hex nullifier -> spent

	// Solidified block programs.
	block    *api.BlockExtention
	infos    []*core.TransactionInfo
	blockErr error
	infosErr error

	mu       sync.Mutex
	callData [][]byte // calldata of every constant call, in order
}

func wordOf(v *big.Int) []byte { return v.FillBytes(make([]byte, 32)) }

func defaultPathRaw() []byte {
	raw := make([]byte, 0, 1056)
	raw = append(raw, fill32(0xaa)...)
	for i := 0; i < 32; i++ {
		raw = append(raw, fill32(byte(i))...) // root-first siblings
	}
	return raw
}

func fill32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func (f *fakeServer) triggerConstant(_ context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error) {
	data := append([]byte(nil), in.GetData()...)
	f.mu.Lock()
	f.callData = append(f.callData, data)
	f.mu.Unlock()
	if len(data) < 4 {
		return nil, status.Error(codes.InvalidArgument, "short calldata")
	}
	var raw []byte
	var err error
	switch {
	case equalBytes(data[:4], selScalingFactor):
		raw, err = f.scalingRaw, f.scalingErr
		if raw == nil && err == nil {
			raw = wordOf(big.NewInt(10))
		}
	case equalBytes(data[:4], selLeafCount):
		raw, err = f.leafCountRaw, f.leafCountErr
		if raw == nil && err == nil {
			raw = wordOf(big.NewInt(42))
		}
	case equalBytes(data[:4], selGetPath):
		raw, err = f.pathRaw, f.pathErr
		if raw == nil && err == nil {
			raw = defaultPathRaw()
		}
	case equalBytes(data[:4], selNullifiers):
		if f.nullifierErr != nil {
			err = f.nullifierErr
		} else if f.nullifierRaw != nil {
			raw = f.nullifierRaw
		} else if len(data) == 36 && f.nullified[string(data[4:36])] {
			raw = wordOf(big.NewInt(1))
		} else {
			raw = wordOf(big.NewInt(0))
		}
	default:
		return nil, status.Error(codes.Unimplemented, "unknown selector")
	}
	if err != nil {
		return nil, err
	}
	return &api.TransactionExtention{
		ConstantResult: [][]byte{raw},
		Result:         &api.Return{Result: true, Code: api.Return_SUCCESS},
	}, nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// captured returns copies of the constant-call calldata seen so far.
func (f *fakeServer) captured() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]byte, len(f.callData))
	for i, d := range f.callData {
		out[i] = append([]byte(nil), d...)
	}
	return out
}

func headBlock(number int64) *api.BlockExtention {
	id := fill32(0xab)
	binary.BigEndian.PutUint64(id, uint64(number))
	return &api.BlockExtention{
		Blockid:     id,
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: number, Timestamp: time.Now().UnixMilli()}},
	}
}

func (f *fakeServer) nowBlock(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
	return headBlock(headNumber), nil
}

func (f *fakeServer) blockByNum(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
	if in.GetNum() == solidNumber {
		return f.block, f.blockErr
	}
	return headBlock(in.GetNum()), nil
}

func (f *fakeServer) transactionInfoByBlockNum(context.Context, *api.NumberMessage) (*api.TransactionInfoList, error) {
	return &api.TransactionInfoList{TransactionInfo: f.infos}, f.infosErr
}

type walletFake struct {
	api.UnimplementedWalletServer
	f *fakeServer
}

func (w walletFake) TriggerConstantContract(ctx context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error) {
	return w.f.triggerConstant(ctx, in)
}

func (w walletFake) GetNowBlock2(ctx context.Context, in *api.EmptyMessage) (*api.BlockExtention, error) {
	return w.f.nowBlock(ctx, in)
}

func (w walletFake) GetBlockByNum2(ctx context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
	return w.f.blockByNum(ctx, in)
}

type solidityFake struct {
	api.UnimplementedWalletSolidityServer
	f *fakeServer
}

func (s solidityFake) GetNowBlock2(ctx context.Context, in *api.EmptyMessage) (*api.BlockExtention, error) {
	return s.f.nowBlock(ctx, in)
}

func (s solidityFake) GetBlockByNum2(ctx context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
	return s.f.blockByNum(ctx, in)
}

func (s solidityFake) GetTransactionInfoByBlockNum(ctx context.Context, in *api.NumberMessage) (*api.TransactionInfoList, error) {
	return s.f.transactionInfoByBlockNum(ctx, in)
}

func newClient(t *testing.T, f *fakeServer) *rpc.Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	api.RegisterWalletServer(srv, walletFake{f: f})
	api.RegisterWalletSolidityServer(srv, solidityFake{f: f})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })
	c, err := rpc.NewClientWithDialer("passthrough:///bufnet", func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}, rpc.WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("NewClientWithDialer: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// addrOf builds a valid tron.Address filled with b after the 0x41 prefix.
func addrOf(b byte) tron.Address {
	raw := make([]byte, 21)
	raw[0] = 0x41
	for i := 1; i < 21; i++ {
		raw[i] = b
	}
	a, err := tron.AddressFromBytes(raw)
	if err != nil {
		panic(err)
	}
	return a
}

var (
	otherContract = addrOf(0x22)
	ownerAddr     = addrOf(0x77)
)

// solidBlockTx and solidInfo build one consistent transaction of the
// solidified test block.
func solidBlockTx(id byte) *api.TransactionExtention {
	return &api.TransactionExtention{
		Txid: fill32(id),
		Transaction: &core.Transaction{Ret: []*core.Transaction_Result{{
			Ret:         core.Transaction_Result_SUCESS,
			ContractRet: core.Transaction_Result_SUCCESS,
		}}},
	}
}

func solidInfo(id byte, logs ...*core.TransactionInfo_Log) *core.TransactionInfo {
	return &core.TransactionInfo{
		Id:             fill32(id),
		BlockNumber:    solidNumber,
		BlockTimeStamp: solidMillis,
		Receipt:        &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS},
		Log:            logs,
	}
}

func solidBlock(txs ...*api.TransactionExtention) *api.BlockExtention {
	return &api.BlockExtention{
		Blockid: blockID(solidNumber),
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Number: solidNumber, Timestamp: solidMillis, ParentHash: blockID(solidNumber - 1),
		}},
		Transactions: txs,
	}
}

func blockID(n int64) []byte {
	id := fill32(0xee)
	binary.BigEndian.PutUint64(id, uint64(n))
	return id
}
