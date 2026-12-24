package tx

import (
	"context"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

func signedNative(t *testing.T, f *fakeWalletServer) (*NativeTx, string) {
	t.Helper()
	cp := newTxTestClient(t, f)
	ntx, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	signed, err := ntx.Sign(mustSigner(t, testKeyHex))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return signed, signed.ID()
}

func TestBroadcastSuccessReceipt(t *testing.T) {
	f := &fakeWalletServer{}
	ntx, txid := signedNative(t, f)
	r, err := Broadcast(t.Context(), newTxTestClient(t, f), ntx)
	if err != nil {
		t.Fatalf("Broadcast: %v", err)
	}
	if r.TxID != txid {
		t.Errorf("Receipt.TxID = %q, want %q", r.TxID, txid)
	}
	if !r.OK() {
		t.Errorf("Receipt.Code = %q, want \"\" (success)", r.Code)
	}
	if r.NodeCode != "SUCCESS" {
		t.Errorf("NodeCode = %q, want SUCCESS", r.NodeCode)
	}
	// A successful broadcast is final: no reconciliation poll happens.
	if n := f.txInfoCalls.Load(); n != 0 {
		t.Errorf("GetTransactionInfoById called %d times on success, want 0", n)
	}
}

func TestBroadcastNodeRejectIsAReturnNotAnError(t *testing.T) {
	f := &fakeWalletServer{
		Broadcast: func(ctx context.Context, in *core.Transaction) (*api.Return, error) {
			return &api.Return{
				Result:  false,
				Code:    api.Return_CONTRACT_VALIDATE_ERROR,
				Message: []byte("contract validate error"),
			}, nil
		},
	}
	ntx, _ := signedNative(t, f)
	r, err := Broadcast(t.Context(), newTxTestClient(t, f), ntx)
	if err != nil {
		t.Fatalf("Broadcast: %v (a node rejection is an answer, not an error)", err)
	}
	if r.OK() {
		t.Errorf("Receipt.Code = %q, want the mapped rejection code", r.Code)
	}
	if r.Code != tron.CodeTxInvalidArgument {
		t.Errorf("Receipt.Code = %q, want tx.invalid_argument (CONTRACT_VALIDATE_ERROR)", r.Code)
	}
	if r.NodeCode != "CONTRACT_VALIDATE_ERROR" {
		t.Errorf("NodeCode = %q, want CONTRACT_VALIDATE_ERROR", r.NodeCode)
	}
}

func TestBroadcastPreflightChecks(t *testing.T) {
	cp := newTxTestClient(t, &fakeWalletServer{})
	ctx := t.Context()

	if _, err := Broadcast(ctx, cp, nil); !tron.HasCode(err, tron.CodeTxInvalidArgument) {
		t.Errorf("nil tx: err = %v, want tx.invalid_argument", err)
	}

	unsigned, _ := BuildTransfer(ctx, cp, testFrom, testTo, 1)
	if _, err := Broadcast(ctx, cp, unsigned); !tron.HasCode(err, tron.CodeTxNoSigner) {
		t.Errorf("unsigned: err = %v, want tx.no_signer", err)
	}

	// expiration is checked before signer: mutate raw_data via the escape
	// hatch and keep the tx unsigned.
	expired, _ := BuildTransfer(ctx, cp, testFrom, testTo, 1)
	expired.Transaction().GetRawData().Expiration = time.Now().Add(-time.Minute).UnixMilli()
	if _, err := Broadcast(ctx, cp, expired); !tron.HasCode(err, tron.CodeTxExpired) {
		t.Errorf("expired: err = %v, want tx.expired", err)
	}

	// a transaction stripped of its contract message is rejected
	contractless, _ := BuildTransfer(ctx, cp, testFrom, testTo, 1)
	contractless.Transaction().GetRawData().Contract = nil
	if _, err := Broadcast(ctx, cp, contractless); !tron.HasCode(err, tron.CodeTxInvalidArgument) {
		t.Errorf("no contract message: err = %v, want tx.invalid_argument", err)
	}
}

// THE §6.4 TEST: on an ambiguous chain.timeout the broadcast did ONE
// reconciliation poll; if the transaction was found the real receipt is
// returned, if not the caller gets chain.unconfirmed + TxID + Next=Wait —
// and NOTHING is retried or resent (resending/rebuilding is the double-spend
// path; see package doc).
func TestBroadcastTimeoutThenFoundReturnsReceipt(t *testing.T) {
	f := &fakeWalletServer{
		Broadcast: func(ctx context.Context, in *core.Transaction) (*api.Return, error) {
			// first attempt: ambiguous transport failure
			return nil, status.Error(codes.DeadlineExceeded, "fake broadcast deadline")
		},
		TxInfo: func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
			// the reconciliation poll finds the transaction landed
			return foundInfo(in.Value), nil
		},
	}
	ntx, txid := signedNative(t, f)
	r, err := Broadcast(t.Context(), newTxTestClient(t, f), ntx)
	if err != nil {
		t.Fatalf("Broadcast after timeout+found: %v", err)
	}
	if r.TxID != txid {
		t.Errorf("Receipt.TxID = %q, want %q (the polled receipt, not an error)", r.TxID, txid)
	}
	if !r.OK() {
		t.Errorf("Receipt.Code = %q, want success", r.Code)
	}
	// exactly ONE broadcast and ONE reconciliation poll — no retry loop
	if n := f.broadcastCalls.Load(); n != 1 {
		t.Errorf("BroadcastTransaction called %d times, want 1 (no resend)", n)
	}
	if n := f.txInfoCalls.Load(); n != 1 {
		t.Errorf("GetTransactionInfoById called %d times, want 1 (single reconciliation poll)", n)
	}
}

