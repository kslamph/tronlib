package shielded_test

import (
	"context"
	"crypto/sha256"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kslamph/tron-zksnark/sapling"
	zk "github.com/kslamph/tron-zksnark/shielded"

	tronlib "github.com/kslamph/tronlib/v2"
	"github.com/kslamph/tronlib/v2/shielded"
	"github.com/kslamph/tronlib/v2/token"
)

// TestLiveLifecycle mints, transfers and burns on a real network, by default
// Nile, and reads everything back with viewing keys alone. It costs energy and
// returns all tokens to the owner. It runs only when TRONLIB_LIVE_KEY is set.
//
//	TRONLIB_LIVE_KEY       owner's private key, hex; holds TRX and the token
//	TRONLIB_LIVE_SEED      any text; the two shielded wallets derive from it,
//	                       so that funds of an interrupted run can be recovered
//	TRON_ZKSNARK_PARAMS    directory of the two Sapling parameter files
//	TRONLIB_LIVE_ENDPOINT, TRONLIB_LIVE_SOLIDITY, TRONLIB_LIVE_SHIELDED and
//	TRONLIB_LIVE_TOKEN     override the Nile defaults
func TestLiveLifecycle(t *testing.T) {
	if os.Getenv("TRONLIB_LIVE_KEY") == "" {
		t.Skip("TRONLIB_LIVE_KEY is not set; this test sends transactions to a live network")
	}
	l := newLive(t)
	a, b := l.wallet("A"), l.wallet("B")
	before := l.balance()

	approve, err := l.token.Approve(l.ctx, l.owner.Address(), l.h.Contract(), l.amount(110))
	require.NoError(t, err)
	l.send("approve", approve)

	l.mint(a, 100)
	l.transfer("transfer 1x2", a, []uint64{100}, pay{b, 30}, pay{a, 70})
	l.mint(a, 10)
	l.transfer("transfer 2x1", a, []uint64{70, 10}, pay{b, 80})
	l.transfer("transfer 2x2", b, []uint64{30, 80}, pay{a, 65}, pay{b, 45})
	l.transfer("transfer 1x1", b, []uint64{45}, pay{b, 45})
	assert.Zero(t, l.balance().Cmp(new(big.Int).Sub(before, l.raw(110))), "the pool must hold the minted tokens")
	l.burn(a, 65, 20)
	l.burn(a, 45, 45)
	l.burn(b, 45, 45)
	assert.Zero(t, l.balance().Cmp(before), "all tokens must be back")

	l.rescan(a, b)
}

type live struct {
	t      *testing.T
	ctx    context.Context
	cli    *tronlib.Client
	h      *shielded.Handle
	token  *token.Handle
	owner  tronlib.Signer
	prover *sapling.Prover
	blocks []uint64 // blocks holding the shielded transactions, in order
}

// liveWallet tracks what its owner should see; rescan compares it with the chain.
type liveWallet struct {
	name     string
	key      zk.SpendingKey
	address  zk.Address
	unspent  []shielded.ReceivedNote
	received []uint64
	burned   []uint64
}

type pay struct {
	to    *liveWallet
	value uint64
}

func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func newLive(t *testing.T) *live {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	t.Cleanup(cancel)
	params := os.Getenv("TRON_ZKSNARK_PARAMS")
	require.NotEmpty(t, params, "TRON_ZKSNARK_PARAMS")
	require.NotEmpty(t, os.Getenv("TRONLIB_LIVE_SEED"), "TRONLIB_LIVE_SEED")
	spend, err := os.Open(filepath.Join(params, "sapling-spend.params"))
	require.NoError(t, err)
	defer func() { _ = spend.Close() }()
	output, err := os.Open(filepath.Join(params, "sapling-output.params"))
	require.NoError(t, err)
	defer func() { _ = output.Close() }()

	l := &live{t: t, ctx: ctx}
	l.prover, err = sapling.LoadProver(spend, output)
	require.NoError(t, err)
	l.owner, err = tronlib.KeyFromHex(os.Getenv("TRONLIB_LIVE_KEY"))
	require.NoError(t, err)
	l.cli, err = tronlib.Dial(ctx, env("TRONLIB_LIVE_ENDPOINT", "grpc://grpc.nile.trongrid.io:50051"),
		tronlib.WithSolidityEndpoint(env("TRONLIB_LIVE_SOLIDITY", "grpc://grpc.nile.trongrid.io:50061")))
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.cli.Close() })
	contract, err := tronlib.ParseAddress(env("TRONLIB_LIVE_SHIELDED", "TAGAVXeSPpnK4FdmLpiPx1Vec4WEBfwpyB"))
	require.NoError(t, err)
	tokenAddress, err := tronlib.ParseAddress(env("TRONLIB_LIVE_TOKEN", "TVB2a4nciDL8MBGwra7ctRW6V1C8RdojMq"))
	require.NoError(t, err)
	l.h, err = shielded.New(ctx, l.cli.Raw(), contract)
	require.NoError(t, err)
	l.token, err = l.cli.Token(ctx, tokenAddress)
	require.NoError(t, err)
	return l
}

