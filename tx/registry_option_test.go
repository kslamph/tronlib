package tx

import (
	"context"
	"encoding/hex"
	"testing"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
)

func TestReceiptPathsUseTheGivenRegistry(t *testing.T) {
	contract := mustAddr(0xE5)
	reg := event.NewRegistry()
	if err := reg.RegisterABIJSONForAddress(contract, receiptScopedABI(true, true, false)); err != nil {
		t.Fatal(err)
	}
	info := func(context.Context, *api.BytesMessage) (*core.TransactionInfo, error) {
		return &core.TransactionInfo{Id: hexID(), Log: []*core.TransactionInfo_Log{{
			Address: contract.Bytes(),
			Topics:  [][]byte{mustHex(t, receiptScopedSigTopic), abWord(1), abWord(2)},
			Data:    u256Word(3),
		}}}, nil
	}
	cp := newTxTestClient(t, &fakeWalletServer{TxInfo: info, TxInfoSolidity: info})
	id := hex.EncodeToString(hexID())

	for name, want := range map[string]string{"given": "ReceiptScoped", "default": ""} {
		var opts []ReceiptOption
		if name == "given" {
			opts = append(opts, WithRegistry(reg), ReceiptOption{})
		} else {
			opts = append(opts, WithRegistry(nil))
		}
		for _, wait := range []func(context.Context) (*Receipt, error){
			func(ctx context.Context) (*Receipt, error) { return Wait(ctx, cp, id, opts...) },
			func(ctx context.Context) (*Receipt, error) { return WaitForSolid(ctx, cp, id, opts...) },
		} {
			r, err := wait(t.Context())
			if err != nil || len(r.Logs) != 1 || r.Logs[0].EventName != want {
				t.Fatalf("%s: receipt %+v err %v, want event %q", name, r, err, want)
			}
		}
		logs, err := LogsFor(t.Context(), cp, id, opts...)
		if err != nil || len(logs) != 1 || logs[0].EventName != want {
			t.Fatalf("%s: logs %+v err %v, want event %q", name, logs, err, want)
		}
	}
}
