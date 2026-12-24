package tx

// Behaviour tests for the builders: reference data comes from two block reads,
// everything else is constructed locally.

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// builtParam decodes the contract parameter of a built transaction.
func builtParam[M proto.Message](t *testing.T, tx Tx, into M) M {
	t.Helper()
	contracts := tx.Transaction().GetRawData().GetContract()
	require.Len(t, contracts, 1)
	require.NoError(t, contracts[0].GetParameter().UnmarshalTo(into))
	return into
}

func TestBuildReferenceBlock(t *testing.T) {
	for _, tc := range []struct {
		head      int64
		wantRef   int64
		wantReads []int64
	}{
		{0, 0, nil},
		{18, 18, nil},
		{19, 0, []int64{0}},
		{20, 1, []int64{1}},
		{70_000_000, 69_999_981, []int64{69_999_981}},
	} {
		// Ahead of the local clock, so expiration must follow the head.
		headMS := time.Now().UnixMilli() + 30_000
		var reads []int64
		cp := newTxTestClient(t, &fakeWalletServer{
			NowBlock: func(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
				return fakeBlock(tc.head, headMS), nil
			},
			BlockByNum: func(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
				reads = append(reads, in.GetNum())
				// A different time: expiration must follow the head.
				return fakeBlock(in.GetNum(), headMS-57_000), nil
			},
		})
		before := time.Now().UnixMilli()
		tx, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
		require.NoError(t, err, "head %d", tc.head)
		after := time.Now().UnixMilli()

		assert.Equal(t, tc.wantReads, reads, "head %d", tc.head)
		raw := tx.Transaction().GetRawData()
		id := fakeBlock(tc.wantRef, 0).GetBlockid()
		assert.Equal(t, id[6:8], raw.GetRefBlockBytes(), "head %d", tc.head)
		assert.Equal(t, id[8:16], raw.GetRefBlockHash(), "head %d", tc.head)
		assert.Equal(t, headMS+60_000, raw.GetExpiration(), "head %d", tc.head)
		assert.GreaterOrEqual(t, raw.GetTimestamp(), before)
		// Monotonic allocation may run a few ms ahead of the wall clock.
		assert.Less(t, raw.GetTimestamp(), after+1000)
		assert.Less(t, raw.GetTimestamp(), raw.GetExpiration())
	}
}

func TestBuildExtensionAndConnection(t *testing.T) {
	f := &fakeWalletServer{}
	cp := newTxTestClient(t, f)
	tx, err := BuildTriggerSmartContract(t.Context(), cp, testFrom, testTo, []byte{1, 2}, 3)
	require.NoError(t, err)

	ext := tx.Extension()
	digest, err := rawDigest(ext.GetTransaction().GetRawData())
	require.NoError(t, err)
	assert.Equal(t, digest, ext.GetTxid())
	assert.True(t, ext.GetResult().GetResult())
	assert.Equal(t, api.Return_SUCCESS, ext.GetResult().GetCode())
	assert.Empty(t, ext.GetTransaction().GetSignature())

	_, err = tx.Simulate(t.Context())
	require.NoError(t, err)
	_, err = tx.EstimateEnergy(t.Context())
	require.NoError(t, err)
	assert.EqualValues(t, 1, f.simulateCalls.Load())
	assert.EqualValues(t, 1, f.estimateCalls.Load())
}

func TestBuildDeployPreservesABIPresence(t *testing.T) {
	cp := newTxTestClient(t, &fakeWalletServer{})
	for name, abi := range map[string]*core.SmartContract_ABI{"nil": nil, "empty": {}} {
		tx, err := BuildDeploy(t.Context(), cp, testFrom, DeployParams{Bytecode: []byte{0x60}, ABI: abi})
		require.NoError(t, err, name)
		got := builtParam(t, tx, &core.CreateSmartContract{})
		assert.Equal(t, abi == nil, got.GetNewContract().GetAbi() == nil, name)
	}
}