func (l *live) wallet(name string) *liveWallet {
	key, err := zk.NewSpendingKey(sha256.Sum256([]byte("tronlib live test " + name + os.Getenv("TRONLIB_LIVE_SEED"))))
	require.NoError(l.t, err)
	address, err := key.DefaultAddress()
	require.NoError(l.t, err)
	return &liveWallet{name: name, key: key, address: address}
}

func (l *live) raw(value uint64) *big.Int {
	return new(big.Int).Mul(new(big.Int).SetUint64(value), l.h.ScalingFactor())
}

func (l *live) amount(value uint64) token.Amount {
	decimals := int(l.token.Decimals())
	unit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	amt, err := l.token.Amount(new(big.Rat).SetFrac(l.raw(value), unit).FloatString(decimals))
	require.NoError(l.t, err)
	return amt
}

func (l *live) balance() *big.Int {
	amt, err := l.token.BalanceOf(l.ctx, l.owner.Address())
	require.NoError(l.t, err)
	return amt.Raw()
}

func (l *live) contract() (body [20]byte) {
	copy(body[:], l.h.Contract().Bytes()[1:])
	return body
}

// send simulates, signs and broadcasts a call and waits for its receipt.
func (l *live) send(what string, req *tronlib.ContractTx) *tronlib.Receipt {
	l.t.Helper()
	est, err := req.Simulate(l.ctx)
	require.NoError(l.t, err, what)
	require.Empty(l.t, est.Code, "%s: %s", what, est.Revert)
	// Energy may cost up to 420 SUN a unit; the limit is not the price paid.
	req, err = req.WithFeeLimit(tronlib.SUN(est.Energy*420*6/5 + 1_000_000))
	require.NoError(l.t, err, what)
	signed, err := req.Sign(l.owner)
	require.NoError(l.t, err, what)
	sent, err := l.cli.Broadcast(l.ctx, signed)
	require.NoError(l.t, err, what)
	require.True(l.t, sent.OK(), "%s: %s %s", what, sent.NodeCode, sent.Revert)
	rec, err := l.cli.Wait(l.ctx, sent.TxID)
	require.NoError(l.t, err, what)
	require.True(l.t, rec.OK(), "%s %s: %s %s", what, rec.TxID, rec.NodeCode, rec.Revert)
	l.t.Logf("%-17s %s block %d, %d energy simulated", what, rec.TxID, rec.BlockNum, est.Energy)
	return rec
}

// submit sends a built call and credits the new notes to their recipients.
func (l *live) submit(what string, call *zk.Call, to ...*liveWallet) *tronlib.Receipt {
	l.t.Helper()
	for _, nf := range call.Nullifiers() {
		spent, err := l.h.IsSpent(l.ctx, nf)
		require.NoError(l.t, err)
		require.False(l.t, spent, "%s: note is already spent", what)
	}
	req, err := l.h.Tx(l.ctx, l.owner.Address(), call)
	require.NoError(l.t, err, what)
	rec := l.send(what, req)
	l.blocks = append(l.blocks, rec.BlockNum)
	events, err := l.h.ReceiptEvents(rec)
	require.NoError(l.t, err, what)
	require.Len(l.t, events.Leaves, len(call.Notes()), what)
	require.Len(l.t, events.Spent, len(call.Nullifiers()), what)
	seen := map[*liveWallet]bool{}
	for _, w := range to {
		if seen[w] {
			continue
		}
		seen[w] = true
		notes, err := events.Incoming(w.key.IncomingViewingKey())
		require.NoError(l.t, err)
		for _, n := range notes {
			w.unspent = append(w.unspent, n)
			w.received = append(w.received, n.Note.Value)
		}
	}
	for _, nf := range call.Nullifiers() {
		spent, err := l.h.IsSpent(l.ctx, nf)
		require.NoError(l.t, err)
		require.True(l.t, spent, "%s: nullifier is not on chain", what)
	}
	if len(call.Nullifiers()) > 0 {
		again, err := l.h.Tx(l.ctx, l.owner.Address(), call)
		require.NoError(l.t, err)
		est, err := again.Simulate(l.ctx)
		require.NoError(l.t, err)
		require.NotEmpty(l.t, est.Code, "%s: a second spend of the same note must revert", what)
	}
	return rec
}

