# shielded — online shielded TRC-20

`github.com/kslamph/tronlib/v2/shielded` is the online half of shielded
TRC-20: given a node connection, it reads a shielded contract's state,
scans its solidified events, and wraps already-built calls into transactions.
The offline half — keys, notes, encryption and proof generation — lives in
[`github.com/kslamph/tron-zksnark/shielded`](https://github.com/kslamph/tron-zksnark),
which this is the only package in tronlib that imports. The root facade does
not re-export it, so ordinary users never compile the cryptography (a test
pins that boundary).

> **Not audited.** Neither this package nor the cryptography below it has had
> an independent review. Use it with amounts you can afford to lose.

Out of scope, here and everywhere in tronlib: the native
`ShieldedTransferContract` transaction type, TRC-10 asset issuance, and any
CLI. Proving parameters are never bundled or downloaded by this package:
load them yourself with `sapling.LoadProver` from java-tron's parameter
files, as the example below does.

## Minting

<!-- go:example shielded.ExampleNew -->
ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
defer cancel()

cli, err := tronlib.Dial(ctx, "grpc://grpc.nile.trongrid.io:50051",
	tronlib.WithSolidityEndpoint("grpc://grpc.nile.trongrid.io:50061"))
if err != nil {
	fmt.Println("dial:", err)
	return
}
defer cli.Close()

contractAddr, err := tronlib.ParseAddress("TAGAVXeSPpnK4FdmLpiPx1Vec4WEBfwpyB")
if err != nil {
	fmt.Println("contract:", err)
	return
}
h, err := shielded.New(ctx, cli.Raw(), contractAddr)
if err != nil {
	fmt.Println("handle:", err)
	return
}

spend, err := os.Open(filepath.Join(os.Getenv("TRON_ZKSNARK_PARAMS"), "sapling-spend.params"))
if err != nil {
	fmt.Println("spend params:", err)
	return
}
defer func() { _ = spend.Close() }()
output, err := os.Open(filepath.Join(os.Getenv("TRON_ZKSNARK_PARAMS"), "sapling-output.params"))
if err != nil {
	fmt.Println("output params:", err)
	return
}
defer func() { _ = output.Close() }()
prover, err := sapling.LoadProver(spend, output)
if err != nil {
	fmt.Println("prover:", err)
	return
}

seedBytes, err := hex.DecodeString(os.Getenv("TRON_SHIELDED_SEED"))
if err != nil || len(seedBytes) != 32 {
	fmt.Println("seed: want 32 bytes of hex")
	return
}
sk, err := zk.NewSpendingKey([32]byte(seedBytes))
if err != nil {
	fmt.Println("spending key:", err)
	return
}

recipient, err := sk.DefaultAddress()
if err != nil {
	fmt.Println("recipient:", err)
	return
}
var body [20]byte
copy(body[:], contractAddr.Bytes()[1:])
call, err := zk.BuildMint(ctx, prover, zk.MintInput{
	Contract:      body,
	ScalingFactor: h.ScalingFactor(),
	To:            recipient,
	Value:         100,
	Ovk:           sk.OutgoingViewingKey(),
})
if err != nil {
	fmt.Println("build mint:", err)
	return
}

owner, err := tronlib.ParseAddress("TBkfmcE7pM8cwxEhATtkMFwAf1FeQcwY9x")
if err != nil {
	fmt.Println("owner:", err)
	return
}
req, err := h.Tx(ctx, owner, call)
if err != nil {
	fmt.Println("tx:", err)
	return
}

signer, err := tronlib.KeyFromHex(os.Getenv("TRON_PRIVATE_KEY"))
if err != nil {
	fmt.Println("key:", err)
	return
}
signed, err := req.Sign(signer)
if err != nil {
	fmt.Println("sign:", err)
	return
}
broadcast, err := cli.Broadcast(ctx, signed)
if err != nil {
	fmt.Println("broadcast:", err)
	return
}

rec, err := cli.Wait(ctx, broadcast.TxID)
if err != nil {
	fmt.Println("wait:", err)
	return
}
events, err := h.ReceiptEvents(rec)
if err != nil {
	fmt.Println("receipt events:", err)
	return
}
fmt.Println("new leaves:", len(events.Leaves))<!-- /go:example -->

Two obligations the example leaves visible. A mint spends transparent tokens,
so approve the shielded contract on the underlying TRC-20 first. And shielded
calls are energy-hungry: `Handle.Tx` applies the ordinary contract builder's
default fee limit (`tx.DefaultFeeLimit`, 150 TRX); estimate the built
transaction and raise it with `(*tx.ContractTx).WithFeeLimit` before signing
when the estimate is higher.

## Scanning solidified blocks

<!-- go:example shielded.ExampleHandle_Events -->
ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
defer cancel()

cli, err := tronlib.Dial(ctx, "grpc://grpc.nile.trongrid.io:50051",
	tronlib.WithSolidityEndpoint("grpc://grpc.nile.trongrid.io:50061"))
if err != nil {
	fmt.Println("dial:", err)
	return
}
defer cli.Close()

contractAddr, err := tronlib.ParseAddress("TAGAVXeSPpnK4FdmLpiPx1Vec4WEBfwpyB")
if err != nil {
	fmt.Println("contract:", err)
	return
}
h, err := shielded.New(ctx, cli.Raw(), contractAddr)
if err != nil {
	fmt.Println("handle:", err)
	return
}

head, err := scan.SolidHead(ctx, cli.Raw())
if err != nil {
	fmt.Println("solid head:", err)
	return
}
_, events, err := h.Events(ctx, head)
if err != nil {
	fmt.Println("events:", err)
	return
}

seedBytes, err := hex.DecodeString(os.Getenv("TRON_SHIELDED_SEED"))
if err != nil || len(seedBytes) != 32 {
	fmt.Println("seed: want 32 bytes of hex")
	return
}
sk, err := zk.NewSpendingKey([32]byte(seedBytes))
if err != nil {
	fmt.Println("spending key:", err)
	return
}
ivk := sk.IncomingViewingKey()
ovk := sk.OutgoingViewingKey()
received, err := events.Incoming(ivk)
if err != nil {
	fmt.Println("incoming:", err)
	return
}
sent, err := events.Outgoing(ovk)
if err != nil {
	fmt.Println("outgoing:", err)
	return
}
burns, err := events.OpenBurns(ovk)
if err != nil {
	fmt.Println("burns:", err)
	return
}
fmt.Println("received:", len(received), "sent:", len(sent), "burns:", len(burns))<!-- /go:example -->

`Handle.Events` reads exactly one solidified block, with `scan`'s
fail-closed semantics: any error returns no events at all, and a scanner
advances past a block only after a nil error. Log data of the wrong shape
(a damaged node answer) is `chain.unavailable`, never a shorter list; so is a
`TokenBurn` with no preceding `NoteSpent` in its transaction, which the
classifier needs in order to pair the burn with its nullifier.

Classification is by topic and contract address; other topics of the same
contract (`TokenMint`, `Transfer`) and everything from other contracts are
ignored. Decryption is a separate, pure step on the returned `Events`:
leaves that are not yours (`zk.ErrNotMine`), or that authenticate under your
key but are malformed (`zk.ErrMalformed`), are skipped — anyone can publish
such leaves, so they must never stop a scan. An invalid key is `key.invalid`.
Spending and viewing keys never appear in an argument of a method that
performs I/O.

## Head state versus solidified state

`Path`, `IsSpent` and `LeafCount` read head state through constant calls;
`Events` reads solidified state through the node's WalletSolidity service
(dial with `WithSolidityEndpoint` on public endpoints). The consequences are
worth stating plainly:

- A fresh note is usable before its block solidifies through
  `ReceiptEvents`: a wallet learns the note's position from its own
  transaction's receipt at once. Use a `Wait` receipt — it carries the logs;
  a `Broadcast` receipt names the txid only and is an error here. Crediting
  deposits, by contrast, belongs on `Events` over solidified blocks, one
  number at a time.
- `Path` tells the node which leaf is about to be spent. That is inherent to
  `getPath`; a caller who minds must obtain paths another way and do its own
  proving-side plumbing.
- A node failure in `IsSpent` is an error, never "unspent". Decide whether a
  note is spent from its nullifier — this query, or the `Spent` list in
  `Events` — not from a transaction's status: a burn's record is not covered
  by the call's signatures, so someone else can submit the same burn first,
  get paid, and leave your identical transaction reverted.

## Errors

All failures are `*tron.Error`. The condition specific to this package is
`shielded.contract_mismatch` (a call built for another contract — its
signatures are valid for no other); damaged node data is
`chain.unavailable`, a wrong-shaped contract answer is
`contract.bad_metadata`, and an invalid viewing key is `key.invalid`. The
full code table is in [errors.md](errors.md).