func TestBuildRejectsMalformedBlocks(t *testing.T) {
	now := time.Now().UnixMilli()
	cases := map[string]func(b *api.BlockExtention){
		"empty response":  func(b *api.BlockExtention) { b.Blockid, b.BlockHeader = nil, nil },
		"no header":       func(b *api.BlockExtention) { b.BlockHeader = nil },
		"no header raw":   func(b *api.BlockExtention) { b.BlockHeader.RawData = nil },
		"short id":        func(b *api.BlockExtention) { b.Blockid = b.Blockid[:31] },
		"long id":         func(b *api.BlockExtention) { b.Blockid = append(b.Blockid, 0) },
		"id/number clash": func(b *api.BlockExtention) { b.Blockid[7]++ },
		"negative number": func(b *api.BlockExtention) {
			*b = *fakeBlock(-1, b.GetBlockHeader().GetRawData().GetTimestamp())
		},
	}
	for name, corrupt := range cases {
		for _, which := range []string{"head", "reference"} {
			t.Run(which+"/"+name, func(t *testing.T) {
				cp := newTxTestClient(t, &fakeWalletServer{
					NowBlock: func(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
						b := fakeBlock(1000, now)
						if which == "head" {
							corrupt(b)
						}
						return b, nil
					},
					BlockByNum: func(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
						b := fakeBlock(in.GetNum(), now)
						if which == "reference" {
							corrupt(b)
						}
						return b, nil
					},
				})
				tx, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
				assert.Nil(t, tx)
				assert.True(t, tron.HasCode(err, tron.CodeRPCMethodFailed), "err = %v", err)
			})
		}
	}
	t.Run("reference number differs from the request", func(t *testing.T) {
		cp := newTxTestClient(t, &fakeWalletServer{
			BlockByNum: func(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
				return fakeBlock(in.GetNum()+1, now), nil
			},
		})
		_, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
		assert.True(t, tron.HasCode(err, tron.CodeRPCMethodFailed), "err = %v", err)
	})
}

func TestBuildBlockReadErrors(t *testing.T) {
	deadline := status.Error(codes.DeadlineExceeded, "fake deadline")
	for name, f := range map[string]*fakeWalletServer{
		"head": {NowBlock: func(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
			return nil, deadline
		}},
		"reference": {BlockByNum: func(context.Context, *api.NumberMessage) (*api.BlockExtention, error) {
			return nil, deadline
		}},
	} {
		_, err := BuildTransfer(t.Context(), newTxTestClient(t, f), testFrom, testTo, 1)
		assert.True(t, tron.HasCode(err, tron.CodeChainTimeout), "%s: err = %v", name, err)
	}
	_, err := BuildTransfer(t.Context(), nil, testFrom, testTo, 1)
	assert.True(t, tron.HasCode(err, tron.CodeChainConnection), "err = %v", err)
}

func TestBuildTimes(t *testing.T) {
	const now = int64(1_800_000_000_000)
	const five = int64(5 * 60 * 1000)
	for _, tc := range []struct {
		name string
		head int64
		want tron.Code // "" = success
	}{
		{"current", now, ""},
		{"5m ahead", now + five, ""},
		{"over 5m ahead", now + five + 1, tron.CodeRPCMethodFailed},
		{"1ms before expiry", now - 59_999, ""},
		{"stale head", now - 60_000, ""},
		{"5m behind", now - five, ""},
		{"over 5m behind", now - five - 1, tron.CodeRPCMethodFailed},
		{"min int", math.MinInt64, tron.CodeRPCMethodFailed},
		{"max int", math.MaxInt64, tron.CodeRPCMethodFailed},
	} {
		var clock monotonicClock
		ts, exp, err := buildTimes("op", &clock, tc.head, now)
		if tc.want != "" {
			assert.True(t, tron.HasCode(err, tc.want), "%s: err = %v", tc.name, err)
			assert.Zero(t, clock.last.Load(), "%s: a failed build must not advance the clock", tc.name)
			continue
		}
		require.NoError(t, err, tc.name)
		assert.Equal(t, now, ts, tc.name)
		assert.Equal(t, max(tc.head, now)+60_000, exp, tc.name)
	}
}

func TestMonotonicClock(t *testing.T) {
	var clock monotonicClock
	assert.EqualValues(t, 100, clock.next(100))
	assert.EqualValues(t, 101, clock.next(100))
	assert.EqualValues(t, 102, clock.next(50))
	assert.EqualValues(t, 500, clock.next(500))
	// A step back after a forward jump follows the wall clock again.
	assert.EqualValues(t, 1_000_000, clock.next(1_000_000))
	assert.EqualValues(t, 500, clock.next(500))
}

func TestConcurrentIdenticalBuildsHaveDistinctIDs(t *testing.T) {
	head := fakeBlock(1000, time.Now().UnixMilli())
	cp := newTxTestClient(t, &fakeWalletServer{
		NowBlock: func(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) { return head, nil },
	})
	const n = 100
	ids := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			tx, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
			if assert.NoError(t, err) {
				ids[i] = tx.ID()
			}
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, id := range ids {
		assert.False(t, seen[id], "duplicate txid %s", id)
		seen[id] = true
	}
}

// A marshalling failure inside the shared constructor names the builder.
func TestBuildMarshalFailureNamesBuilder(t *testing.T) {
	cp := newTxTestClient(t, &fakeWalletServer{})
	_, err := BuildDeploy(t.Context(), cp, testFrom, DeployParams{Bytecode: []byte{0x60}, Name: "bad\xff"})
	var te *tron.Error
	require.ErrorAs(t, err, &te)
	assert.Equal(t, tron.CodeTxInvalidArgument, te.Code)
	assert.Equal(t, "tx.BuildDeploy", te.Op)
}
