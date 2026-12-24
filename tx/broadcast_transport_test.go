package tx

import (
	"context"
	"encoding/hex"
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

var authStatuses = []codes.Code{codes.Unauthenticated, codes.PermissionDenied}

func TestBroadcastAuthRejectionIsNotUnconfirmed(t *testing.T) {
	for _, code := range authStatuses {
		t.Run(code.String(), func(t *testing.T) {
			f := &fakeWalletServer{
				Broadcast: func(context.Context, *core.Transaction) (*api.Return, error) {
					return nil, status.Error(code, "bad key")
				},
			}
			signed, _ := signedNative(t, f)
			rec, err := Broadcast(t.Context(), newTxTestClient(t, f), signed)
			assert.Nil(t, rec)
			te := tron.ErrorOf(err)
			require.NotNil(t, te)
			assert.Equal(t, tron.Code("chain.unauthorized"), te.Code)
			assert.Equal(t, tron.ActionFixCall, te.Action())
			assert.Equal(t, code, status.Code(err))
			assert.EqualValues(t, 1, f.broadcastCalls.Load())
			assert.Zero(t, f.txInfoCalls.Load(), "a definite rejection is not reconciled")
		})
	}
}

// Every other post-invocation failure stays unresolved, including an auth
// failure of the reconciliation lookup: it says nothing about the broadcast.
func TestBroadcastOtherFailuresStayUnconfirmed(t *testing.T) {
	for _, send := range []codes.Code{
		codes.Unavailable, codes.Internal, codes.Unknown, codes.ResourceExhausted,
		codes.InvalidArgument, codes.Unimplemented, codes.FailedPrecondition,
	} {
		for _, lookup := range authStatuses {
			t.Run(send.String()+"/"+lookup.String(), func(t *testing.T) {
				f := &fakeWalletServer{
					Broadcast: func(context.Context, *core.Transaction) (*api.Return, error) {
						return nil, status.Error(send, "failed")
					},
					TxInfo: func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
						return nil, status.Error(lookup, "bad key")
					},
				}
				signed, id := signedNative(t, f)
				rec, err := Broadcast(t.Context(), newTxTestClient(t, f), signed)
				assert.Nil(t, rec)
				te := tron.ErrorOf(err)
				require.NotNil(t, te)
				assert.Equal(t, tron.CodeChainUnconfirmed, te.Code)
				assert.Equal(t, tron.ActionWait, te.Action())
				assert.Equal(t, id, te.TxID)
			})
		}
	}
}

func TestBroadcastSuccessReportsNodeCode(t *testing.T) {
	f := &fakeWalletServer{
		Broadcast: func(context.Context, *core.Transaction) (*api.Return, error) {
			return &api.Return{Result: true, Code: api.Return_OTHER_ERROR}, nil
		},
	}
	signed, _ := signedNative(t, f)
	rec, err := Broadcast(t.Context(), newTxTestClient(t, f), signed)
	require.NoError(t, err)
	assert.True(t, rec.OK())
	assert.Equal(t, "OTHER_ERROR", rec.NodeCode)
}

func TestWaitAuthFailureIsTerminalAndUnavailableRetries(t *testing.T) {
	txid := hex.EncodeToString(repeat(0xAB, 32))
	for _, solid := range []bool{false, true} {
		wait := Wait
		if solid {
			wait = WaitForSolid
		}
		for _, code := range authStatuses {
			calls := 0
			handler := func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
				calls++
				return nil, status.Error(code, "bad key")
			}
			f := &fakeWalletServer{TxInfo: handler, TxInfoSolidity: handler}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			_, err := wait(ctx, newTxTestClient(t, f), txid)
			cancel()
			assert.True(t, tron.HasCode(err, tron.Code("chain.unauthorized")), "%v", err)
			assert.Equal(t, 1, calls)
		}

		calls := 0
		handler := func(_ context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
			calls++
			if calls == 1 {
				return nil, status.Error(codes.Unavailable, "down")
			}
			return foundInfo(in.Value), nil
		}
		f := &fakeWalletServer{TxInfo: handler, TxInfoSolidity: handler}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, err := wait(ctx, newTxTestClient(t, f), txid)
		cancel()
		assert.NoError(t, err)
		assert.Equal(t, 2, calls)
	}
}

// An unresolved broadcast must not match the lookup failure's code, which a
// caller reads as "not sent".
func TestUnconfirmedDoesNotExposeLookupCode(t *testing.T) {
	f := &fakeWalletServer{
		Broadcast: func(context.Context, *core.Transaction) (*api.Return, error) {
			return nil, status.Error(codes.Unavailable, "down")
		},
		TxInfo: func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
			return nil, status.Error(codes.Unauthenticated, "no key")
		},
	}
	signed, _ := signedNative(t, f)
	_, err := Broadcast(t.Context(), newTxTestClient(t, f), signed)
	assert.True(t, tron.HasCode(err, tron.CodeChainUnconfirmed), "err = %v", err)
	assert.NotErrorIs(t, err, &tron.Error{Code: tron.CodeChainUnauthorized})
}
