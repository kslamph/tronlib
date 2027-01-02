package shielded

import (
	"bytes"
	"context"
	"fmt"
	"math/big"

	zk "github.com/kslamph/tron-zksnark/shielded"

	"github.com/kslamph/tronlib/v2/scan"
	"github.com/kslamph/tronlib/v2/tron"
	"github.com/kslamph/tronlib/v2/tx"
)

// Leaf is one new note entered in the tree: a MintNewLeaf, TransferNewLeaf
// or BurnNewLeaf log, decoded from its raw data.
type Leaf struct {
	zk.Leaf
	TxID string // 64 hex characters of the emitting transaction
}

// Spend is one NoteSpent log: a nullifier published when its note was spent.
type Spend struct {
	Nullifier zk.Nullifier
	TxID      string // 64 hex characters
}

// Burn is one TokenBurn log, paired with the nullifier its transaction spent
// (see Events).
type Burn struct {
	TxID      string // 64 hex characters
	Nullifier zk.Nullifier
	PayTo     tron.Address // transparent recipient account
	Raw       *big.Int     // amount burned, in raw TRC-20 base units
	Record    [96]byte     // the burn audit record (SPEC T10)
}

// Events is everything shielded logs in one source: the notes created, the
// nullifiers spent and the burns, each in log order. Logs from other
// contracts and topics this package does not classify (TokenMint, Transfer)
// are not represented.
type Events struct {
	Leaves []Leaf
	Spent  []Spend
	Burns  []Burn
}

// Events returns the shielded events of the one solidified block with the
// given number: the leaves, spends and burns its successful transactions
// emitted from this Handle's contract. It queries the network.
//
// The read fails closed like scan.Transfers: on any error the BlockRef is
// zero and the Events nil. In particular, a log whose data does not have the
// shielded encoding, or a TokenBurn with no earlier NoteSpent in its
// transaction, is chain.unavailable — a damaged node answer, never a shorter
// list. Advance a scanner past a block only after Events returned no error.
func (h *Handle) Events(ctx context.Context, number uint64) (scan.BlockRef, *Events, error) {
	const op = "shielded.Handle.Events"
	if err := h.ready(op); err != nil {
		return scan.BlockRef{}, nil, err
	}
	ref, logs, err := scan.Logs(ctx, h.cp, number, []tron.Address{h.contract})
	if err != nil {
		return scan.BlockRef{}, nil, err
	}
	ev, err := h.classify(op, logs)
	if err != nil {
		return scan.BlockRef{}, nil, err
	}
	return ref, ev, nil
}

// ReceiptEvents returns the shielded events of one transaction from its
// receipt: the same classification Events applies to a block, over the
// receipt's logs. That is how a wallet learns the position of a note right
// after its transaction, before the including block solidifies. It performs
// no I/O.
//
// The receipt must carry logs. A Wait (or WaitForSolid) receipt does; a
// Broadcast receipt does not, it names the txid only. Every shielded call
// emits logs, so a receipt without any is tx.invalid_argument.
//
// A receipt that is not a success is an error carrying the receipt's code:
// a failed transaction's logs must not be read as shielded events.
func (h *Handle) ReceiptEvents(r *tx.Receipt) (*Events, error) {
	const op = "shielded.Handle.ReceiptEvents"
	if err := h.ready(op); err != nil {
		return nil, err
	}
	if r == nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "receipt is nil; pass a Wait receipt carrying the transaction's logs"}
	}
	if !r.OK() {
		return nil, &tron.Error{Code: r.Code, Op: op, TxID: r.TxID, Hint: "the receipt is not a success; its transaction emitted no shielded events"}
	}
	if len(r.Logs) == 0 {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, TxID: r.TxID, Hint: "the receipt has no logs; pass the receipt of Wait, not of Broadcast"}
	}
	logs := make([]scan.Log, len(r.Logs))
	for i, lg := range r.Logs {
		logs[i] = scan.Log{TxID: r.TxID, Contract: lg.Address, Topics: lg.Topics, Data: lg.Data}
	}
	return h.classify(op, logs)
}

