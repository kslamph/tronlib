package tx

import (
	"context"
	"testing"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// A live node reports a revert with a SUCCESS Return.
func TestDeployEstimateLiveRevertShape(t *testing.T) {
	f := &fakeWalletServer{
		TriggerConstant: func(context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error) {
			return &api.TransactionExtention{Result: &api.Return{Result: true, Message: []byte("REVERT opcode executed")}}, nil
		},
	}
	est, err := mustDeployTx(t, f).Estimate(t.Context())
	if err != nil {
		t.Fatalf("Estimate: %v", err)
	}
	if est.Code != tron.CodeReceiptReverted {
		t.Errorf("Code = %q, want receipt.reverted", est.Code)
	}
}