func TestBroadcastTimeoutThenNotFoundUnconfirmed(t *testing.T) {
	f := &fakeWalletServer{
		Broadcast: func(ctx context.Context, in *core.Transaction) (*api.Return, error) {
			return nil, status.Error(codes.DeadlineExceeded, "fake broadcast deadline")
		},
		// TxInfo nil -> default handler returns empty info = not found
	}
	ntx, txid := signedNative(t, f)
	_, err := Broadcast(t.Context(), newTxTestClient(t, f), ntx)
	if !tron.HasCode(err, tron.CodeChainUnconfirmed) {
		t.Fatalf("err = %v, want chain.unconfirmed (the double-spend-fix answer)", err)
	}
	var te *tron.Error
	if !errors.As(err, &te) {
		t.Fatalf("err is not *tron.Error")
	}
	if te.TxID != txid {
		t.Errorf("te.TxID = %q, want %q", te.TxID, txid)
	}
	if te.Next != tron.ActionWait {
		t.Errorf("te.Next = %v, want ActionWait", te.Next)
	}
	// one broadcast, one poll, no retries
	if n := f.broadcastCalls.Load(); n != 1 {
		t.Errorf("BroadcastTransaction called %d times, want 1", n)
	}
	if n := f.txInfoCalls.Load(); n != 1 {
		t.Errorf("GetTransactionInfoById called %d times, want 1 (single poll)", n)
	}
}

func TestWaitReturnsFullNodeReceipt(t *testing.T) {
	f := &fakeWalletServer{}
	cp := newTxTestClient(t, f)
	ntx, _ := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
	f.TxInfo = func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
		return foundInfo(in.Value), nil
	}
	r, err := Wait(t.Context(), cp, ntx.ID())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if r.TxID != ntx.ID() {
		t.Errorf("TxID = %q, want %q", r.TxID, ntx.ID())
	}
	if r.Solidified() {
		t.Error("Wait receipt must not report Solidified")
	}
}

func TestWaitForSolidUsesSolidityEndpoint(t *testing.T) {
	f := &fakeWalletServer{}
	cp := newTxTestClient(t, f)
	ntx, _ := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
	f.TxInfoSolidity = func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
		return foundInfo(in.Value), nil
	}
	r, err := WaitForSolid(t.Context(), cp, ntx.ID())
	if err != nil {
		t.Fatalf("WaitForSolid: %v", err)
	}
	if !r.Solidified() {
		t.Error("WaitForSolid receipt must report Solidified")
	}
	if n := f.txInfoCalls.Load(); n != 0 {
		t.Errorf("WaitForSolid hit the FullNode endpoint %d times, want 0", n)
	}
}

