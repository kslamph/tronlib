package shielded

import (
	"encoding/hex"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/kslamph/tron-zksnark/sapling"
	zk "github.com/kslamph/tron-zksnark/shielded"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
	"github.com/kslamph/tronlib/v2/tx"
)

func TestNewRejectsBadInputs(t *testing.T) {
	v := loadVectors(t)
	down := status.Error(codes.Unavailable, "down")
	cases := map[string]struct {
		mutate  func(*fakeServer)
		querier func(t *testing.T) (*Handle, error)
		code    tron.Code
	}{
		"nil provider": {
			querier: func(t *testing.T) (*Handle, error) {
				return New(t.Context(), nil, v.contract(t))
			},
			code: tron.CodeChainConnection,
		},
		"zero contract": {
			querier: func(t *testing.T) (*Handle, error) {
				return New(t.Context(), newClient(t, &fakeServer{}), tron.Address{})
			},
			code: tron.CodeAddressInvalid,
		},
		"short scaling factor": {
			mutate: func(f *fakeServer) { f.scalingRaw = make([]byte, 31) },
			code:   tron.CodeContractBadMetadata,
		},
		"zero scaling factor": {
			mutate: func(f *fakeServer) { f.scalingRaw = wordOf(big.NewInt(0)) },
			code:   tron.CodeContractBadMetadata,
		},
		"scaling factor node down": {
			mutate: func(f *fakeServer) { f.scalingErr = down },
			code:   tron.CodeChainUnavailable,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.querier != nil {
				h, err := tc.querier(t)
				assert.Nil(t, h)
				require.Error(t, err)
				assert.True(t, tron.HasCode(err, tc.code), "%v", err)
				return
			}
			f := &fakeServer{}
			tc.mutate(f)
			h, err := New(t.Context(), newClient(t, f), v.contract(t))
			assert.Nil(t, h)
			require.Error(t, err)
			assert.True(t, tron.HasCode(err, tc.code), "%v", err)
		})
	}
}

func TestHandleReadsScalingFactorOnce(t *testing.T) {
	v := loadVectors(t)
	f := &fakeServer{}
	h := newHandle(t, v, f)
	assert.Equal(t, v.contract(t), h.Contract())
	got := h.ScalingFactor()
	require.NotNil(t, got)
	assert.Equal(t, big.NewInt(10), got)
	got.SetInt64(999) // mutating the copy must not corrupt the handle
	assert.Equal(t, big.NewInt(10), h.ScalingFactor())
	// Exactly one scalingFactor() constant call, from New: reads are served
	// from the stored factor.
	scalingCalls := 0
	for _, data := range f.captured() {
		if equalBytes(data[:4], selScalingFactor) {
			scalingCalls++
		}
	}
	assert.Equal(t, 1, scalingCalls)
}

func TestPathReversesSiblings(t *testing.T) {
	v := loadVectors(t)
	f := &fakeServer{}
	h := newHandle(t, v, f)
	path, err := h.Path(t.Context(), 7)
	require.NoError(t, err)
	assert.Equal(t, fill32array(0xaa), path.Root)
	for i, sib := range path.Siblings {
		// Root-first sibling i is filled with byte(i); leaf-first reverses.
		assert.Equal(t, fill32array(byte(31-i)), sib, "sibling %d", i)
	}
	// The constant call asked for position 7.
	calls := f.captured()
	require.NotEmpty(t, calls)
	last := calls[len(calls)-1]
	assert.Equal(t, selGetPath, last[:4])
	assert.Equal(t, wordOf(big.NewInt(7)), last[4:])
}

func TestPathFailures(t *testing.T) {
	v := loadVectors(t)
	cases := map[string]struct {
		mutate func(*fakeServer)
		code   tron.Code
	}{
		"damaged answer": {
			mutate: func(f *fakeServer) { f.pathRaw = make([]byte, 100) },
			code:   tron.CodeChainUnavailable,
		},
		"node down": {
			mutate: func(f *fakeServer) { f.pathErr = status.Error(codes.Unavailable, "down") },
			code:   tron.CodeChainUnavailable,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeServer{}
			tc.mutate(f)
			h := newHandle(t, v, f)
			_, err := h.Path(t.Context(), 0)
			require.Error(t, err)
			assert.True(t, tron.HasCode(err, tc.code), "%v", err)
			if name == "damaged answer" {
				assert.True(t, errors.Is(err, zk.ErrEncoding), "%v", err)
				assert.Contains(t, tron.ErrorOf(err).Hint, "getPath(0)")
			}
		})
	}
}

