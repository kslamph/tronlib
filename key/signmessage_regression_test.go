package key

import (
	"crypto/ecdsa"
	"testing"

	"github.com/kslamph/tronlib/v2/tron"
)

// stubSigner signs with a real key, then lets the test rewrite the output.
type stubSigner struct {
	inner   Signer
	address tron.Address
	mutate  func([]byte) []byte
	out     []byte
}

func (s *stubSigner) Address() tron.Address       { return s.address }
func (s *stubSigner) PublicKey() *ecdsa.PublicKey { return s.inner.PublicKey() }
func (s *stubSigner) Sign(h []byte) ([]byte, error) {
	sig, err := s.inner.Sign(h)
	if err != nil {
		return nil, err
	}
	s.out = s.mutate(sig)
	return s.out, nil
}

func newStubSigner(t *testing.T, mutate func([]byte) []byte) *stubSigner {
	t.Helper()
	inner, err := PrivateKeyFromHex("0101010101010101010101010101010101010101010101010101010101010101")
	if err != nil {
		t.Fatal(err)
	}
	return &stubSigner{inner: inner, address: inner.Address(), mutate: mutate}
}

func TestSignMessageV2RejectsBadLength(t *testing.T) {
	for name, mutate := range map[string]func([]byte) []byte{
		"nil":   func([]byte) []byte { return nil },
		"short": func(b []byte) []byte { return b[:64] },
		"long":  func(b []byte) []byte { return append(b, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			_, err := SignMessageV2(newStubSigner(t, mutate), "hello")
			if !tron.HasCode(err, tron.CodeKeyInvalid) {
				t.Errorf("err = %v, want key.invalid", err)
			}
		})
	}
}

func TestSignMessageV2AcceptsV27AndDoesNotMutate(t *testing.T) {
	s := newStubSigner(t, func(b []byte) []byte { b[64] += 27; return b })
	sig, err := SignMessageV2(s, "hello")
	if err != nil {
		t.Fatal(err)
	}
	ok, err := VerifyMessageV2("hello", sig, s.Address())
	if err != nil || !ok {
		t.Errorf("VerifyMessageV2 = (%v, %v), want (true, nil)", ok, err)
	}

	raw := newStubSigner(t, func(b []byte) []byte { return b })
	if _, err := SignMessageV2(raw, "hello"); err != nil {
		t.Fatal(err)
	}
	if raw.out[64] > 1 {
		t.Errorf("SignMessageV2 mutated the signer's slice: v = %d", raw.out[64])
	}
}

func TestSignMessageV2RejectsSignatureForAnotherAddress(t *testing.T) {
	s := newStubSigner(t, func(b []byte) []byte { return b })
	s.address = tron.Address{}
	if _, err := SignMessageV2(s, "hello"); !tron.HasCode(err, tron.CodeKeyInvalid) {
		t.Errorf("err = %v, want key.invalid", err)
	}
}
