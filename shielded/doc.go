// Package shielded is the online part of shielded TRC-20: it reads a
// shielded token contract and its solidified events over a node connection,
// and turns built calls from github.com/kslamph/tron-zksnark/shielded into
// transactions. The cryptography itself — keys, notes, proofs and call
// building — lives in that module and is imported only here: nothing else in
// tronlib, including the root facade, imports it, so ordinary users never
// compile it.
//
// The implementation has not been audited. Use it with amounts you can
// afford to lose.
//
// # Head state and solidified state
//
// Path, IsSpent and LeafCount read head state: against a node that is behind,
// they can lag the chain tip. Events reads one solidified block, like
// scan.Transfers: it lags inclusion by about a minute, but the block is
// final. The two are deliberately kept apart — a wallet that has just
// broadcast a mint learns the new note's position immediately through
// ReceiptEvents on the transaction's Wait receipt (a Broadcast receipt
// carries no logs; Wait's does), without waiting for the block to solidify,
// while a scanner crediting deposits uses Events on solidified blocks only.
//
// # Keys and privacy
//
// Spending and viewing keys never appear in an argument of a method that
// performs I/O: Handle holds no key, and the pure methods on Events
// (Incoming, Outgoing, OpenBurns) do the decryption locally. Two things do
// leak to the node. Path asks the node for a leaf's Merkle path, which tells
// the node which note is about to be spent; a caller who minds can read the
// path another way and keep it out of this package entirely. And every read
// reveals which contract's events are being scanned, which is inherent to
// the query.
//
// # Spending
//
// A mint moves transparent tokens from its caller, who must first approve
// the shielded contract on the underlying TRC-20 (see token.Handle.Approve).
// Shielded calls are energy-hungry: Tx builds through the ordinary contract
// builder, so the default fee limit is tx.DefaultFeeLimit (150 TRX). Estimate
// the built transaction and raise it with (*tx.ContractTx).WithFeeLimit
// before signing when the estimate exceeds it; proving itself is offline and
// costs no energy.
//
// Decide whether a note is spent from its nullifier — IsSpent, or the spent
// nullifiers in Events — never from a transaction's status. A burn's record
// is not covered by the call's signatures, so another party can submit the
// same burn first: the recipient is still paid, but your transaction reverts,
// and only the nullifier on chain tells the truth.
package shielded
