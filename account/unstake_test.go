package account

// Tests for the unstake/delegation builders and the handle accessors. These
// forward to tx.Build*, so what a regression would break is the *forwarding*:
// the owner bound into the contract, the resource and amount, and which builder
// gets called at all. Each assertion reads the request the fake node captured,
// not just that the call returned no error.

import (
	"testing"

	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
	"github.com/kslamph/tronlib/v2/tx"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResourcesUnstakeLifecycleBuilders checks the three ways TRX leaves a
// stake, which are distinct operations on the chain and must not be confused:
// Unstake names a resource and an amount, WithdrawUnstaked and CancelUnstake
// take no amount at all.
func TestResourcesUnstakeLifecycleBuilders(t *testing.T) {
	f := &fakeWalletServer{}
	r := newTestHandle(t, f).Resources()

	unfreezeTx, err := r.Unstake(t.Context(), tx.ResourceBandwidth, tron.TRX(7))
	require.NoError(t, err)
	unfreeze := builtParam(t, unfreezeTx, &core.UnfreezeBalanceV2Contract{})
	assert.Equal(t, int64(7_000_000), unfreeze.GetUnfreezeBalance(),
		"the unstake amount must reach UnfreezeBalance (FreezeBalanceV2 spells the same field FrozenBalance; the two contracts are not symmetric)")
	assert.Equal(t, core.ResourceCode_BANDWIDTH, unfreeze.GetResource())
	assert.Equal(t, testFrom.Bytes(), unfreeze.GetOwnerAddress(),
		"an unstake must be built for the bound owner")

	// Withdraw and Cancel are the amount-free halves of the lifecycle: the
	// node decides how much matures, so a builder that started forwarding an
	// amount here would be a different operation than the doc promises.
	withdrawTx, err := r.WithdrawUnstaked(t.Context())
	require.NoError(t, err)
	withdraw := builtParam(t, withdrawTx, &core.WithdrawExpireUnfreezeContract{})
	assert.Equal(t, testFrom.Bytes(), withdraw.GetOwnerAddress())

	cancelTx, err := r.CancelUnstake(t.Context())
	require.NoError(t, err)
	cancel := builtParam(t, cancelTx, &core.CancelAllUnfreezeV2Contract{})
	assert.Equal(t, testFrom.Bytes(), cancel.GetOwnerAddress())
}

// TestResourcesDelegationBuilders pins the direction of a delegation: the owner
// is the funder, the receiver is the party that spends the resource, and the
// lock options reach the contract only when asked for.
func TestResourcesDelegationBuilders(t *testing.T) {
	f := &fakeWalletServer{}
	r := newTestHandle(t, f).Resources()

	delegateTx, err := r.Delegate(t.Context(), tx.ResourceEnergy, testTo, tron.TRX(3), tx.DelegateOptions{})
	require.NoError(t, err)
	delegate := builtParam(t, delegateTx, &core.DelegateResourceContract{})
	assert.Equal(t, testFrom.Bytes(), delegate.GetOwnerAddress())
	assert.Equal(t, testTo.Bytes(), delegate.GetReceiverAddress(),
		"the receiver must be the counterparty, not the owner")
	assert.Equal(t, int64(3_000_000), delegate.GetBalance())
	assert.Equal(t, core.ResourceCode_ENERGY, delegate.GetResource())
	assert.False(t, delegate.GetLock(), "DelegateOptions{} must not lock")
	assert.Zero(t, delegate.GetLockPeriod())

	// A locked delegation is the DApp-operator guarantee, so the lock fields
	// are the whole point of the call.
	lockedTx, err := r.Delegate(t.Context(), tx.ResourceBandwidth, testHot, tron.TRX(1),
		tx.DelegateOptions{Lock: true, LockBlocks: 100})
	require.NoError(t, err)
	delegate = builtParam(t, lockedTx, &core.DelegateResourceContract{})
	assert.True(t, delegate.GetLock())
	assert.Equal(t, int64(100), delegate.GetLockPeriod())
	assert.Equal(t, testHot.Bytes(), delegate.GetReceiverAddress())

	undelegateTx, err := r.Undelegate(t.Context(), tx.ResourceEnergy, testTo, tron.TRX(3))
	require.NoError(t, err)
	undelegate := builtParam(t, undelegateTx, &core.UnDelegateResourceContract{})
	assert.Equal(t, testFrom.Bytes(), undelegate.GetOwnerAddress())
	assert.Equal(t, testTo.Bytes(), undelegate.GetReceiverAddress())
	assert.Equal(t, int64(3_000_000), undelegate.GetBalance())
}

// TestHandleAccessorsReportTheBoundOwner: Address() and the three sub-handle
// Owner()s are the only way to read back what a handle is bound to, and each
// sub-handle is constructed from the parent, so a wiring mistake would silently
// retarget operations at a different account.
func TestHandleAccessorsReportTheBoundOwner(t *testing.T) {
	f := &fakeWalletServer{}
	h := newTestHandle(t, f)

	assert.Equal(t, testFrom, h.Address())
	assert.Equal(t, testFrom, h.Resources().Owner())
	assert.Equal(t, testFrom, h.Permissions().Owner())
	assert.Equal(t, testFrom, h.Voting().Owner())

	other := mustAddr(0x99)
	h2 := New(newTestClient(t, f), other)
	assert.Equal(t, other, h2.Address(), "a handle binds exactly one owner")
	assert.Equal(t, other, h2.Resources().Owner(), "sub-handles inherit the parent's owner")
	assert.Equal(t, other, h2.Permissions().Owner())
	assert.Equal(t, other, h2.Voting().Owner())
}

// TestBalance reads the spendable TRX, including the case the doc comment
// promises: an account the node does not know is a zero balance, not an error.
func TestBalance(t *testing.T) {
	t.Run("known account", func(t *testing.T) {
		f := &fakeWalletServer{account: richAccount()}
		h := newTestHandle(t, f)
		bal, err := h.Balance(t.Context())
		require.NoError(t, err)
		assert.Equal(t, tron.SUN(5_000_000), bal)
	})

	t.Run("unknown account is zero not error", func(t *testing.T) {
		f := &fakeWalletServer{} // no account set: the node answers with a shell
		h := New(newTestClient(t, f), testTo)
		bal, err := h.Balance(t.Context())
		require.NoError(t, err, "a recipient without an account yet must not fail")
		assert.Equal(t, tron.SUN(0), bal)
	})
}
