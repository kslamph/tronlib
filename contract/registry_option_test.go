package contract

import (
	"context"
	"testing"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

func TestInstanceDefaultRegistryIsPrivate(t *testing.T) {
	cp := newContractTestClient(t, &fakeWallet{})
	addr := mustAddr(0x61)
	a, err := NewInstance(cp, addr)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewInstance(cp, addr, WithRegistry(nil))
	if err != nil {
		t.Fatal(err)
	}
	if a.EventRegistry() == nil || a.EventRegistry() == b.EventRegistry() {
		t.Fatal("each Instance without a registry must get its own")
	}
	shared := event.NewRegistry()
	c, err := NewInstance(cp, addr, WithRegistry(shared), Option{})
	if err != nil {
		t.Fatal(err)
	}
	if c.EventRegistry() != shared {
		t.Fatal("WithRegistry not honoured")
	}
}

func TestUseABIFamilyIsScopedToTheRegistry(t *testing.T) {
	cp := newContractTestClient(t, &fakeWallet{
		GetContractFn: func(context.Context, *api.BytesMessage) (*core.SmartContract, error) {
			return &core.SmartContract{Bytecode: []byte{0x60, 0x99}}, nil
		},
	})
	first, err := NewInstance(cp, mustAddr(0x62))
	if err != nil {
		t.Fatal(err)
	}
	if err := first.UseABIFamily(context.Background(), reloadABI("Scoped", true, false)); err != nil {
		t.Fatal(err)
	}
	other, err := NewInstance(cp, mustAddr(0x63))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Call(context.Background(), "noop"); !tron.HasCode(err, tron.CodeContractNoABI) {
		t.Fatalf("family ABI leaked into another registry: %v", err)
	}
}
