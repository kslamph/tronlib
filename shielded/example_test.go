package shielded_test

// Compile-only examples for the shielded package: they build against the
// real surface but are never executed (no // Output: comment), so go test
// neither dials a node nor proves anything. cmd/docgen extracts them into
// docs/shielded.md through the go:example markers; after an edit, refill
// with:
//
//	go run ./cmd/docgen sync-docs -pkg ./tron -example-pkg ./shielded -docs ./docs/shielded.md

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kslamph/tron-zksnark/sapling"
	zk "github.com/kslamph/tron-zksnark/shielded"

	tronlib "github.com/kslamph/tronlib/v2"
	"github.com/kslamph/tronlib/v2/scan"
	"github.com/kslamph/tronlib/v2/shielded"
)

// ExampleNew mints a shielded note end to end: approve the underlying token
// first, build the call offline, wrap it with Handle.Tx, sign, broadcast,
// wait for the receipt that carries logs, and read the new note's position
// from it.
func ExampleNew() {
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

	// The mint spends transparent tokens, so the shielded contract needs an
	// allowance first (token.Handle.Approve on a tronlib.Client).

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

	// Your spending key stays offline; only its outgoing viewing key reaches
	// the builder, and only locally.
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

	recipient, err := sk.DefaultAddress() // your own; zk.ParseAddress reads another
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
	// Shielded calls are energy-hungry: estimate req and raise the fee limit
	// with req.WithFeeLimit(...) before signing if the estimate exceeds it.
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
	// A Broadcast receipt names the txid only, with no logs; Wait's receipt
	// carries them.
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
	fmt.Println("new leaves:", len(events.Leaves))
}

// ExampleHandle_Events scans one solidified block and decrypts what it
// holds: received notes with the incoming viewing key, sent notes and burns
// with the outgoing viewing key. The keys never leave this process.
func ExampleHandle_Events() {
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
	fmt.Println("received:", len(received), "sent:", len(sent), "burns:", len(burns))
}
