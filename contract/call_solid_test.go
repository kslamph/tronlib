package contract

import (
	"context"
	"math/big"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

func callSolid(t *testing.T, f *fakeWallet) (*Result, error) {
	t.Helper()
	i, err := NewInstance(newContractTestClient(t, f), testContractAddress)
	require.NoError(t, err)
	require.NoError(t, i.UseABI(testABI))
	return i.CallSolid(context.Background(), "balanceOf", AddressArg(mustAddr(0x11)))
}

func TestCallSolidReadsSolidifiedState(t *testing.T) {
	f := &fakeWallet{
		TriggerConstant: func(context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error) {
			return &api.TransactionExtention{Result: okResult(), ConstantResult: [][]byte{abiUint256(1)}}, nil
		},
		SolidTriggerConstant: func(context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error) {
			return &api.TransactionExtention{Result: okResult(), ConstantResult: [][]byte{abiUint256(42)}}, nil
		},
	}
	res, err := callSolid(t, f)
	require.NoError(t, err)
	got, err := res.BigInt()
	require.NoError(t, err)
	assert.Equal(t, big.NewInt(42), got)
	assert.Zero(t, f.triggerConstantCalls.Load(), "CallSolid must not read head state")
}

func TestCallSolidFailures(t *testing.T) {
	cases := map[string]struct {
		ext  *api.TransactionExtention
		code tron.Code
	}{
		"revert": {
			ext: &api.TransactionExtention{Result: okResult(), Transaction: &core.Transaction{
				Ret: []*core.Transaction_Result{{ContractRet: core.Transaction_Result_REVERT}},
			}},
			code: tron.CodeContractReverted,
		},
		"node rejection": {
			ext:  &api.TransactionExtention{Result: &api.Return{Code: api.Return_CONTRACT_EXE_ERROR}},
			code: tron.CodeReceiptFailed,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeWallet{SolidTriggerConstant: func(context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error) {
				return tc.ext, nil
			}}
			res, err := callSolid(t, f)
			assert.Nil(t, res)
			require.Error(t, err)
			assert.True(t, tron.HasCode(err, tc.code), "%v", err)
			assert.Equal(t, "contract.Instance.CallSolid", tron.ErrorOf(err).Op)
		})
	}
}
