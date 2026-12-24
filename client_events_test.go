package tronlib

// Each Client owns its event definitions: two Clients with different ABIs for
// one address never affect each other, on any path that decodes a receipt.

import (
	"context"
	"testing"

	"golang.org/x/crypto/sha3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/contract"
	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
)

func ownedABI(param string) string {
	return `[{"type":"function","name":"noop","stateMutability":"nonpayable","inputs":[],"outputs":[]},
		{"type":"event","name":"Owned","inputs":[{"name":"` + param + `","type":"uint256","indexed":true}]}]`
}

func ownedLog() *core.TransactionInfo_Log {
	h := sha3.NewLegacyKeccak256()
	h.Write([]byte("Owned(uint256)"))
	return &core.TransactionInfo_Log{Address: facadeTo.Bytes(), Topics: [][]byte{h.Sum(nil), abiWord(1)}}
}

// ownedServer answers every receipt lookup with one Owned log, and drops the
// broadcast answer so that Broadcast takes its reconciliation path.
func ownedServer() *fakeFacadeServer {
	info := func(_ context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
		return facadeFoundInfo(in.GetValue(), ownedLog()), nil
	}
	return &fakeFacadeServer{
		TxInfo:         info,
		TxInfoSolidity: info,
		Broadcast: func(context.Context, *core.Transaction) (*api.Return, error) {
			return nil, status.Error(codes.Unavailable, "connection lost")
		},
	}
}

// receiptParams reports the Owned parameter name ("" when undecoded) seen on
// each of the client's four receipt paths.
func receiptParams(t *testing.T, c *Client, i *contract.Instance) map[string]string {
	t.Helper()
	ctx := t.Context()
	call, err := i.Invoke(ctx, facadeFrom, 0, "noop")
	if err != nil {
		t.Fatalf("Invoke: %v", err)
	}
	signer, err := KeyFromHex(facadeKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Sign(call, signer)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	name := func(logs []Log) string {
		if len(logs) != 1 {
			t.Fatalf("got %d logs, want 1", len(logs))
		}
		if logs[0].EventName == "" {
			return ""
		}
		return logs[0].Parameters[0].Name
	}
	out := map[string]string{}
	rec, err := c.Broadcast(ctx, signed)
	if err != nil {
		t.Fatalf("Broadcast: %v", err)
	}
	out["Broadcast"] = name(rec.Logs)
	if rec, err = c.Wait(ctx, signed.ID()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	out["Wait"] = name(rec.Logs)
	if rec, err = c.WaitForSolid(ctx, signed.ID()); err != nil {
		t.Fatalf("WaitForSolid: %v", err)
	}
	out["WaitForSolid"] = name(rec.Logs)
	logs, err := c.Events(ctx, signed.ID())
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	out["Events"] = name(logs)
	return out
}

func assertParams(t *testing.T, got map[string]string, want string) {
	t.Helper()
	for path, name := range got {
		if name != want {
			t.Errorf("%s: parameter %q, want %q", path, name, want)
		}
	}
}

func ownedContract(t *testing.T, c *Client) *contract.Instance {
	t.Helper()
	i, err := c.Contract(t.Context(), facadeTo)
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func TestClientsDoNotShareEventDefinitions(t *testing.T) {
	a := newFacadeTestClient(t, ownedServer())
	b := newFacadeTestClient(t, ownedServer())
	bystander := newFacadeTestClient(t, ownedServer())
	ia, ib := ownedContract(t, a), ownedContract(t, b)
	if err := ia.UseABI(ownedABI("fromA")); err != nil {
		t.Fatal(err)
	}
	if err := ib.UseABI(ownedABI("fromB")); err != nil {
		t.Fatal(err)
	}
	assertParams(t, receiptParams(t, a, ia), "fromA")
	assertParams(t, receiptParams(t, b, ib), "fromB")

	logs, err := bystander.Events(t.Context(), ownedTxID)
	if err != nil || len(logs) != 1 || logs[0].EventName != "" {
		t.Fatalf("bystander client decoded another client's event: %+v %v", logs, err)
	}
	lg, err := a.EventRegistry().DecodeFor(facadeTo, ownedLog().Topics, nil)
	if err != nil || lg.Parameters[0].Name != "fromA" {
		t.Fatalf("accessor decode: %+v %v", lg, err)
	}
	if _, err := event.DecodeFor(facadeTo, ownedLog().Topics, nil); err == nil {
		t.Fatal("package DecodeFor saw a client's ABI")
	}
}

const ownedTxID = "abababababababababababababababababababababababababababababababab"

func TestClientReceiptsSeeLazilyLoadedABI(t *testing.T) {
	f := &lazyABIServer{fakeFacadeServer: ownedServer()}
	c := newLazyABIClient(t, f)
	assertParams(t, receiptParams(t, c, ownedContract(t, c)), "lazy")
}
