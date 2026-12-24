package token

import (
	"context"
	"encoding/binary"
	"errors"
	"math/big"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/sha3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// --- the bufconn fake: a TRC-20-shaped wallet server ---
// (same shape as contract/fakes_test.go; rpc's fake is unexported and not
// importable from here, so the pattern is mirrored).

// fakeOnChainABI is the ABI the fake contract publishes on-chain.
const fakeOnChainABI = `[
  {"type":"function","name":"decimals","stateMutability":"view",
   "inputs":[],"outputs":[{"name":"","type":"uint8"}]},
  {"type":"function","name":"balanceOf","stateMutability":"view",
   "inputs":[{"name":"owner","type":"address"}],
   "outputs":[{"name":"","type":"uint256"}]},
  {"type":"function","name":"transfer","stateMutability":"nonpayable",
   "inputs":[{"name":"to","type":"address"},{"name":"amount","type":"uint256"}],
   "outputs":[{"name":"","type":"bool"}]}
]`

// fakeTRC20Wallet answers TriggerConstantContract/TriggerContract/GetContract
// for the token tests. headReads counts how many times the tx builder's
// RPC fired (Invoke's build step).
type fakeTRC20Wallet struct {
	api.UnimplementedWalletServer

	TriggerConstant func(ctx context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error)
	GetContractFn   func(ctx context.Context, in *api.BytesMessage) (*core.SmartContract, error)

	triggerConstantCalls int32
	headReads            int32 // builds, by their head block read
}

func (f *fakeTRC20Wallet) TriggerConstantContract(ctx context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error) {
	f.triggerConstantCalls++
	if f.TriggerConstant != nil {
		return f.TriggerConstant(ctx, in)
	}
	return okExt(), nil
}

func (f *fakeTRC20Wallet) GetContract(ctx context.Context, in *api.BytesMessage) (*core.SmartContract, error) {
	if f.GetContractFn != nil {
		return f.GetContractFn(ctx, in)
	}
	return &core.SmartContract{Abi: mustPbABI(fakeOnChainABI)}, nil
}

func okExt() *api.TransactionExtention {
	return &api.TransactionExtention{Result: &api.Return{Result: true, Code: api.Return_SUCCESS}}
}

// mustSelector is keccak256(sig)[:4], the dispatch key the fakes use.
func mustSelector(sig string) []byte {
	h := sha3.NewLegacyKeccak256()
	h.Write([]byte(sig))
	return h.Sum(nil)[:4]
}

func mustPbABI(jsonABI string) *core.SmartContract_ABI {
	abi := &core.SmartContract_ABI{}
	abi.Entrys = append(abi.Entrys,
		&core.SmartContract_ABI_Entry{Name: "decimals", Type: core.SmartContract_ABI_Entry_Function},
		&core.SmartContract_ABI_Entry{Name: "balanceOf", Type: core.SmartContract_ABI_Entry_Function},
		&core.SmartContract_ABI_Entry{Name: "transfer", Type: core.SmartContract_ABI_Entry_Function},
	)
	return abi
}

func newTokenTestClient(t *testing.T, f *fakeTRC20Wallet) *rpc.Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	api.RegisterWalletServer(srv, f)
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

// mustAddr builds a valid 0x41-prefixed address with the given filler byte.
func mustAddr(fill byte) tron.Address {
	b := make([]byte, 21)
	b[0] = 0x41
	for i := 1; i < 21; i++ {
		b[i] = fill
	}
	a, err := tron.AddressFromBytes(b)
	if err != nil {
		panic(err)
	}
	return a
}

// abiWord encodes one uint256 word.
func abiWord(v int64) []byte {
	out := make([]byte, 32)
	new(big.Int).SetInt64(v).FillBytes(out)
	return out
}

// testContract is the address the fake token lives at.
var testContract = mustAddr(0x99)

// newTestHandle builds a Handle against a fresh fake with 6 decimals.
func newTestHandle(t *testing.T) (*Handle, *fakeTRC20Wallet) {
	t.Helper()
	f := &fakeTRC20Wallet{
		TriggerConstant: func(ctx context.Context, in *core.TriggerSmartContract) (*api.TransactionExtention, error) {
			ext := okExt()
			switch string(in.GetData()[:4]) {
			case string(mustSelector("decimals()")):
				ext.ConstantResult = [][]byte{abiWord(6)}
			case string(mustSelector("balanceOf(address)")):
				ext.ConstantResult = [][]byte{abiWord(777)}
			}
			return ext, nil
		},
	}
	h, err := New(context.Background(), newTokenTestClient(t, f), testContract)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return h, f
}

// asTronError wraps errors.As for *tron.Error.
func asTronError(err error, target **tron.Error) bool { return errors.As(err, target) }

// The builders' two block reads answer a coherent current block.
func (f *fakeTRC20Wallet) GetNowBlock2(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
	f.headReads++
	return currentBlock(1000), nil
}

func (f *fakeTRC20Wallet) GetBlockByNum2(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
	return currentBlock(in.GetNum()), nil
}

// currentBlock is a well-formed block: the id starts with the big-endian
// number and the timestamp is now.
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