func TestWaitPollsUntilFound(t *testing.T) {
	f := &fakeWalletServer{}
	cp := newTxTestClient(t, f)
	ntx, _ := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
	var polls int
	f.TxInfo = func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
		polls++
		switch polls {
		case 1:
			return nil, status.Error(codes.NotFound, "not indexed yet")
		case 2:
			return nil, status.Error(codes.Unavailable, "temporarily unavailable")
		}
		return foundInfo(in.Value), nil
	}
	r, err := Wait(t.Context(), cp, ntx.ID())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if polls != 3 {
		t.Errorf("polls = %d, want 3", polls)
	}
	if r.TxID != ntx.ID() {
		t.Errorf("TxID = %q, want %q", r.TxID, ntx.ID())
	}
}

func TestWaitInvalidTxid(t *testing.T) {
	cp := newTxTestClient(t, &fakeWalletServer{})
	if _, err := Wait(t.Context(), cp, "not-hex"); !tron.HasCode(err, tron.CodeTxInvalidArgument) {
		t.Errorf("err = %v, want tx.invalid_argument", err)
	}
	if _, err := Wait(t.Context(), cp, ""); !tron.HasCode(err, tron.CodeTxInvalidArgument) {
		t.Errorf("empty txid: err = %v, want tx.invalid_argument", err)
	}
}

func TestWaitContextTimeout(t *testing.T) {
	f := &fakeWalletServer{} // default: not found
	cp := newTxTestClient(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := Wait(ctx, cp, hex.EncodeToString(repeat(0xAB, 32)))
	if !tron.HasCode(err, tron.CodeChainTimeout) {
		t.Fatalf("err = %v, want chain.timeout", err)
	}
}

type broadcastAcquireProvider struct {
	rpc.ConnProvider
	acquire func(context.Context) (*grpc.ClientConn, error)
}

func (p broadcastAcquireProvider) GetConnection(ctx context.Context) (*grpc.ClientConn, error) {
	return p.acquire(ctx)
}

func TestBroadcastAcquisitionFailureIsNotAmbiguous(t *testing.T) {
	f := &fakeWalletServer{}
	signed, _ := signedNative(t, f)
	cp := newTxTestClient(t, f)

	t.Run("acquisition deadline", func(t *testing.T) {
		calls := 0
		provider := broadcastAcquireProvider{cp, func(context.Context) (*grpc.ClientConn, error) {
			calls++
			return nil, context.DeadlineExceeded
		}}
		rec, err := Broadcast(t.Context(), provider, signed)
		assert.Nil(t, rec)
		assert.True(t, tron.HasCode(err, tron.CodeChainTimeout), "%v", err)
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, 1, calls)
	})

	t.Run("canceled after acquisition", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		provider := broadcastAcquireProvider{cp, func(ctx context.Context) (*grpc.ClientConn, error) {
			conn, err := cp.GetConnection(ctx)
			cancel()
			return conn, err
		}}
		rec, err := Broadcast(ctx, provider, signed)
		assert.Nil(t, rec)
		assert.True(t, tron.HasCode(err, tron.CodeChainTimeout), "%v", err)
		assert.ErrorIs(t, err, context.Canceled)
	})

	assert.Zero(t, f.broadcastCalls.Load())
	assert.Zero(t, f.txInfoCalls.Load())
}

