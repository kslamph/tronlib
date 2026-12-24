package scan

// Bufconn fake for the scanner. It registers ONLY the WalletSolidity
// service, so any read that strays to the Wallet (head-state) service fails.

import (
	"context"
	"encoding/binary"
	"math/big"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

const (
	testNumber = 1000
	testMillis = int64(1_700_000_003_000)
)

type fakeSolidity struct {
	api.UnimplementedWalletSolidityServer

	block *api.BlockExtention
	infos []*core.TransactionInfo

	blockErr, infosErr, headErr error

	calls atomic.Int32
}

func (f *fakeSolidity) GetNowBlock2(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
	f.calls.Add(1)
	return f.block, f.headErr
}

func (f *fakeSolidity) GetBlockByNum2(context.Context, *api.NumberMessage) (*api.BlockExtention, error) {
	f.calls.Add(1)
	return f.block, f.blockErr
}

func (f *fakeSolidity) GetTransactionInfoByBlockNum(context.Context, *api.NumberMessage) (*api.TransactionInfoList, error) {
	f.calls.Add(1)
	return &api.TransactionInfoList{TransactionInfo: f.infos}, f.infosErr
}

func newClient(t *testing.T, f *fakeSolidity) *rpc.Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	api.RegisterWalletSolidityServer(srv, f)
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

func addr(fill byte) tron.Address {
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

var (
	token = addr(0x11)
	other = addr(0x22)
	alice = addr(0x33)
	bob   = addr(0x44)
)

func id32(fill byte) []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = fill
	}
	return b
}

func blockID(n uint64) []byte {
	b := id32(0xee)
	binary.BigEndian.PutUint64(b, n)
	return b
}

func topicOf(a tron.Address) []byte {
	b := make([]byte, 32)
	copy(b[12:], a.Bytes()[1:])
	return b
}

func word(v *big.Int) []byte {
	return v.FillBytes(make([]byte, 32))
}

func transferLog(contract tron.Address, from, to tron.Address, amount int64) *core.TransactionInfo_Log {
	return &core.TransactionInfo_Log{
		Address: contract.Bytes()[1:],
		Topics:  [][]byte{crypto.Keccak256([]byte("Transfer(address,address,uint256)")), topicOf(from), topicOf(to)},
		Data:    word(big.NewInt(amount)),
	}
}

func blockTx(id byte) *api.TransactionExtention {
	return &api.TransactionExtention{
		Txid: id32(id),
		Transaction: &core.Transaction{Ret: []*core.Transaction_Result{{
			Ret:         core.Transaction_Result_SUCESS,
			ContractRet: core.Transaction_Result_SUCCESS,
		}}},
	}
}

func txInfo(id byte, logs ...*core.TransactionInfo_Log) *core.TransactionInfo {
	return &core.TransactionInfo{
		Id:             id32(id),
		BlockNumber:    testNumber,
		BlockTimeStamp: testMillis,
		Receipt:        &core.ResourceReceipt{Result: core.Transaction_Result_SUCCESS},
		Log:            logs,
	}
}

// validFake is a consistent two-transaction block, each moving the token.
func validFake() *fakeSolidity {
	return &fakeSolidity{
		block: &api.BlockExtention{
			Blockid: blockID(testNumber),
			BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
				Number: testNumber, Timestamp: testMillis, ParentHash: blockID(testNumber - 1),
			}},
			Transactions: []*api.TransactionExtention{blockTx(1), blockTx(2)},
		},
		infos: []*core.TransactionInfo{
			txInfo(1, transferLog(token, alice, bob, 5)),
			txInfo(2, transferLog(token, bob, alice, 7)),
		},
	}
}
