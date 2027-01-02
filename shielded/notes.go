package shielded

import (
	"errors"
	"fmt"
	"math/big"

	zk "github.com/kslamph/tron-zksnark/shielded"

	"github.com/kslamph/tronlib/v2/tron"
)

// ReceivedNote is one note recovered with an incoming viewing key, with the
// tree position that spends it and the transaction that created it.
type ReceivedNote struct {
	Note     zk.Note
	Position uint64
	TxID     string // 64 hex characters
}

// SentNote is one note recovered with an outgoing viewing key, with the tree
// position that spends it and the transaction that created it.
type SentNote struct {
	Note     zk.Note
	Position uint64
	TxID     string // 64 hex characters
}

// Incoming decrypts the Events' leaves with an incoming viewing key,
// returning the notes addressed to it, in log order. It performs no I/O and
// the key never leaves the caller.
//
// A leaf with zk.ErrNotMine or zk.ErrMalformed — a stranger's note, or one
// anybody crafted for this key — is skipped: it must never stop a scan. An
// invalid key is key.invalid.
func (e *Events) Incoming(k zk.IncomingViewingKey) ([]ReceivedNote, error) {
	const op = "shielded.Events.Incoming"
	if e == nil {
		return nil, nilEvents(op)
	}
	if k.Equal(zk.IncomingViewingKey{}) {
		return nil, openErr(op, fmt.Errorf("%w: incoming viewing key is not set", zk.ErrInvalidKey))
	}
	var out []ReceivedNote
	for _, leaf := range e.Leaves {
		note, err := k.Open(leaf.Leaf)
		if skipOpen(err) {
			continue
		}
		if err != nil {
			return nil, openErr(op, err)
		}
		out = append(out, ReceivedNote{Note: *note, Position: leaf.Position, TxID: leaf.TxID})
	}
	return out, nil
}

// Outgoing decrypts the Events' leaves with an outgoing viewing key,
// returning the notes its owner sent, in log order. It performs no I/O and
// the key never leaves the caller.
//
// Skipping and invalid-key handling are those of Incoming.
func (e *Events) Outgoing(k zk.OutgoingViewingKey) ([]SentNote, error) {
	const op = "shielded.Events.Outgoing"
	if e == nil {
		return nil, nilEvents(op)
	}
	if k.Equal(zk.OutgoingViewingKey{}) {
		return nil, openErr(op, fmt.Errorf("%w: outgoing viewing key is not set", zk.ErrInvalidKey))
	}
	var out []SentNote
	for _, leaf := range e.Leaves {
		sent, err := k.Open(leaf.Leaf)
		if skipOpen(err) {
			continue
		}
		if err != nil {
			return nil, openErr(op, err)
		}
		out = append(out, SentNote{Note: sent.Note, Position: leaf.Position, TxID: leaf.TxID})
	}
	return out, nil
}

// OpenBurns returns the Events' burns whose audit record opens under an
// outgoing viewing key: the burns this key's owner made, in log order. It
// performs no I/O and the key never leaves the caller.
//
// A record with zk.ErrNotMine or zk.ErrMalformed is skipped, as in Incoming.
// An invalid key is key.invalid.
func (e *Events) OpenBurns(k zk.OutgoingViewingKey) ([]Burn, error) {
	const op = "shielded.Events.OpenBurns"
	if e == nil {
		return nil, nilEvents(op)
	}
	if k.Equal(zk.OutgoingViewingKey{}) {
		return nil, openErr(op, fmt.Errorf("%w: outgoing viewing key is not set", zk.ErrInvalidKey))
	}
	var out []Burn
	for _, burn := range e.Burns {
		var payTo [20]byte
		if b := burn.PayTo.Bytes(); len(b) == 21 {
			copy(payTo[:], b[1:])
		}
		err := k.OpenBurn(burn.Nullifier, burn.Raw, payTo, burn.Record)
		if skipOpen(err) {
			continue
		}
		if err != nil {
			return nil, openErr(op, err)
		}
		cp := burn
		if cp.Raw != nil {
			cp.Raw = new(big.Int).Set(cp.Raw)
		}
		out = append(out, cp)
	}
	return out, nil
}

// skipOpen reports whether an Open failure concerns only this leaf or
// record, so a scan carries on past it.
func skipOpen(err error) bool {
	return errors.Is(err, zk.ErrNotMine) || errors.Is(err, zk.ErrMalformed)
}

// openErr classifies an Open failure that is not skippable. An invalid key
// is the branchable case; anything else (a burn with no usable amount, say)
// fails the whole call rather than silently producing a shorter list.
func openErr(op string, err error) error {
	if errors.Is(err, zk.ErrInvalidKey) {
		return &tron.Error{Code: tron.CodeKeyInvalid, Op: op, Hint: "the viewing key is not set or invalid; pass a key built by tron-zksnark (NewIncomingViewingKey, NewOutgoingViewingKey, or a spending key's derivation)", Cause: err}
	}
	return &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "a leaf or burn record could not be opened for a reason other than ownership", Cause: err}
}

func nilEvents(op string) error {
	return &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "events is nil; pass the Events returned by Events or ReceiptEvents"}
}
