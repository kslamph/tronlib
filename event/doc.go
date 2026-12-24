// Package event decodes TRON transaction log entries into typed event data.
//
// # Registry
//
// Decoding works off a signature registry. The first log topic is the
// keccak-256 of the canonical event signature
// ("Transfer(address,address,uint256)"). The whole 32-byte topic identifies the
// signature — not a prefix of it — and the topic count picks the layout (below). A 4-byte prefix collides often enough to
// matter (two unrelated signatures can share one), and a colliding prefix made
// a log decode against someone else's definition. Decode rejects a first topic
// that is not exactly 32 bytes as malformed.
//
// The registry comes pre-loaded with the built-in ecosystem event definitions
// (the 889-entry curated baseline, including TRC-20's Transfer and Approval,
// plus any contracts captured since), generated from the corpus in
// internal/eventdata/ and auto-registered in init() — decoding is zero-config,
// as in v1. Register additional ABIs with RegisterABIJSON (Solidity JSON ABI) or
// RegisterABIObject (a *core.SmartContract_ABI); BuiltinTRC20 explicitly
// re-asserts the built-in definitions (idempotent, a near no-op after init).
//
// Maintainers extend the corpus with cmd/eventtool: `contracts` snapshots the
// TronScan top-N ranking, `capture` fetches those contracts' on-chain ABIs, and
// `generate` re-renders event/builtin_gen.go. The corpus stores each event's
// full 32-byte signature hash, so a corpus entry and a registry key are the
// same value by construction (see docs/runbook.md).
//
// Indexed parameters are not part of the hashed signature, so two contracts
// can share a topic while disagreeing about which parameters are indexed. The
// registry therefore keys definitions by the signature hash and the number of
// indexed parameters, which a log shows as len(topics)-1:
//
//   - Layouts with different indexed counts coexist (TRC-20 and TRC-721
//     Transfer). A log whose topic count no layout of a known signature has
//     is rejected (contract.arg_mismatch).
//   - Registrations never overwrite silently. A definition that differs only
//     in parameter names keeps the first one; one with the same count but
//     different types or indexed positions makes that key ambiguous, and it
//     then decodes nowhere (event.unknown) rather than guessing a layout.
//   - Definitions can be registered per emitting address with
//     RegisterABIJSONForAddress / RegisterABIObjectForAddress and decoded with
//     DecodeFor / DecodeLenientFor. Address-scoped definitions win for that
//     contract; a signature, or an indexed count of one, that it does not
//     define still resolves through the global registry, so zero-config
//     decoding keeps working.
//     ReplaceABIJSONForAddress and RegisterABIJSONForAddressIfAbsent supersede
//     and defer to earlier registrations for an address.
//
// Events with tuple parameters cannot be registered from an ABI and are
// skipped.
//
// The registry is global mutable state: registrations are process-wide and
// built-in definitions never
// overwrite an explicitly registered one. A package-level registry was chosen
// over receiver-based decoders because log decoding is done opportunistically
// (receipts, streams) where threading a decoder instance through every caller
// costs more than the shared state. Per-address scopes are the escape hatch
// from the sharing that decision implies.
//
// Unlike v1 — which returned a placeholder for unknown signatures — Decode
// returns an error with code tron.CodeEventUnknown when no definition matches
// or when the match is ambiguous. Decode errors are *tron.Error; malformed log
// shapes and data that doesn't match the registered ABI types carry
// tron.CodeContractArgMismatch, so callers can distinguish "unknown event" from
// "known event, corrupt log". DecodeLenient is the tolerant variant: it
// materializes unknown and ambiguous signatures as a Log with an empty
// EventName and the raw Topics/Data preserved, so receipt consumers never drop
// logs they cannot name. Receipt.Logs and Events() use DecodeLenientFor for
// exactly that reason, with the emitting address as the scope.
//
// # Quick Start
//
//	log, err := event.Decode(topics, data) // zero-config: built-ins pre-registered
//	// log.EventName == "Transfer", log.Parameters[i].Value is the decoded value
//
//	// A contract whose ABI is known, or whose layout the global registry
//	// cannot settle, decodes through its address instead:
//	event.RegisterABIJSONForAddress(contract, abiJSON)
//	log, err := event.DecodeFor(contract, topics, data)
//
// # Parameters
//
// Parameters are returned in the event's declared input order. Indexed
// parameters are decoded from topics[1:], non-indexed from the data blob
// via standard ABI decoding. Values are typed: address → tron.Address,
// integers → *big.Int, bool → bool, string → string, bytesN/bytes → []byte.
// Tuple and array parameters pass through as geth-decoded Go shapes
// (go-ethereum's representation for tuples and slices for arrays) without
// further mapping.
package event