func TestIsSpent(t *testing.T) {
	v := loadVectors(t)
	burn := v.tx("burn11")
	spentNF, err := hex.DecodeString(burn.Spends[0])
	require.NoError(t, err)

	t.Run("spent and unspent", func(t *testing.T) {
		f := &fakeServer{nullified: map[string]bool{string(spentNF): true}}
		h := newHandle(t, v, f)
		var nf zk.Nullifier
		copy(nf[:], spentNF)
		spent, err := h.IsSpent(t.Context(), nf)
		require.NoError(t, err)
		assert.True(t, spent)

		spent, err = h.IsSpent(t.Context(), zk.Nullifier{})
		require.NoError(t, err)
		assert.False(t, spent)
	})

	cases := map[string]struct {
		mutate func(*fakeServer)
		code   tron.Code
	}{
		"node down is an error, never unspent": {
			mutate: func(f *fakeServer) { f.nullifierErr = status.Error(codes.Unavailable, "down") },
			code:   tron.CodeChainUnavailable,
		},
		"short answer": {
			mutate: func(f *fakeServer) { f.nullifierRaw = make([]byte, 31) },
			code:   tron.CodeContractBadMetadata,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeServer{}
			tc.mutate(f)
			h := newHandle(t, v, f)
			spent, err := h.IsSpent(t.Context(), zk.Nullifier{})
			assert.False(t, spent)
			require.Error(t, err)
			assert.True(t, tron.HasCode(err, tc.code), "%v", err)
		})
	}
}

func TestLeafCount(t *testing.T) {
	v := loadVectors(t)
	n, err := newHandle(t, v, &fakeServer{}).LeafCount(t.Context())
	require.NoError(t, err)
	assert.Equal(t, uint64(42), n)

	maxWord := wordOf(new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1)))
	for name, raw := range map[string][]byte{"short": make([]byte, 31), "overflow": maxWord} {
		t.Run(name, func(t *testing.T) {
			f := &fakeServer{leafCountRaw: raw}
			_, err := newHandle(t, v, f).LeafCount(t.Context())
			require.Error(t, err)
			assert.True(t, tron.HasCode(err, tron.CodeContractBadMetadata), "%v", err)
		})
	}
	f := &fakeServer{leafCountErr: status.Error(codes.Unavailable, "down")}
	_, err = newHandle(t, v, f).LeafCount(t.Context())
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeChainUnavailable), "%v", err)
}

func TestEventsMintTransferBurn(t *testing.T) {
	v := loadVectors(t)
	h := newHandle(t, v, solidFake(t, v))
	ref, ev, err := h.Events(t.Context(), solidNumber)
	require.NoError(t, err)
	assert.Equal(t, uint64(solidNumber), ref.Number)
	assert.Equal(t, hex.EncodeToString(blockID(solidNumber)), ref.ID)
	require.NotNil(t, ev)

	tx1 := hex.EncodeToString(fill32(1))
	tx2 := hex.EncodeToString(fill32(2))
	tx3 := hex.EncodeToString(fill32(3))
	require.Len(t, ev.Leaves, 4)
	assert.Equal(t, []uint64{0, 1, 2, 3}, []uint64{ev.Leaves[0].Position, ev.Leaves[1].Position, ev.Leaves[2].Position, ev.Leaves[3].Position})
	assert.Equal(t, []string{tx1, tx2, tx2, tx3}, []string{ev.Leaves[0].TxID, ev.Leaves[1].TxID, ev.Leaves[2].TxID, ev.Leaves[3].TxID})

	transfer := v.tx("transfer22")
	burn := v.tx("burn11")
	require.Len(t, ev.Spent, 3)
	for i, want := range []string{transfer.Spends[0], transfer.Spends[1], burn.Spends[0]} {
		assert.Equal(t, want, nfHex(ev.Spent[i].Nullifier), "spend %d", i)
	}

	require.Len(t, ev.Burns, 1)
	b := ev.Burns[0]
	assert.Equal(t, tx3, b.TxID)
	assert.Equal(t, burn.Burn.Nullifier, nfHex(b.Nullifier))
	assert.Equal(t, "650", b.Raw.String())
	payTo, err := tron.AddressFromHex(burn.Burn.PayTo)
	require.NoError(t, err)
	assert.Equal(t, payTo, b.PayTo)
	assert.Equal(t, burn.Burn.Record, hex.EncodeToString(b.Record[:]))

	// Decrypting with the vectors' keys recovers every expected note.
	incoming, err := ev.Incoming(v.ivk(t))
	require.NoError(t, err)
	require.Len(t, incoming, 4)
	values := make([]uint64, len(incoming))
	for i, n := range incoming {
		values[i] = n.Note.Value
	}
	assert.Equal(t, []uint64{100, 60, 15, 25}, values)
	assert.Equal(t, tx1, incoming[0].TxID)
	assert.Equal(t, uint64(3), incoming[3].Position)

	outgoing, err := ev.Outgoing(v.ovk(t))
	require.NoError(t, err)
	require.Len(t, outgoing, 4)
	assert.Equal(t, values[0], outgoing[0].Note.Value)

	burns, err := ev.OpenBurns(v.ovk(t))
	require.NoError(t, err)
	require.Len(t, burns, 1)
	assert.Equal(t, b.Nullifier, burns[0].Nullifier)
}

