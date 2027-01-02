package scan

import (
	"context"
	"encoding/hex"
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

func scanFake(t *testing.T, f *fakeSolidity) (BlockRef, []Transfer, error) {
	t.Helper()
	return Transfers(context.Background(), newClient(t, f), testNumber, []tron.Address{token})
}

func TestTransfers(t *testing.T) {
	ref, got, err := scanFake(t, validFake())
	require.NoError(t, err)
	assert.Equal(t, BlockRef{
		Number:   testNumber,
		ID:       hex.EncodeToString(blockID(testNumber)),
		ParentID: hex.EncodeToString(blockID(testNumber - 1)),
		Time:     time.UnixMilli(testMillis),
	}, ref)
	assert.Equal(t, []Transfer{
		{TxID: hex.EncodeToString(id32(1)), Contract: token, From: alice, To: bob, Amount: big.NewInt(5)},
		{TxID: hex.EncodeToString(id32(2)), Contract: token, From: bob, To: alice, Amount: big.NewInt(7)},
	}, got)
}

func TestTransfersFollowBlockOrderWhenInfosDiffer(t *testing.T) {
	f := validFake()
	f.infos[0], f.infos[1] = f.infos[1], f.infos[0]
	_, got, err := scanFake(t, f)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, hex.EncodeToString(id32(1)), got[0].TxID)
	assert.Equal(t, big.NewInt(5), got[0].Amount)
}

func TestEmptyBlockIsAValidResult(t *testing.T) {
	f := validFake()
	f.block.Transactions, f.infos = nil, nil
	ref, got, err := scanFake(t, f)
	require.NoError(t, err)
	assert.Equal(t, uint64(testNumber), ref.Number)
	assert.Empty(t, got)
}

func TestLogMatching(t *testing.T) {
	maxU256 := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
	zero := addr(0)
	cases := map[string]struct {
		mutate func(*core.TransactionInfo_Log)
		amount *big.Int // nil: the log is not a transfer
		from   tron.Address
	}{
		"20-byte log address":  {mutate: func(*core.TransactionInfo_Log) {}, amount: big.NewInt(5), from: alice},
		"21-byte log address":  {mutate: func(l *core.TransactionInfo_Log) { l.Address = token.Bytes() }, amount: big.NewInt(5), from: alice},
		"21 bytes, bad prefix": {mutate: func(l *core.TransactionInfo_Log) { l.Address = append([]byte{0x42}, l.Address...) }},
		"other contract":       {mutate: func(l *core.TransactionInfo_Log) { l.Address = other.Bytes()[1:] }},
		"short address":        {mutate: func(l *core.TransactionInfo_Log) { l.Address = l.Address[1:] }},
		"other topic0":         {mutate: func(l *core.TransactionInfo_Log) { l.Topics[0] = id32(9) }},
		"two topics":           {mutate: func(l *core.TransactionInfo_Log) { l.Topics = l.Topics[:2] }},
		"four topics":          {mutate: func(l *core.TransactionInfo_Log) { l.Topics = append(l.Topics, id32(0)) }},
		"no topics":            {mutate: func(l *core.TransactionInfo_Log) { l.Topics = nil }},
		"short data":           {mutate: func(l *core.TransactionInfo_Log) { l.Data = l.Data[1:] }},
		"long data":            {mutate: func(l *core.TransactionInfo_Log) { l.Data = append(l.Data, 0) }},
		"short from topic":     {mutate: func(l *core.TransactionInfo_Log) { l.Topics[1] = l.Topics[1][1:] }},
		"dirty from topic":     {mutate: func(l *core.TransactionInfo_Log) { l.Topics[1][0] = 1 }},
		"dirty to topic":       {mutate: func(l *core.TransactionInfo_Log) { l.Topics[2][10] = 0x41 }},
		"byte 11 not 0x41":     {mutate: func(l *core.TransactionInfo_Log) { l.Topics[2][11] = 0x42 }},
		"byte 11 is 0x41":      {mutate: func(l *core.TransactionInfo_Log) { l.Topics[1][11], l.Topics[2][11] = 0x41, 0x41 }, amount: big.NewInt(5), from: alice},
		"zero value":           {mutate: func(l *core.TransactionInfo_Log) { l.Data = word(new(big.Int)) }, amount: new(big.Int), from: alice},
		"max uint256":          {mutate: func(l *core.TransactionInfo_Log) { l.Data = word(maxU256) }, amount: maxU256, from: alice},
		"mint":                 {mutate: func(l *core.TransactionInfo_Log) { l.Topics[1] = make([]byte, 32) }, amount: big.NewInt(5), from: zero},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := validFake()
			f.block.Transactions, f.infos = f.block.Transactions[:1], f.infos[:1]
			tc.mutate(f.infos[0].Log[0])
			_, got, err := scanFake(t, f)
			require.NoError(t, err)
			if tc.amount == nil {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Zero(t, tc.amount.Cmp(got[0].Amount), "amount %s", got[0].Amount)
			assert.Equal(t, tc.from, got[0].From)
			assert.Equal(t, bob, got[0].To)
			assert.Equal(t, token, got[0].Contract)
		})
	}
}

