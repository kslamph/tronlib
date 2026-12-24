package tx

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"strings"
	"testing"

	eABI "github.com/ethereum/go-ethereum/accounts/abi"

	"github.com/kslamph/tronlib/v2/key"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// revertPayload is Error(string) as a reverting contract returns it.
func revertPayload(t *testing.T, reason string) []byte {
	t.Helper()
	typ, err := eABI.NewType("string", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := eABI.Arguments{{Type: typ}}.Pack(reason)
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte{0x08, 0xc3, 0x79, 0xa0}, b...)
}

// revertShapes are the two ways a node answers a reverted constant call.
func revertShapes() map[string]*api.Return {
	msg := []byte("REVERT opcode executed")
	return map[string]*api.Return{
		"result-true":  {Result: true, Code: api.Return_SUCCESS, Message: msg},
		"result-false": {Result: false, Code: api.Return_CONTRACT_EXE_ERROR, Message: msg},
	}
}

func revertingFake(t *testing.T, ret *api.Return) *fakeWalletServer {
	payload := revertPayload(t, "not enough balance")
	return &fakeWalletServer{
		TriggerConstant: func(context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error) {
			return &api.TransactionExtention{Result: ret, ConstantResult: [][]byte{payload}, EnergyUsed: 900}, nil
		},
		AccountResource: richResource(100000, 100, 600, 600),
	}
}

func TestSimulateLiveRevertShapesAreReverted(t *testing.T) {
	for name, ret := range revertShapes() {
		t.Run(name, func(t *testing.T) {
			f := revertingFake(t, ret)
			est, err := mustSignedContract(t, f).Simulate(t.Context())
			if err != nil {
				t.Fatalf("Simulate: %v", err)
			}
			if est.Code != tron.CodeReceiptReverted {
				t.Errorf("Code = %q, want %q", est.Code, tron.CodeReceiptReverted)
			}
		})
	}
}

func TestPreviewAndTotalCostRejectRevertedSimulation(t *testing.T) {
	for name, ret := range revertShapes() {
		t.Run(name, func(t *testing.T) {
			f := revertingFake(t, ret)
			ct := mustSignedContract(t, f)
			cp := newTxTestClient(t, f)
			check := func(label string, gotNil bool, err error) {
				var te *tron.Error
				if !gotNil || !errors.As(err, &te) {
					t.Fatalf("%s: err = %v, want *tron.Error and nil value", label, err)
				}
				if te.Code != tron.CodeReceiptReverted || !strings.Contains(te.Hint, "not enough balance") {
					t.Errorf("%s: code %q hint %q, want receipt.reverted with the reason", label, te.Code, te.Hint)
				}
			}
			p, err := PreviewCost(t.Context(), cp, ct, testFrom)
			check("PreviewCost", p == nil, err)
			total, err := TotalCostOf(t.Context(), cp, ct, testFrom)
			check("TotalCostOf", total == nil, err)
		})
	}
}

func TestPreviewCostRejectsNodeRejectedSimulation(t *testing.T) {
	f := revertingFake(t, &api.Return{Code: api.Return_CONTRACT_VALIDATE_ERROR, Message: []byte("no contract")})
	_, err := PreviewCost(t.Context(), newTxTestClient(t, f), mustSignedContract(t, f), testFrom)
	if !tron.HasCode(err, tron.CodeTxInvalidArgument) || !strings.Contains(err.(*tron.Error).Hint, "no contract") {
		t.Errorf("err = %v, want tx.invalid_argument carrying the node message", err)
	}
}

func TestSimulateNilReturnIsAnError(t *testing.T) {
	f := &fakeWalletServer{
		TriggerConstant: func(context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error) {
			return &api.TransactionExtention{EnergyUsed: 1}, nil
		},
	}
	est, err := mustSignedContract(t, f).Simulate(t.Context())
	if err == nil || est != nil {
		t.Fatalf("Simulate with nil Return = (%+v, %v), want (nil, error)", est, err)
	}
}

// reusingSigner hands out the same backing buffer on every Sign.
type reusingSigner struct {
	inner key.Signer
	buf   []byte
}

func (s *reusingSigner) Address() tron.Address       { return s.inner.Address() }
func (s *reusingSigner) PublicKey() *ecdsa.PublicKey { return s.inner.PublicKey() }
func (s *reusingSigner) Sign(h []byte) ([]byte, error) {
	sig, err := s.inner.Sign(h)
	copy(s.buf, sig)
	return s.buf, err
}

func TestSignCopiesSignerSlice(t *testing.T) {
	f := &fakeWalletServer{}
	ct, err := BuildTriggerSmartContract(t.Context(), newTxTestClient(t, f), testFrom, testTo, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	s := &reusingSigner{inner: mustSigner(t, testKeyHex), buf: make([]byte, 65)}
	signed, err := ct.Sign(s)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(s.buf)
	clear(s.buf)
	if !bytes.Equal(signed.Transaction().GetSignature()[0], want) {
		t.Error("the stored signature aliases the signer's buffer")
	}
}

func TestWithSignatureCopiesCallerSlice(t *testing.T) {
	f := &fakeWalletServer{}
	ct, err := BuildTriggerSmartContract(t.Context(), newTxTestClient(t, f), testFrom, testTo, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	signer := mustSigner(t, testKeyHex)
	digest, err := SignHash(ct)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(digest)
	if err != nil {
		t.Fatal(err)
	}
	attached, err := ct.WithSignature(signer.Address(), sig)
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Clone(sig)
	clear(sig)
	if !bytes.Equal(attached.Transaction().GetSignature()[0], want) {
		t.Error("the stored signature aliases the caller's slice")
	}
}
