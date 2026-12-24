package tx

import (
	"context"
	"encoding/binary"
	"errors"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// The Build* functions construct transactions locally (see local.go). The node
// supplies only the reference data, through two block reads.

const (
	// refBlockDepth is how far behind the head the TAPOS reference block sits.
	refBlockDepth = 19
	// expirationWindow is added to the later of the head block time and the
	// local clock.
	expirationWindow = 60 * time.Second
	// maxClockSkew is the largest tolerated distance between the head block
	// time and the local clock.
	maxClockSkew = 5 * time.Minute
)

// buildClock keeps transaction timestamps unique across the process.
var buildClock monotonicClock

// clockMaxLead is how far the handed-out timestamps may run ahead of the wall
// clock before they are taken to be left over from a clock step.
const clockMaxLead = int64(1000)

// monotonicClock hands out strictly increasing millisecond timestamps, so two
// identical requests never produce the same txid.
type monotonicClock struct{ last atomic.Int64 }

// next returns max(nowMS, previous+1). If the wall clock has stepped back by
// more than clockMaxLead it follows the wall clock again, so one forward jump
// cannot push every later timestamp into the future.
func (c *monotonicClock) next(nowMS int64) int64 {
	for {
		last := c.last.Load()
		ts := nowMS
		if last >= nowMS && last-nowMS < clockMaxLead {
			ts = last + 1
		}
		if c.last.CompareAndSwap(last, ts) {
			return ts
		}
	}
}

// blockRef is the part of a block the builders use.
type blockRef struct {
	number      int64
	id          []byte
	timestampMS int64
}

// parseBlock validates a block response. A block the node does not have can
// arrive as an empty message with no error, so presence is checked too.
func parseBlock(op string, blk *api.BlockExtention) (blockRef, error) {
	header := blk.GetBlockHeader().GetRawData()
	id := blk.GetBlockid()
	if header == nil || len(id) != blockIDLen || header.GetNumber() < 0 ||
		binary.BigEndian.Uint64(id) != uint64(header.GetNumber()) { //nolint:gosec // checked non-negative
		return blockRef{}, &tron.Error{Code: tron.CodeRPCMethodFailed, Op: op,
			Hint: "the node returned a missing or malformed block (no header, or an id that does not match the block number)"}
	}
	return blockRef{number: header.GetNumber(), id: id, timestampMS: header.GetTimestamp()}, nil
}

// buildTimes derives timestamp and expiration from the head block time and the
// local clock. A head further than maxClockSkew from local time is an error.
// Expiration counts from the later of the two, so a fast local clock or a
// slightly stale node still leaves the full window.
func buildTimes(op string, clock *monotonicClock, headMS, nowMS int64) (timestampMS, expirationMS int64, err error) {
	skew := maxClockSkew.Milliseconds()
	if headMS < nowMS-skew || headMS > nowMS+skew {
		return 0, 0, &tron.Error{Code: tron.CodeRPCMethodFailed, Op: op,
			Hint: "the head block time differs from local time by more than 5 minutes; check the local clock and that the node is synced"}
	}
	return clock.next(nowMS), max(headMS, nowMS) + expirationWindow.Milliseconds(), nil
}

// referenceParams reads the head and reference blocks and fills the raw_data
// fields they determine.
func referenceParams(ctx context.Context, cp rpc.ConnProvider, op string) (OfflineParams, error) {
	var none OfflineParams
	blk, err := rpc.GetNowBlock2(cp, ctx, &api.EmptyMessage{})
	if err != nil {
		return none, err
	}
	head, err := parseBlock(op, blk)
	if err != nil {
		return none, err
	}
	ref := head
	if head.number >= refBlockDepth {
		number := head.number - refBlockDepth
		blk, err = rpc.GetBlockByNum2(cp, ctx, &api.NumberMessage{Num: number})
		if err != nil {
			return none, err
		}
		if ref, err = parseBlock(op, blk); err != nil {
			return none, err
		}
		if ref.number != number {
			return none, &tron.Error{Code: tron.CodeRPCMethodFailed, Op: op,
				Hint: "the node returned a different block than the reference block requested"}
		}
	}
	timestampMS, expirationMS, err := buildTimes(op, &buildClock, head.timestampMS, time.Now().UnixMilli())
	if err != nil {
		return none, err
	}
	return OfflineParams{
		RefBlockNumber: ref.number,
		RefBlockID:     ref.id,
		TimestampMS:    timestampMS,
		ExpirationMS:   expirationMS,
	}, nil
}

// buildLocal constructs the transaction for msg, whose arguments the caller
// has already validated. The result keeps cp for simulation and estimation.
func buildLocal[T any](ctx context.Context, cp rpc.ConnProvider, op string, contractType core.Transaction_Contract_ContractType, msg proto.Message, kind Kind, mk func(*baseTx) T) (T, error) {
	var zero T
	p, err := referenceParams(ctx, cp, op)
	if err != nil {
		return zero, err
	}
	fee := tron.SUN(buildFeeLimit(contractType))
	p.FeeLimit = &fee
	raw, err := newRawTransaction(p, contractType, msg)
	if err != nil {
		var te *tron.Error
		if errors.As(err, &te) {
			te.Op = op // the shared constructor names BuildOffline
		}
		return zero, err
	}
	digest, err := rawDigest(raw)
	if err != nil {
		return zero, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Cause: err,
			Hint: "the transaction could not be marshalled"}
	}
	ext := &api.TransactionExtention{
		Transaction: &core.Transaction{RawData: raw},
		Txid:        digest,
		Result:      &api.Return{Result: true, Code: api.Return_SUCCESS},
	}
	return mk(&baseTx{ext: ext, kind: kind, cp: cp}), nil
}
