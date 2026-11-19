// Package token is the TRC-20 layer of tronlib v2: a Handle pins one
// token contract with its decimals fetched eagerly at construction, and
// Amount is an exact immutable amount in the token's atomic unit.
//
// # Eager decimals
//
// New performs the decimals() view call once, at construction, through
// v2/contract's Instance. There is no Refresh: the scale is immutable for
// the life of the Handle, so Amount parsing (Handle.Amount) and whole-
// token scaling (Handle.Whole) are pure in-memory operations that never do
// I/O and never need the scale passed. New requires exactly one 32-byte
// ABI word with 31 leading zero bytes and a scale of 0..255 in the last
// byte. Malformed responses fail construction with contract.bad_metadata.
//
// // # Immutable amounts
//
// Amount is a value type over the raw *big.Int: Raw() returns a copy, so
// mutating a returned raw cannot corrupt an Amount, and String() is the
// canonical decimal form (no separators, no rounding, trailing zeros
// trimmed) that round-trips through Handle.Amount. Whole converts
// whole-token counts with the same compile-time safety tron.TRX has: the
// parameter is a plain int64, so float literals and foreign numeric types
// (including tron.SUN) do not compile. Transfer rejects an
// Amount whose decimals do not match the Handle's
// (amount.decimals_mismatch) — a mixed-scale transfer would silently move
// the wrong quantity — and encodes transfer(address,uint256) with the
// amount's raw value.
package token
