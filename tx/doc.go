// Package tx is the v2 transaction pipeline: build → optionally simulate →
// sign → broadcast, expressed as types so each stage's output is the next
// stage's input and illegal transitions do not compile.
//
// # The four kinds
//
// NativeTx (TRX transfer and other non-contract operations), ContractTx
// (TriggerSmartContract — contract calls and all TRC-20 operations), DeployTx
// (CreateSmartContract) and AssetTx (TransferAssetContract, TRC-10 transfers)
// each wrap the pb transaction returned by the node's server-side build RPC
// and carry only the options meaningful for their kind. The builders decide
// the Kind statically; no runtime inspection is involved.
//
// The Tx interface is sealed with the unexported txInternal method: a
// hand-rolled Tx that bypasses the builders (and with them the fee-limit,
// expiration and permission-id defaults) is a compile error. This is pinned
// by a negative-compile fixture in v2/internal/compilecheck.
//
// # The F1 fix
//
// Simulate and EstimateEnergy exist ONLY on *ContractTx, so
// nativeTx.Simulate(ctx) and deployTx.Simulate(ctx) are compile errors — the
// static kind replaces the runtime dispatch v1 could forget.
//
// # Copy-on-write
//
// Every With* option and every Sign call returns a copy and leaves the
// receiver untouched, so multi-signature flows compose as
// tx = tx.Sign(a).Sign(b) and a partially-signed transaction can never be
// shared by accident. Options are part of raw_data, so every With* returns an
// error and rejects an already-signed transaction with tx.already_signed:
// mutating a signed transaction would detach its signatures from the bytes
// they authorize. Set options first, then sign.
//
// # Portable transactions (offline multi-signing)
//
// tx.Encode writes a versioned, self-describing envelope and tx.Decode
// rebuilds the correct concrete kind, carrying partial signatures; Sign and
// AttachSignature add more. Decode cross-checks the declared kind against the
// wrapped contract type, so an importer's type assertion is always sound, and
// refuses duplicate or unrecoverable signatures. SignHash plus
// AttachSignature let a remote or hardware signer produce the signature
// without the private key entering this process.
//
// # Node-built transaction validation
//
// Build functions return rpc.method_failed when the node's transaction differs
// from the request. Each response must contain one contract of the requested
// enum and protobuf Any type. The decoded payload must match the request,
// including nested fields and default values. The transaction must be unsigned
// and free of execution results, memos, scripts, extra authorization,
// and unknown fields in its transaction envelope.
//
// The node supplies the reference block, timestamp, and expiration. The
// builder preserves those fields without independently checking them against
// the chain. ID derives from the final raw data. Extension exposes the original
// node-reported metadata, including its build-time transaction ID.
//
// The initial signing permission is 0 (owner). BuildTransfer,
// BuildTriggerSmartContract, BuildDeploy, and BuildAssetTransfer accept a
// zero fee limit or the 150 TRX DefaultFeeLimit and return DefaultFeeLimit.
// The other builders require a zero fee limit. Use the applicable With
// methods before signing to set a different fee limit, permission, or expiration.
//
// # Cost prediction in two phases
//
// Energy can be previewed before signing (simulation ignores signatures),
// but bandwidth is measured on the exact broadcast bytes and therefore
// only after signing. The API mirrors that order so the convenient call
// is also the correct one:
//
//	build → PreviewCost (energy, pre-sign OK, ContractTx only)
//	      → Sign
//	      → TotalCostOf (all-in total, every kind)
//	      → Broadcast
//
// TotalCostOf runs its bandwidth half first, so calling it pre-sign fails
// fast with tx.invalid_argument — naming the unsigned size and the
// per-signature delta — before any simulation RPC is spent. PreviewCost
// stays valid after signing, but post-sign callers should prefer the
// single all-in call.
//
// # The double-spend rule
//
// When the broadcast RPC has been invoked but returns no node response,
// Broadcast checks the FullNode once if the caller's context is still active.
// If the outcome remains unknown, it returns chain.unconfirmed with the
// TxID, underlying cause and ActionWait. Use Wait with the same TxID and
// a fresh context. Rebuilding and signing before resolving the original
// outcome can spend twice because a replacement has a different TxID.
// A failed lookup or an absent receipt alone does not establish that the
// original transaction failed.
//
// // # Deviations from the node's RPC surface
//
//   - EnergyEstimate carries only Energy: the EstimateEnergy RPC
//     (api.EstimateEnergyMessage) exposes only the penalty-inclusive total (the
//     node already applies the penalty), so a Base/Penalty split would be
//     fabricated. Use ContractTx.Simulate (Estimate.Energy/.Penalty) when the
//     split matters.
//   - EstimateEnergy is the node's CONSERVATIVE fee-limit calculator, not the
//     accurate cost: it returns ~1.5× the actual execution energy. CostPreview
//     uses Simulate.Energy (TriggerConstantContract.EnergyUsed, the accurate
//     dry-run cost) as EnergyNeeded,
//     and the energy→SUN conversion goes through EnergyPrice.CostOf — the pure
//     burn calculator driven by the network's SunPerEnergy parameter, which is
//     independent of any specific contract or transaction.
//   - Estimate.Net is always 0: TriggerConstantContract exposes no bandwidth
//     figure. Receipt.Cost reports actual bandwidth after broadcast.
package tx