func TestEventsDecryptWithWrongKeys(t *testing.T) {
	v := loadVectors(t)
	h := newHandle(t, v, solidFake(t, v))
	_, ev, err := h.Events(t.Context(), solidNumber)
	require.NoError(t, err)

	sk, err := zk.NewSpendingKey(fill32array(9))
	require.NoError(t, err)
	incoming, err := ev.Incoming(sk.IncomingViewingKey())
	require.NoError(t, err)
	assert.Empty(t, incoming)

	outgoing, err := ev.Outgoing(zk.NewOutgoingViewingKey(fill32array(9)))
	require.NoError(t, err)
	assert.Empty(t, outgoing)

	burns, err := ev.OpenBurns(zk.NewOutgoingViewingKey(fill32array(9)))
	require.NoError(t, err)
	assert.Empty(t, burns)
}

func TestEventsCases(t *testing.T) {
	v := loadVectors(t)
	c := v.contract(t)
	cases := map[string]struct {
		mutate     func(*fakeServer)
		wantLeaves int
		wantCode   tron.Code // "" means success
	}{
		"wrong contract mint is ignored": {
			mutate: func(f *fakeServer) {
				f.infos[0].Log[0].Address = otherContract.Bytes()[1:]
			},
			wantLeaves: 3,
		},
		"failed transaction is excluded": {
			mutate: func(f *fakeServer) {
				f.infos[0].Result = core.TransactionInfo_FAILED
			},
			wantLeaves: 3,
		},
		"garbage leaf for nobody is skipped": {
			mutate: func(f *fakeServer) {
				data := append(wordOf(big.NewInt(9)), make([]byte, 768)...)
				for i := 32; i < len(data); i++ {
					data[i] = 0xab
				}
				f.block.Transactions = append(f.block.Transactions, solidBlockTx(4))
				f.infos = append(f.infos, solidInfo(4, logOf(c, zk.MintNewLeafTopic(), data)))
			},
			wantLeaves: 5, // present in Events; the decrypt assertions below skip it
		},
		"missing info fails closed": {
			mutate:   func(f *fakeServer) { f.infos = f.infos[:2] },
			wantCode: tron.CodeChainUnavailable,
		},
		"truncated leaf data": {
			mutate:   func(f *fakeServer) { f.infos[0].Log[0].Data = f.infos[0].Log[0].Data[:799] },
			wantCode: tron.CodeChainUnavailable,
		},
		"truncated spend data": {
			mutate:   func(f *fakeServer) { f.infos[1].Log[0].Data = f.infos[1].Log[0].Data[:31] },
			wantCode: tron.CodeChainUnavailable,
		},
		"truncated burn data": {
			mutate:   func(f *fakeServer) { f.infos[2].Log[2].Data = f.infos[2].Log[2].Data[:159] },
			wantCode: tron.CodeChainUnavailable,
		},
		"burn without NoteSpent": {
			mutate: func(f *fakeServer) {
				f.infos[2].Log = f.infos[2].Log[1:]
			},
			wantCode: tron.CodeChainUnavailable,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := solidFake(t, v)
			tc.mutate(f)
			h := newHandle(t, v, f)
			ref, ev, err := h.Events(t.Context(), solidNumber)
			if tc.wantCode != "" {
				assert.Equal(t, tron.Code(tc.wantCode), tron.ErrorOf(err).Code)
				assert.True(t, tron.HasCode(err, tc.wantCode), "%v", err)
				assert.Zero(t, ref)
				assert.Nil(t, ev)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, ev)
			assert.Len(t, ev.Leaves, tc.wantLeaves)
			if name == "garbage leaf for nobody is skipped" {
				incoming, err := ev.Incoming(v.ivk(t))
				require.NoError(t, err)
				assert.Len(t, incoming, 4)
			}
		})
	}
}