// LogIndex counts every log of the transaction, matched or not.
func TestLogIndexIsThePositionInTheTxLogList(t *testing.T) {
	f := validFake()
	f.infos[0].Log = []*core.TransactionInfo_Log{
		transferLog(other, alice, bob, 1),
		transferLog(token, alice, bob, 2),
		{Address: token.Bytes()[1:]},
		transferLog(token, alice, bob, 3),
	}
	_, got, err := scanFake(t, f)
	require.NoError(t, err)
	require.Len(t, got, 3)
	assert.Equal(t, []uint32{1, 3, 0}, []uint32{got[0].LogIndex, got[1].LogIndex, got[2].LogIndex})
}

// Each success signal is flipped alone: the transaction is excluded and the
// good one in the same block is still returned.
func TestFailedTransactionsAreExcluded(t *testing.T) {
	type mutation func(*core.Transaction_Result, *core.TransactionInfo)
	excluded := map[string]mutation{
		"block ret failed": func(r *core.Transaction_Result, _ *core.TransactionInfo) { r.Ret = core.Transaction_Result_FAILED },
		"block contractRet revert": func(r *core.Transaction_Result, _ *core.TransactionInfo) {
			r.ContractRet = core.Transaction_Result_REVERT
		},
		"info failed": func(_ *core.Transaction_Result, i *core.TransactionInfo) { i.Result = core.TransactionInfo_FAILED },
		"receipt revert": func(_ *core.Transaction_Result, i *core.TransactionInfo) {
			i.Receipt.Result = core.Transaction_Result_REVERT
		},
		"receipt out of energy": func(_ *core.Transaction_Result, i *core.TransactionInfo) {
			i.Receipt.Result = core.Transaction_Result_OUT_OF_ENERGY
		},
	}
	for name, mutate := range excluded {
		t.Run(name, func(t *testing.T) {
			f := validFake()
			mutate(f.block.Transactions[0].Transaction.Ret[0], f.infos[0])
			_, got, err := scanFake(t, f)
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, hex.EncodeToString(id32(2)), got[0].TxID)
		})
	}
}

func TestSuccessSignalsThatMayBeAbsentOrDefault(t *testing.T) {
	f := validFake()
	f.block.Transactions[0].Transaction = nil
	f.block.Transactions[1].Transaction.Ret[0].ContractRet = core.Transaction_Result_DEFAULT
	f.infos[0].Receipt = nil
	f.infos[1].Receipt.Result = core.Transaction_Result_DEFAULT
	_, got, err := scanFake(t, f)
	require.NoError(t, err)
	assert.Len(t, got, 2)
}

func assertFailsClosed(t *testing.T, ref BlockRef, got []Transfer, err error, code tron.Code) {
	t.Helper()
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, code), "want %s, got %v", code, err)
	assert.Equal(t, BlockRef{}, ref)
	assert.Nil(t, got)
}

func TestInconsistentDataFailsClosed(t *testing.T) {
	cases := map[string]func(*fakeSolidity){
		"block not available": func(f *fakeSolidity) { f.block = &api.BlockExtention{} },
		"no header":           func(f *fakeSolidity) { f.block.BlockHeader = nil },
		"no header raw data":  func(f *fakeSolidity) { f.block.BlockHeader.RawData = nil },
		"no block id":         func(f *fakeSolidity) { f.block.Blockid = nil },
		"short block id":      func(f *fakeSolidity) { f.block.Blockid = f.block.Blockid[:31] },
		"id for another number": func(f *fakeSolidity) {
			f.block.Blockid = blockID(testNumber + 1)
		},
		"no parent id": func(f *fakeSolidity) { f.block.BlockHeader.RawData.ParentHash = nil },
		"another block returned": func(f *fakeSolidity) {
			f.block.Blockid = blockID(testNumber + 1)
			f.block.BlockHeader.RawData.Number = testNumber + 1
		},
		"negative number":     func(f *fakeSolidity) { f.block.BlockHeader.RawData.Number = -1 },
		"tx without info":     func(f *fakeSolidity) { f.infos = f.infos[:1] },
		"no infos at all":     func(f *fakeSolidity) { f.infos = nil },
		"info without tx":     func(f *fakeSolidity) { f.infos = append(f.infos, txInfo(3)) },
		"info in empty block": func(f *fakeSolidity) { f.block.Transactions = nil },
		"info for another tx": func(f *fakeSolidity) { f.infos[1].Id = id32(3) },
		"duplicate info id":   func(f *fakeSolidity) { f.infos[1].Id = id32(1) },
		"duplicate tx id":     func(f *fakeSolidity) { f.block.Transactions[1].Txid = id32(1) },
		"duplicate on both sides": func(f *fakeSolidity) {
			f.block.Transactions[1].Txid = id32(1)
			f.infos[1].Id = id32(1)
		},
		"missing tx id": func(f *fakeSolidity) {
			f.block.Transactions[1].Txid = nil
			f.infos[1].Id = nil
		},
		"info block number mismatch": func(f *fakeSolidity) { f.infos[1].BlockNumber = testNumber + 1 },
		"info block time mismatch":   func(f *fakeSolidity) { f.infos[1].BlockTimeStamp = testMillis + 3000 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := validFake()
			mutate(f)
			ref, got, err := scanFake(t, f)
			assertFailsClosed(t, ref, got, err, tron.CodeChainUnavailable)
			assert.Equal(t, tron.ActionRetry, tron.ErrorOf(err).Action())
		})
	}
}