// take removes an unspent note of the given value and fetches its path.
func (l *live) take(w *liveWallet, value uint64) zk.SpendInput {
	l.t.Helper()
	for i, n := range w.unspent {
		if n.Note.Value == value {
			w.unspent = append(w.unspent[:i:i], w.unspent[i+1:]...)
			path, err := l.h.Path(l.ctx, n.Position)
			require.NoError(l.t, err)
			return zk.SpendInput{Note: n.Note, Position: n.Position, Path: path}
		}
	}
	require.Failf(l.t, "no note", "wallet %s has no unspent note of %d", w.name, value)
	return zk.SpendInput{}
}

func (l *live) memo() zk.Memo {
	memo, err := zk.NewMemoString("tronlib live test")
	require.NoError(l.t, err)
	return memo
}

func (l *live) mint(to *liveWallet, value uint64) {
	l.t.Helper()
	call, err := zk.BuildMint(l.ctx, l.prover, zk.MintInput{
		Contract: l.contract(), ScalingFactor: l.h.ScalingFactor(), To: to.address, Value: value,
		Memo: l.memo(), Ovk: to.key.OutgoingViewingKey(),
	})
	require.NoError(l.t, err)
	l.submit("mint", call, to)
}

func (l *live) transfer(what string, from *liveWallet, spend []uint64, outputs ...pay) {
	l.t.Helper()
	in := zk.TransferInput{Contract: l.contract(), Key: from.key}
	for _, v := range spend {
		in.Spends = append(in.Spends, l.take(from, v))
	}
	var to []*liveWallet
	for _, o := range outputs {
		in.Outputs = append(in.Outputs, zk.Payment{To: o.to.address, Value: o.value, Memo: l.memo()})
		to = append(to, o.to)
	}
	call, err := zk.BuildTransfer(l.ctx, l.prover, in)
	require.NoError(l.t, err, what)
	l.submit(what, call, to...)
}

// burn spends the note of the given size, pays value to the owner and returns
// the rest to the wallet.
func (l *live) burn(w *liveWallet, note, value uint64) {
	l.t.Helper()
	in := zk.BurnInput{
		Contract: l.contract(), ScalingFactor: l.h.ScalingFactor(), Key: w.key, Spend: l.take(w, note), Value: value,
	}
	copy(in.PayTo[:], l.owner.Address().Bytes()[1:])
	what := "burn"
	if note > value {
		what = "burn with change"
		in.Change = &zk.Payment{To: w.address, Value: note - value, Memo: l.memo()}
	}
	call, err := zk.BuildBurn(l.ctx, l.prover, in)
	require.NoError(l.t, err, what)
	l.submit(what, call, w)
	w.burned = append(w.burned, value)
}

// rescan reads the solidified blocks again with viewing keys alone.
func (l *live) rescan(wallets ...*liveWallet) {
	l.t.Helper()
	last := l.blocks[len(l.blocks)-1]
	for {
		head, err := l.cli.SolidHead(l.ctx)
		require.NoError(l.t, err)
		if head >= last {
			break
		}
		select {
		case <-l.ctx.Done():
			require.NoError(l.t, l.ctx.Err(), "waiting for block %d to solidify", last)
		case <-time.After(3 * time.Second):
		}
	}
	type found struct{ received, burned []uint64 }
	got := make([]found, len(wallets))
	scanned := map[uint64]bool{}
	for _, number := range l.blocks {
		if scanned[number] {
			continue
		}
		scanned[number] = true
		_, events, err := l.h.Events(l.ctx, number)
		require.NoError(l.t, err, "block %d", number)
		for i, w := range wallets {
			notes, err := events.Incoming(w.key.IncomingViewingKey())
			require.NoError(l.t, err)
			for _, n := range notes {
				got[i].received = append(got[i].received, n.Note.Value)
				assert.Equal(l.t, "tronlib live test", n.Note.Memo.Text())
			}
			burns, err := events.OpenBurns(w.key.OutgoingViewingKey())
			require.NoError(l.t, err)
			for _, burn := range burns {
				value, err := zk.NoteValue(burn.Raw, l.h.ScalingFactor())
				require.NoError(l.t, err)
				got[i].burned = append(got[i].burned, value)
				assert.Equal(l.t, l.owner.Address(), burn.PayTo)
			}
		}
	}
	for i, w := range wallets {
		assert.Equal(l.t, w.received, got[i].received, "wallet %s: notes received", w.name)
		assert.Equal(l.t, w.burned, got[i].burned, "wallet %s: burns", w.name)
		assert.Empty(l.t, w.unspent, "wallet %s: notes left", w.name)
	}
}