func TestReceiptEvents(t *testing.T) {
	v := loadVectors(t)
	c := v.contract(t)
	h := newHandle(t, v, &fakeServer{})
	mint := v.tx("mint01")
	burn := v.tx("burn11")

	t.Run("mint receipt teaches the position at once", func(t *testing.T) {
		r := &tx.Receipt{
			TxID: hex.EncodeToString(fill32(1)),
			Logs: []event.Log{receiptLog(c, zk.MintNewLeafTopic(), leafData(t, mint.Leaves[0]))},
		}
		ev, err := h.ReceiptEvents(r)
		require.NoError(t, err)
		require.Len(t, ev.Leaves, 1)
		assert.Equal(t, uint64(0), ev.Leaves[0].Position)
		notes, err := ev.Incoming(v.ivk(t))
		require.NoError(t, err)
		require.Len(t, notes, 1)
		assert.Equal(t, uint64(100), notes[0].Note.Value)
		assert.Equal(t, r.TxID, notes[0].TxID)
	})

	t.Run("burn receipt pairs spend and burn", func(t *testing.T) {
		r := &tx.Receipt{
			TxID: hex.EncodeToString(fill32(3)),
			Logs: []event.Log{receiptLog(c, zk.NoteSpentTopic(), hexDec(t, burn.Spends[0]))},
		}
		r.Logs = append(r.Logs, receiptLog(c, zk.BurnNewLeafTopic(), leafData(t, burn.Leaves[0])))
		r.Logs = append(r.Logs, receiptLog(c, zk.TokenBurnTopic(), burnData(t, *burn.Burn)))
		ev, err := h.ReceiptEvents(r)
		require.NoError(t, err)
		require.Len(t, ev.Burns, 1)
		burns, err := ev.OpenBurns(v.ovk(t))
		require.NoError(t, err)
		assert.Len(t, burns, 1)
	})

	t.Run("nil receipt", func(t *testing.T) {
		_, err := h.ReceiptEvents(nil)
		require.Error(t, err)
		assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	})
	t.Run("failed receipt", func(t *testing.T) {
		_, err := h.ReceiptEvents(&tx.Receipt{TxID: "ab", Code: tron.CodeReceiptReverted})
		require.Error(t, err)
		assert.True(t, tron.HasCode(err, tron.CodeReceiptReverted), "%v", err)
	})
	t.Run("other contract ignored", func(t *testing.T) {
		r := &tx.Receipt{
			TxID: hex.EncodeToString(fill32(1)),
			Logs: []event.Log{receiptLog(otherContract, zk.MintNewLeafTopic(), leafData(t, mint.Leaves[0]))},
		}
		ev, err := h.ReceiptEvents(r)
		require.NoError(t, err)
		assert.Empty(t, ev.Leaves)
	})
}

func TestInvalidKeysAndSkips(t *testing.T) {
	v := loadVectors(t)
	mint := v.tx("mint01")
	leaf, err := zk.ParseNewLeaf(leafData(t, mint.Leaves[0]))
	require.NoError(t, err)
	ev := &Events{Leaves: []Leaf{{Leaf: leaf, TxID: "tx"}}}

	// Zero-value keys are errors, not empty results.
	_, err = ev.Incoming(zk.IncomingViewingKey{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeKeyInvalid), "%v", err)
	assert.True(t, errors.Is(err, zk.ErrInvalidKey), "%v", err)

	_, err = ev.Outgoing(zk.OutgoingViewingKey{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeKeyInvalid), "%v", err)

	burnEv := &Events{Burns: []Burn{{TxID: "tx", Raw: big.NewInt(1)}}}
	_, err = burnEv.OpenBurns(zk.OutgoingViewingKey{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeKeyInvalid), "%v", err)

	// A leaf whose commitment was tampered with authenticates under the
	// ivk but does not reproduce its cm: ErrMalformed, skipped.
	tampered := leafData(t, mint.Leaves[0])
	tampered[32] ^= 1
	badLeaf, err := zk.ParseNewLeaf(tampered)
	require.NoError(t, err)
	notes, err := (&Events{Leaves: []Leaf{{Leaf: badLeaf, TxID: "tx"}}}).Incoming(v.ivk(t))
	require.NoError(t, err)
	assert.Empty(t, notes)

	// A manually built burn without an amount cannot open.
	_, err = (&Events{Burns: []Burn{{TxID: "tx"}}}).OpenBurns(v.ovk(t))
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)

	// Empty events with a valid key is an empty result.
	notes, err = (&Events{}).Incoming(v.ivk(t))
	require.NoError(t, err)
	assert.Empty(t, notes)

	// An unset key is an error even when there is nothing to decrypt: most
	// scanned blocks are empty, and that must not mask a forgotten key.
	_, err = (&Events{}).Incoming(zk.IncomingViewingKey{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeKeyInvalid), "%v", err)
	_, err = (&Events{}).Outgoing(zk.OutgoingViewingKey{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeKeyInvalid), "%v", err)
	_, err = (&Events{}).OpenBurns(zk.OutgoingViewingKey{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeKeyInvalid), "%v", err)

	// A set all-zero outgoing key is a (known-weak) key, not an unset one.
	_, err = (&Events{}).OpenBurns(zk.NewOutgoingViewingKey([32]byte{}))
	require.NoError(t, err)
}