// classify decodes shielded logs in order. A burn logs NoteSpent before
// TokenBurn in the same transaction, so each TokenBurn is paired with the
// latest unpaired NoteSpent of its transaction; a TokenBurn with none is
// damaged data. Unpaired spends are ordinary transfers.
func (h *Handle) classify(op string, logs []scan.Log) (*Events, error) {
	ev := &Events{}
	unpaired := make(map[string][]zk.Nullifier)
	for _, lg := range logs {
		if lg.Contract != h.contract || len(lg.Topics) == 0 {
			continue
		}
		topic := lg.Topics[0]
		switch {
		case isTopic(topic, zk.MintNewLeafTopic()), isTopic(topic, zk.TransferNewLeafTopic()), isTopic(topic, zk.BurnNewLeafTopic()):
			leaf, err := zk.ParseNewLeaf(lg.Data)
			if err != nil {
				return nil, damaged(op, lg.TxID, "a new-leaf log", err)
			}
			ev.Leaves = append(ev.Leaves, Leaf{Leaf: leaf, TxID: lg.TxID})
		case isTopic(topic, zk.NoteSpentTopic()):
			nf, err := zk.ParseNoteSpent(lg.Data)
			if err != nil {
				return nil, damaged(op, lg.TxID, "a NoteSpent log", err)
			}
			ev.Spent = append(ev.Spent, Spend{Nullifier: nf, TxID: lg.TxID})
			unpaired[lg.TxID] = append(unpaired[lg.TxID], nf)
		case isTopic(topic, zk.TokenBurnTopic()):
			burn, err := parseBurn(op, lg, unpaired[lg.TxID])
			if err != nil {
				return nil, err
			}
			unpaired[lg.TxID] = unpaired[lg.TxID][:len(unpaired[lg.TxID])-1]
			ev.Burns = append(ev.Burns, burn)
		default:
			// Another event of this contract (TokenMint, Transfer): not
			// a shielded leaf, spend or burn.
		}
	}
	return ev, nil
}

// parseBurn decodes one TokenBurn log and pairs it with the latest unpaired
// spend of its transaction, which the caller then pops.
func parseBurn(op string, lg scan.Log, unpaired []zk.Nullifier) (Burn, error) {
	tb, err := zk.ParseTokenBurn(lg.Data)
	if err != nil {
		return Burn{}, damaged(op, lg.TxID, "a TokenBurn log", err)
	}
	if len(unpaired) == 0 {
		return Burn{}, &tron.Error{
			Code: tron.CodeChainUnavailable, Op: op, TxID: lg.TxID,
			Hint: fmt.Sprintf("TokenBurn in transaction %s has no preceding NoteSpent in the same transaction; the node's answer is damaged", lg.TxID),
		}
	}
	payTo, err := tron.AddressFromBytes(append([]byte{0x41}, tb.PayTo[:]...))
	if err != nil {
		return Burn{}, damaged(op, lg.TxID, "a TokenBurn log", err)
	}
	return Burn{
		TxID:      lg.TxID,
		Nullifier: unpaired[len(unpaired)-1],
		PayTo:     payTo,
		Raw:       new(big.Int).Set(tb.Raw),
		Record:    tb.Record.Bytes(),
	}, nil
}

func isTopic(topic []byte, want [32]byte) bool {
	return bytes.Equal(topic, want[:])
}

// damaged reports log data of the wrong shape: the contract never emits it,
// so the node's answer is damaged and the whole read fails.
func damaged(op, txID, what string, cause error) error {
	return &tron.Error{
		Code: tron.CodeChainUnavailable, Op: op, TxID: txID, Cause: cause,
		Hint: fmt.Sprintf("%s in transaction %s does not have the shielded encoding; the node's answer is damaged", what, txID),
	}
}
