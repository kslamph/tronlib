package tx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// pollInterval is the polling cadence of Wait/WaitForSolid. The first poll
// happens immediately, so a transaction that is already included returns
// without waiting a full interval.
const pollInterval = 500 * time.Millisecond

// Broadcast submits a signed transaction to the node and returns a Receipt.
//
// Pre-flight checks: exactly one contract
// message (tx.invalid_argument), expiration in the future (tx.expired), and
// at least one signature (tx.no_signer).
//
// The node's broadcast Return is preserved as a Receipt, not an error: a
// node-level rejection (SIGERROR, DUP_TRANSACTION_ERROR, …) is an answer
// about the transaction, mapped onto the v2 code with the raw api.Return_*
// name in NodeCode — the three codes have different remedies.
// r.OK() reports success. Transport failures still return *tron.Error.
//
// A gRPC Unauthenticated or PermissionDenied status is a definite rejection:
// the transaction was not accepted, and the chain.unauthorized error is
// returned without a lookup.
//
// If the invocation otherwise returns no node response, Broadcast makes at most one
// FullNode lookup while the caller's context permits. If that lookup cannot
// establish the outcome, Broadcast returns chain.unconfirmed with the TxID,
// original cause and ActionWait. Poll that TxID before rebuilding or signing
// a replacement transaction.
func Broadcast(ctx context.Context, cp rpc.ConnProvider, t Tx, opts ...ReceiptOption) (*Receipt, error) {
	const op = "tx.Broadcast"
	if t == nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "transaction is nil"}
	}
	raw := t.Transaction().GetRawData()
	if raw == nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "transaction has no raw data; build it with the tx.Build* functions"}
	}
	if err := requireOneContract(raw, op); err != nil {
		return nil, err
	}
	if raw.GetExpiration() < time.Now().UnixMilli() {
		return nil, &tron.Error{
			Code: tron.CodeTxExpired,
			Op:   op,
			Hint: "expiration has passed; rebuild and re-sign, or use WithExpiration for longer multi-signer circulation",
		}
	}
	if !t.IsSigned() {
		return nil, &tron.Error{
			Code: tron.CodeTxNoSigner,
			Op:   op,
			Hint: "call Sign(...) with at least one key.Signer before Broadcast",
		}
	}
	id, err := rawDigest(raw)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Cause: err}
	}
	txid := hex.EncodeToString(id)

	ret, invoked, err := rpc.BroadcastTransactionWithInvocation(cp, ctx, t.Transaction())
	if err != nil {
		// Only an auth refusal proves the node did not accept the transaction.
		// Any other failure may follow acceptance, and calling it "not sent"
		// could cause a double payment.
		code := status.Code(err)
		if invoked && code != codes.Unauthenticated && code != codes.PermissionDenied {
			return reconcileAfterBroadcast(ctx, cp, id, err, decoderFor(opts))
		}
		return nil, err
	}

	if !ret.GetResult() {
		// The node spoke about the transaction: a receipt, not an error.
		return &Receipt{
			TxID:     txid,
			Code:     mappedReturnCode(ret, op),
			NodeCode: ret.GetCode().String(),
			Revert:   string(ret.GetMessage()),
		}, nil
	}
	return &Receipt{TxID: txid, NodeCode: ret.GetCode().String()}, nil
}

// reconcileAfterBroadcast makes at most one lookup after an ambiguous invocation.
func reconcileAfterBroadcast(ctx context.Context, cp rpc.ConnProvider, id []byte, cause error, decode logDecoder) (*Receipt, error) {
	const op = "tx.Broadcast"
	if ctx.Err() == nil {
		info, err := getTxInfo(ctx, cp, op, id, false)
		switch {
		case err != nil:
			// Text only: the lookup's code (say chain.unauthorized) must not
			// satisfy errors.Is on an outcome that is still unknown.
			cause = errors.Join(cause, errors.New(err.Error()))
		case info != nil:
			return receiptFromInfo(info, false, decode), nil
		}
	} else if !errors.Is(cause, ctx.Err()) {
		cause = errors.Join(cause, ctx.Err())
	}
	return nil, &tron.Error{
		Code:  tron.CodeChainUnconfirmed,
		Op:    op,
		TxID:  hex.EncodeToString(id),
		Cause: cause,
		Next:  tron.ActionWait,
		Hint:  "poll Wait(txid) with a fresh context. Only consider a replacement after resolving the original outcome",
	}
}

