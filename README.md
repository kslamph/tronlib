# TronLib

[![Go Reference](https://pkg.go.dev/badge/github.com/kslamph/tronlib/v2.svg)](https://pkg.go.dev/github.com/kslamph/tronlib/v2)
[![codecov](https://codecov.io/gh/kslamph/tronlib/branch/v2/graph/badge.svg?token=QIN77Y7S2T)](https://codecov.io/gh/kslamph/tronlib/branch/v2)
[![tests](https://github.com/kslamph/tronlib/actions/workflows/tests.yaml/badge.svg?branch=v2)](https://github.com/kslamph/tronlib/actions/workflows/tests.yaml)
[![checks](https://github.com/kslamph/tronlib/actions/workflows/checks.yaml/badge.svg?branch=v2)](https://github.com/kslamph/tronlib/actions/workflows/checks.yaml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)

A typed Go SDK for the TRON blockchain. One import for the happy path,
explicit subpackages when you need the full surface. Human developers and
AI coding agents are equal first-class users — see
[Two audiences](#two-audiences).

- **Module:** `github.com/kslamph/tronlib/v2`
- **Go:** 1.27.1 or newer
- **Transport:** gRPC to a TRON node (`grpc://` plaintext, `grpcs://` TLS); one
  multiplexed connection per endpoint, received messages up to 32 MiB

## Install

```bash
go get github.com/kslamph/tronlib/v2@v2.2.0
```

## Upgrading from v2.1

v2.2.0 has breaking changes:

- **Transactions are built locally.** The node only supplies the reference
  block. Insufficient balance, missing accounts or contracts and permission
  errors now surface in the broadcast `Receipt`, not at build time.
- **One shared gRPC connection.** `ConnProvider` no longer has
  `ReturnConnection`; `WithPool` does nothing.
- **Event definitions belong to a registry**, one per `Client`. The
  package-level `event.Register*` functions are gone. When decoding outside a
  `Client`, pass `tx.WithRegistry` or `contract.WithRegistry`, or custom event
  names are not resolved.
- **Solidified reads need their own endpoint** on public nodes; see
  `WithSolidityEndpoint`.
- An unreachable node is `chain.unavailable`; a refused API key is
  `chain.unauthorized`.
- `PreviewCost` and `TotalCostOf` return an error when the simulated call
  reverts or is rejected.
- A log with surplus data or a non-canonical indexed value appears in a
  receipt without an `EventName`. Do not skip such logs silently.
- `Dial` rejects endpoints with a path, query or userinfo.
- `pb` follows java-tron v4.8.3, which removed the `WalletExtension` service,
  its list and pagination messages (`TransactionList`,
  `TransactionListExtention`, `AccountPaginated`, `TimeMessage`,
  `TimePaginatedMessage`) and the discovery messages `PingMessage`,
  `PongMessage`, `FindNeighbours` and `Neighbours`.

## Quickstart

```go
package main

import (
	"context"
	"fmt"
	"time"

	tronlib "github.com/kslamph/tronlib/v2"
)

func main() {
	// Wait and WaitForSolid poll until the context ends, so always set a
	// deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	// Nile serves WalletSolidity (WaitForSolid) on its own port.
	cli, err := tronlib.Dial(ctx, "grpc://grpc.nile.trongrid.io:50051",
		tronlib.WithSolidityEndpoint("grpc://grpc.nile.trongrid.io:50061"))
	if err != nil {
		panic(err)
	}
	defer cli.Close()

	signer, err := tronlib.KeyFromHex("<private-key-hex>")
	if err != nil {
		panic(err)
	}
	to := tronlib.MustAddress("TBkfmcE7pM8cwxEhATtkMFwAf1FeQcwY9x")

	// Amounts are integer SUN: 1 TRX = 1_000_000 SUN. Wrap literals in
	// tronlib.TRX — a bare 1 here would mean 1 SUN, not 1 TRX.
	transfer, err := cli.Account(signer.Address()).TransferTRX(ctx, to, tronlib.TRX(1))
	if err != nil {
		panic(err)
	}
	signed, err := transfer.Sign(signer)
	if err != nil {
		panic(err)
	}

	rec, err := cli.Broadcast(ctx, signed)
	if err != nil {
		panic(err)
	}
	if !rec.OK() {
		panic("node rejected: " + rec.NodeCode)
	}
	// Inclusion is not finality; WaitForSolid waits for solidification.
	final, err := cli.WaitForSolid(ctx, rec.TxID)
	if err != nil {
		panic(err) // outcome unknown: query rec.TxID again before resending
	}
	if !final.OK() {
		panic("execution failed: " + string(final.Code))
	}
	fmt.Println("confirmed", final.TxID)
}
```

`Dial` is lazy — it performs no network I/O, so reachability is proven by
the first call. If you declared a network with `WithNetwork`, call
`Client.VerifyNetwork` before broadcasting.

## Packages

| Package | Purpose |
| --- | --- |
| `github.com/kslamph/tronlib/v2` | Facade: dial, chain client, account handles, type aliases. |
| `.../v2/account` | Account-scoped handle: state, staking and delegation, permissions (multi-sig), voting. |
| `.../v2/key` | Signers (private key, mnemonic) and message signing. |
| `.../v2/rpc` | Full 1:1 gRPC wrapper surface. |
| `.../v2/tx` | Transaction builders, signing, broadcast, receipts, cost preview. |
| `.../v2/contract` | ABI-driven contract calls and deploys. |
| `.../v2/scan` | Solidified block reads and TRC-20 transfer scanning, for deposit crediting. |
| `.../v2/token` | TRC-20 token handle with decimal-aware amounts — `Client.Token(ctx, addr)`. TRC-10 legacy assets go through `Client.Account(owner).TransferTRC10`. |
| `.../v2/shielded` | Online shielded TRC-20 over a node connection — opt-in and not in the facade; the only package importing tron-zksnark. **Not audited.** |
| `.../v2/event` | Log and event decoding. |
| `.../v2/tron` | Core types: addresses, amounts (SUN), errors. |

## Notes

- Dial options: `tronlib.WithAPIKey(key)` sends the
  `tron-pro-api-key` metadata and requires `grpcs://`; `WithTLSConfig`
  customizes TLS; `WithGRPCDialOptions` passes raw gRPC options, applied
  last; `WithSolidityEndpoint` sets the WalletSolidity endpoint (below). `WithPool` is a deprecated no-op.
- `Client` is the chain handle (dial, broadcast, wait, contract and token
  reads). Everything bound to one address lives on
  `cli.Account(owner)`; the handle holds no key and never signs, which is what
  lets a multi-signature signer authorize someone else's account. The token
  handle is the one deliberate exception: it is bound to the token *contract*,
  not an owner, so it hangs off `Client.Token` and its `Transfer`/`Approve`
  take the sending account as an explicit first argument.
- Event definitions belong to a `Client`, not the process. ABIs loaded through
  `Client.Contract` (or registered on `Client.EventRegistry()`) decode that
  client's receipts and `Events` only. Code that goes around the facade passes
  the registry along with `contract.WithRegistry` / `tx.WithRegistry`; without
  it, `tx.Wait` and friends decode built-in events only, as do the package
  functions `event.Decode*`.
- Amounts are integer **SUN** (1 TRX = 1_000_000 SUN). Use `tronlib.TRX`
  for literals and constants; dynamic decimal input must go through
  `tronlib.ParseTRX`. A bare integer where a `SUN` is expected compiles and
  means SUN — `TransferTRX(ctx, to, 10)` sends 0.00001 TRX.
- Staking amounts are TRX in SUN, never Energy or Bandwidth quantities, and
  `Unstake` starts the chain's cooldown rather than returning TRX —
  `WithdrawUnstaked` claims the matured balance. `ClaimRewards` is voting
  rewards, a different balance again.
- Builders construct transactions locally from two block reads; they do not
  check balances, account or contract existence, or permissions. Those errors
  surface at broadcast.
- `Client.Broadcast` returns a `Receipt` for node-level rejections.
  Check `rec.OK()` before waiting for inclusion. If the outcome is unknown,
  `chain.unconfirmed` carries the transaction ID and underlying error.
  Poll that ID with `Client.Wait` and a fresh context before rebuilding
  or signing a replacement.
- `Client.Wait` reports inclusion. Use `WaitForSolid` for custody or
  deposit-crediting semantics. Both require the 64-character hex transaction
  ID and return terminal lookup errors promptly.
- To credit deposits, scan solidified blocks: `Client.SolidHead` gives the
  latest final block number, and `Client.ScanTransfers(ctx, number, tokens)`
  returns that block's transfers from your token allowlist, successful
  transactions only (zero-value ones included). It fails closed: advance past
  a block only after a nil error, and retry the same number otherwise.
  `contract.Instance.CallSolid` reads contract state at the same finality.
- `WaitForSolid`, the scan calls and `CallSolid` use the node's WalletSolidity
  service. Public endpoints serve it on a different port from Wallet, so pass
  `tronlib.WithSolidityEndpoint`; without it they fail with
  `rpc.method_failed`. The API key and other dial options apply to both
  endpoints. Use the same network for both: `VerifyNetwork` checks both.

  | Network | Wallet (`Dial`) | `WithSolidityEndpoint` |
  | --- | --- | --- |
  | Mainnet | `grpc.trongrid.io:50051` | `grpc.trongrid.io:50052` |
  | Shasta | `grpc.shasta.trongrid.io:50051` | `grpc.shasta.trongrid.io:50052` |
  | Nile | `grpc.nile.trongrid.io:50051` | `grpc.nile.trongrid.io:50061` |

  TronGrid also serves both services over TLS at `grpcs://grpc.trongrid.io:443`,
  which is what `WithAPIKey` needs. Without a key its rate limit rejects
  whole-block reads on Mainnet, so `ScanTransfers` needs a key or your own
  node there.

- Multi-signature transactions can travel between signers:
  `tronlib.Encode` / `tronlib.Decode` carry a partially signed transaction,
  `tronlib.Sign` adds a signature, and `Account(owner).Permissions().SignWeight`
  asks the node whether the collected weight meets the threshold before
  broadcast.
- Mnemonics passed to `KeyFromMnemonic` require a single ASCII space between
  words and no surrounding whitespace. Older versions could accept other
  spacing and derive a different wallet. If recovery now fails, preserve the
  original phrase, passphrase, and path. Use the original version in a trusted,
  offline environment and verify the derived address against a known address
  before relying on that wallet.
- `tx.With*` options are part of `raw_data`, so they are set **before**
  signing: every option mutator rejects an already-signed transaction with
  `tx.already_signed` rather than producing a transaction the node rejects
  with `SIGERROR`.
- `TotalCostOf` includes the governance fees a transaction triggers
  (multi-signature surcharge, permission-update fee), read live from the
  chain parameters. `CostPreview` (pre-sign) prices energy **and** bandwidth
  — `TotalFloor` is the all-in floor on a single-signature estimate of the
  broadcast bytes; sign and call `TotalCost` for the all-in answer.

## Examples

The examples live in [`example_test.go`](example_test.go) and are rendered into
[compiled examples](docs/examples.md). Each one is a whole task rather than a
single API call — a contract call is simulated, priced and its logs decoded in
the same example — and `go test` compiles every one, so they cannot drift from
the code.

| Example | Covers |
| --- | --- |
| `Example` | Quickstart: dial, read the balance, transfer TRX, price it, sign, broadcast, wait for solidification. Hex key, one signer. |
| `ExampleClient_Account` | Account and resource state: balance, Energy/Bandwidth, TRON Power, stake/unstake/delegation summary, and an all-in cost preview before spending. |
| `ExampleClient_Contract` | One contract interaction end to end: view call, `Invoke`, `Simulate`, `CostPreview`, broadcast, and event decoding from the receipt. |
| `ExampleClient_Token` | TRC-20 through the decimal-aware handle: symbol/name/decimals/totalSupply, balance and allowance reads, `Approve`, `transferFrom`, `Transfer`. Mnemonic key. |
| `ExampleResources_Stake` | Staking lifecycle and delegation: stake, unstake into the cooldown, harvest, delegate with a block-based lock, track the delegation index. |
| `ExamplePermissions_Current` | Permission configuration: read the whole set, add an operations-bitmap-scoped active permission, submit the complete replacement and its fee. |
| `ExamplePermissions_SignWeight` | Offline multi-signature: portable envelope between two machines and two key forms, node-verified sign weight, plus the `SignHash`/`AttachSignature` path for a remote signer. |

They carry no `// Output:` comment, so they compile without contacting a node
(CODING_STANDARDS.md §6.4). To run one against Nile, copy its body into a
`main` and set the environment it reads: `TRON_PRIVATE_KEY` (hex, 64
characters), `TRON_MNEMONIC`, `TRON_SIGNER_A_KEY`, `TRON_SIGNER_B_MNEMONIC`.

### Checking them against a live node

Compilation proves the examples type-check, not that they are correct. The
harness behind them, `cmd/examplecheck`, walks every documented flow against
a real node — reads, builds, local signing, simulation, cost pricing, the
multi-signature envelope round trip and the node's signature-weight verdict —
and spends nothing unless asked to:

```bash
go run ./cmd/examplecheck   # every flow, live node, zero spend
```

Recorded runs live in the [verification ledger](docs/verification.md): R9
(spend-free, 34 steps OK), R10 (on-chain, 55 steps OK / 0 failed) with every
txid — along with the flags for a broadcasting run, the run-to-run cost
measurements, the example bug only execution could find (a reverting
simulation returns revert data, not the method's return value), and what is
deliberately not yet proven.

## Two audiences

Human developers and AI coding agents are equal first-class users, and the
documentation serves each natively:

- **Errors are machine-readable remediation.** Every failure is a
  `*tron.Error` with a stable `Code`, a `Hint` that names the fix, and a
  `Next` action (`retry`, `wait`, `fix_call`, `fix_transaction`, `fund`).
  `Error()` prints only `op: code`, so read the rest with
  `tron.ErrorOf(err)` — nil when the error is not from tronlib — and match
  codes with `tron.HasCode(err, code)`. The [error table](docs/errors.md)
  is generated from the source by `cmd/docgen`, so it cannot drift from
  the code it documents.
- **Examples are compiled and were executed.** Every example in
  [docs/examples.md](docs/examples.md) is a Go example compiled by `go test`,
  and the [verification ledger](docs/verification.md) records them running
  against a live node, with txids.
- **[`llms.txt`](llms.txt)** is the curated reading order — the four
  documents an agent (or a human in a hurry) needs, plus the API's few
  non-negotiable rules restated where they cannot be missed.

## Documentation

- [`llms.txt`](llms.txt) — the curated reading order, for AI agents and fast readers
- [Error reference](docs/errors.md)
- [Examples](docs/examples.md)
- [Shielded TRC-20](docs/shielded.md) — the opt-in online shielded package
- [Architecture](docs/architecture.md) — the design, described and explained
- [Review records & deferred work](docs/review.md) — review dispositions, TODO list
- [Live verification ledger](docs/verification.md)
- [Runbook](docs/runbook.md) — maintainer operations: live verification, docgen, release gates