func TestBroadcastUnknownAfterInvocation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		cancel bool
		id     []byte
	}{
		{name: "caller canceled", cancel: true},
		{name: "foreign receipt", id: repeat(0xFE, 32)},
		{name: "short receipt ID", id: []byte{0xFE}},
		{name: "missing receipt ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f := &fakeWalletServer{
				Broadcast: func(context.Context, *core.Transaction) (*api.Return, error) {
					if tc.cancel {
						cancel()
					}
					return nil, status.Error(codes.Unavailable, "transport dropped")
				},
				TxInfo: func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
					return foundInfo(tc.id), nil
				},
			}
			signed, id := signedNative(t, f)
			rec, err := Broadcast(ctx, newTxTestClient(t, f), signed)
			assert.Nil(t, rec)
			var te *tron.Error
			require.ErrorAs(t, err, &te)
			assert.Equal(t, tron.CodeChainUnconfirmed, te.Code)
			assert.Equal(t, id, te.TxID)
			assert.Equal(t, tron.ActionWait, te.Action())
			assert.Contains(t, te.Hint, "Wait(txid)")
			assert.EqualValues(t, 1, f.broadcastCalls.Load())
			if tc.cancel {
				assert.ErrorIs(t, err, context.Canceled)
				assert.Zero(t, f.txInfoCalls.Load())
			} else {
				assert.Equal(t, codes.Unavailable, status.Code(err))
				assert.ErrorContains(t, te.Cause, "tx.Broadcast: rpc.method_failed")
				assert.EqualValues(t, 1, f.txInfoCalls.Load())
			}
		})
	}
}

func TestReceiptLookupIdentityAndTerminalFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		txid      string
		info      *core.TransactionInfo
		lookupErr error
		want      tron.Code
	}{
		{name: "short input", txid: "abcd", want: tron.CodeTxInvalidArgument},
		{name: "long input", txid: hex.EncodeToString(repeat(0xCD, 33)), want: tron.CodeTxInvalidArgument},
		{name: "foreign ID", info: foundInfo(repeat(0xFE, 32)), want: tron.CodeRPCMethodFailed},
		{name: "short ID", info: foundInfo([]byte{0xCD}), want: tron.CodeRPCMethodFailed},
		{name: "missing ID on nonempty response", info: foundInfo(nil), want: tron.CodeRPCMethodFailed},
		{name: "terminal RPC status", lookupErr: status.Error(codes.PermissionDenied, "denied"), want: tron.CodeChainUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
				return tc.info, tc.lookupErr
			}
			f := &fakeWalletServer{TxInfo: lookup, TxInfoSolidity: lookup}
			cp := newTxTestClient(t, f)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			id := tc.txid
			if id == "" {
				id = hex.EncodeToString(hexID())
			}
			rec, err := Wait(ctx, cp, id)
			assert.Nil(t, rec)
			assert.True(t, tron.HasCode(err, tc.want), "Wait: %v", err)
			rec, err = WaitForSolid(ctx, cp, id)
			assert.Nil(t, rec)
			assert.True(t, tron.HasCode(err, tc.want), "WaitForSolid: %v", err)
			logs, err := LogsFor(ctx, cp, id)
			assert.Empty(t, logs)
			assert.True(t, tron.HasCode(err, tc.want), "LogsFor: %v", err)
			if tc.txid != "" {
				assert.Zero(t, f.txInfoCalls.Load())
				assert.Zero(t, f.txInfoSolidityCalls.Load())
			} else {
				assert.EqualValues(t, 2, f.txInfoCalls.Load())
				assert.EqualValues(t, 1, f.txInfoSolidityCalls.Load())
			}
		})
	}
}

func TestLogsForAbsentReceiptAndCanceledContext(t *testing.T) {
	f := &fakeWalletServer{TxInfo: func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
		return nil, status.Error(codes.NotFound, "not indexed yet")
	}}
	cp := newTxTestClient(t, f)
	id := hex.EncodeToString(hexID())
	logs, err := LogsFor(t.Context(), cp, id)
	require.NoError(t, err)
	assert.Empty(t, logs)
	assert.EqualValues(t, 1, f.txInfoCalls.Load())

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = LogsFor(ctx, cp, id)
	assert.ErrorIs(t, err, context.Canceled)
	_, err = Wait(ctx, cp, id)
	assert.ErrorIs(t, err, context.Canceled)
	assert.EqualValues(t, 1, f.txInfoCalls.Load())
}