// Wait polls the FullNode for an execution receipt. Use it after acceptance
// or to reconcile an unknown broadcast outcome. Use WaitForSolid when
// solidification is required. Wait retries absent receipts and transient RPC
// failures until the context ends, and returns terminal lookup errors promptly.
//
// Polling has no time limit of its own: pass a context with a deadline, or Wait
// may never return for a transaction that is not included.
func Wait(ctx context.Context, cp rpc.ConnProvider, txid string, opts ...ReceiptOption) (*Receipt, error) {
	return pollReceipt(ctx, cp, "tx.Wait", txid, false, decoderFor(opts))
}

// WaitForSolid polls the Solidity endpoint with the same lookup and error
// rules as Wait. A matching receipt reports Solidified() == true. It polls until
// the context ends, so pass a context with a deadline.
func WaitForSolid(ctx context.Context, cp rpc.ConnProvider, txid string, opts ...ReceiptOption) (*Receipt, error) {
	return pollReceipt(ctx, cp, "tx.WaitForSolid", txid, true, decoderFor(opts))
}

func decodeTxID(txid, op string) ([]byte, error) {
	id, err := hex.DecodeString(txid)
	if err != nil || len(id) != sha256.Size {
		return nil, &tron.Error{
			Code: tron.CodeTxInvalidArgument,
			Op:   op,
			Hint: "txid must be the 64-hex-character transaction id (tx.ID())",
		}
	}
	return id, nil
}

func pollReceipt(ctx context.Context, cp rpc.ConnProvider, op, txid string, solid bool, decode logDecoder) (*Receipt, error) {
	id, err := decodeTxID(txid, op)
	if err != nil {
		return nil, err
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for {
		info, err := getTxInfo(ctx, cp, op, id, solid)
		if info != nil {
			return receiptFromInfo(info, solid, decode), nil
		}
		if err != nil && (ctx.Err() != nil || !retryTxInfo(err)) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, txInfoContextError(ctx.Err(), op, id)
		case <-ticker.C:
		}
	}
}

func retryTxInfo(err error) bool {
	if tron.HasCode(err, tron.CodeChainTimeout) {
		return true
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.ResourceExhausted:
		return true
	default:
		return false
	}
}

func txInfoContextError(err error, op string, id []byte) error {
	return &tron.Error{Code: tron.CodeChainTimeout, Op: op, TxID: hex.EncodeToString(id), Cause: err}
}

// getTxInfo returns a matching receipt, nil for absence, or a lookup error.
func getTxInfo(ctx context.Context, cp rpc.ConnProvider, op string, id []byte, solid bool) (*core.TransactionInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, txInfoContextError(err, op, id)
	}
	if cp == nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "dial a node with rpc.Dial"}
	}
	req := &api.BytesMessage{Value: id}
	var info *core.TransactionInfo
	var err error
	if solid {
		info, err = rpc.GetTransactionInfoByIdSolidity(cp, ctx, req)
	} else {
		info, err = rpc.GetTransactionInfoById(cp, ctx, req)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, txInfoContextError(ctxErr, op, id)
	}
	if status.Code(err) == codes.NotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info == nil || proto.Equal(info, &core.TransactionInfo{}) {
		return nil, nil
	}
	if !bytes.Equal(info.GetId(), id) {
		return nil, &tron.Error{
			Code:  tron.CodeRPCMethodFailed,
			Op:    op,
			TxID:  hex.EncodeToString(id),
			Cause: fmt.Errorf("node returned transaction info with ID %x", info.GetId()),
		}
	}
	return info, nil
}

// mappedReturnCode maps a failed node api.Return onto the v2 code by
// reusing rpc's reviewed mapping (rpc.ValidateTransactionResult) — one
// table, no duplicated 14-row switch to edit in lockstep (the drift class
// the Task 4 review flagged). The numeric code stays recoverable via
// rpc.NodeReturnCode on the produced error if a caller needs it.
func mappedReturnCode(ret *api.Return, op string) tron.Code {
	err := rpc.ValidateTransactionResult(&api.TransactionExtention{Result: ret}, op)
	var te *tron.Error
	if errors.As(err, &te) {
		return te.Code
	}
	return tron.CodeRPCMethodFailed
}