func TestTxRejectsNilAndMismatchedCalls(t *testing.T) {
	v := loadVectors(t)
	h := newHandle(t, v, &fakeServer{})

	_, err := h.Tx(t.Context(), ownerAddr, nil)
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)

	// The zero Call reports the zero contract, which is not this handle's.
	_, err = h.Tx(t.Context(), ownerAddr, &zk.Call{})
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeShieldedContractMismatch), "%v", err)
}

func TestTxBuildsRealMint(t *testing.T) {
	dir := os.Getenv("TRON_ZKSNARK_PARAMS")
	if dir == "" {
		t.Skip("TRON_ZKSNARK_PARAMS is not set; set it to the directory holding sapling-spend.params and sapling-output.params to run the proving test")
	}
	spend, err := os.Open(filepath.Join(dir, "sapling-spend.params"))
	require.NoError(t, err)
	defer func() { _ = spend.Close() }()
	output, err := os.Open(filepath.Join(dir, "sapling-output.params"))
	require.NoError(t, err)
	defer func() { _ = output.Close() }()
	prover, err := sapling.LoadProver(spend, output)
	require.NoError(t, err)

	v := loadVectors(t)
	d := hexDec(t, v.MintRecipient.D)
	require.Len(t, d, 11)
	var diversifier zk.Diversifier
	copy(diversifier[:], d)
	recipient, err := zk.NewAddress(diversifier, hex32(t, v.MintRecipient.PkD))
	require.NoError(t, err)

	h := newHandle(t, v, &fakeServer{})
	call, err := zk.BuildMint(t.Context(), prover, zk.MintInput{
		Contract:      v.contractBody(t),
		ScalingFactor: h.ScalingFactor(),
		To:            recipient,
		Value:         100,
		Ovk:           v.ovk(t),
	})
	require.NoError(t, err)

	built, err := h.Tx(t.Context(), ownerAddr, call)
	require.NoError(t, err)
	require.NotNil(t, built)
	contracts := built.Transaction().GetRawData().GetContract()
	require.Len(t, contracts, 1)
	trigger := &core.TriggerSmartContract{}
	require.NoError(t, contracts[0].GetParameter().UnmarshalTo(trigger))
	assert.Equal(t, call.Data(), trigger.GetData())
	assert.Equal(t, v.contract(t).Bytes(), trigger.GetContractAddress())
	assert.Equal(t, tx.DefaultFeeLimit, built.FeeLimit())

	other, err := New(t.Context(), newClient(t, &fakeServer{}), otherContract)
	require.NoError(t, err)
	_, err = other.Tx(t.Context(), ownerAddr, call)
	require.Error(t, err)
	assert.True(t, tron.HasCode(err, tron.CodeShieldedContractMismatch), "%v", err)
}

func TestNilAndZeroHandlesDoNotPanic(t *testing.T) {
	var h *Handle
	assert.Equal(t, tron.Address{}, h.Contract())
	assert.Nil(t, h.ScalingFactor())

	_, err := h.Path(t.Context(), 0)
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	_, err = h.IsSpent(t.Context(), zk.Nullifier{})
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	_, err = h.LeafCount(t.Context())
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	_, err = h.Tx(t.Context(), ownerAddr, nil)
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	ref, ev, err := h.Events(t.Context(), 1)
	assert.Zero(t, ref)
	assert.Nil(t, ev)
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	_, err = h.ReceiptEvents(&tx.Receipt{})
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)

	zero := &Handle{}
	_, err = zero.Path(t.Context(), 0)
	assert.True(t, tron.HasCode(err, tron.CodeChainConnection), "%v", err)

	var e *Events
	_, err = e.Incoming(zk.IncomingViewingKey{})
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	_, err = e.Outgoing(zk.OutgoingViewingKey{})
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
	_, err = e.OpenBurns(zk.OutgoingViewingKey{})
	assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "%v", err)
}

func nfHex(nf zk.Nullifier) string {
	b := nf.Bytes()
	return hex.EncodeToString(b[:])
}