func TestTransportErrorsFailClosed(t *testing.T) {
	down := status.Error(codes.Unavailable, "down")
	for name, mutate := range map[string]func(*fakeSolidity){
		"block read": func(f *fakeSolidity) { f.blockErr = down },
		"info read":  func(f *fakeSolidity) { f.infosErr = down },
	} {
		t.Run(name, func(t *testing.T) {
			f := validFake()
			mutate(f)
			ref, got, err := scanFake(t, f)
			assertFailsClosed(t, ref, got, err, tron.CodeChainUnavailable)
		})
	}
}

func TestInvalidArgumentsMakeNoCall(t *testing.T) {
	cases := map[string]struct {
		number    uint64
		contracts []tron.Address
	}{
		"nil allowlist":    {number: testNumber},
		"empty allowlist":  {number: testNumber, contracts: []tron.Address{}},
		"unset address":    {number: testNumber, contracts: []tron.Address{token, {}}},
		"number too large": {number: math.MaxInt64 + 1, contracts: []tron.Address{token}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := validFake()
			ref, got, err := Transfers(context.Background(), newClient(t, f), tc.number, tc.contracts)
			assertFailsClosed(t, ref, got, err, tron.CodeTxInvalidArgument)
			assert.Zero(t, f.calls.Load())
		})
	}
}

func TestNilConnProvider(t *testing.T) {
	ref, got, err := Transfers(context.Background(), nil, testNumber, []tron.Address{token})
	assertFailsClosed(t, ref, got, err, tron.CodeChainConnection)
	_, err = SolidHead(context.Background(), nil)
	assert.True(t, tron.HasCode(err, tron.CodeChainConnection), "%v", err)
}

func TestSolidHead(t *testing.T) {
	n, err := SolidHead(context.Background(), newClient(t, validFake()))
	require.NoError(t, err)
	assert.Equal(t, uint64(testNumber), n)
}

func TestSolidHeadFailsClosed(t *testing.T) {
	cases := map[string]struct {
		mutate func(*fakeSolidity)
	}{
		"empty block": {func(f *fakeSolidity) { f.block = &api.BlockExtention{} }},
		"no header":   {func(f *fakeSolidity) { f.block.BlockHeader = nil }},
		"no block id": {func(f *fakeSolidity) { f.block.Blockid = nil }},
		"id mismatch": {func(f *fakeSolidity) { f.block.Blockid = blockID(1) }},
		"rpc is down": {func(f *fakeSolidity) { f.headErr = status.Error(codes.Unavailable, "down") }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := validFake()
			tc.mutate(f)
			n, err := SolidHead(context.Background(), newClient(t, f))
			assert.True(t, tron.HasCode(err, tron.CodeChainUnavailable), "%v", err)
			assert.Zero(t, n)
		})
	}
}

func TestLogsReturnsAllowlistedLogsOfSuccessfulTransactions(t *testing.T) {
	f := validFake()
	// A non-transfer log from the token, a transfer from another contract,
	// and a log in a failed transaction: only the first two token logs of
	// successful transactions come back, raw.
	f.infos[0].Log = append(f.infos[0].Log, &core.TransactionInfo_Log{
		Address: token.Bytes()[1:], Topics: [][]byte{id32(9)}, Data: []byte{1, 2, 3},
	})
	f.infos[0].Log = append(f.infos[0].Log, transferLog(other, alice, bob, 9))
	f.infos[1].Result = core.TransactionInfo_FAILED
	ref, got, err := Logs(context.Background(), newClient(t, f), testNumber, []tron.Address{token})
	require.NoError(t, err)
	assert.Equal(t, uint64(testNumber), ref.Number)
	require.Len(t, got, 2)
	assert.Equal(t, hex.EncodeToString(id32(1)), got[0].TxID)
	assert.Equal(t, uint32(0), got[0].LogIndex)
	assert.Equal(t, token, got[0].Contract)
	assert.Len(t, got[0].Topics, 3)
	assert.Equal(t, []byte{1, 2, 3}, got[1].Data)
	assert.Equal(t, uint32(1), got[1].LogIndex)
}

func TestLogsFailsClosedLikeTransfers(t *testing.T) {
	f := validFake()
	f.infos = f.infos[:1]
	ref, got, err := Logs(context.Background(), newClient(t, f), testNumber, []tron.Address{token})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeChainUnavailable), "%v", err)
	assert.Equal(t, BlockRef{}, ref)
	assert.Nil(t, got)

	_, _, err = Logs(context.Background(), nil, testNumber, []tron.Address{token})
	assert.True(t, tron.HasCode(err, tron.CodeChainConnection), "%v", err)
}
