package contract

// How explicit and lazily loaded ABIs interact in one address's event scope.

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// reloadABI is a one-event ABI over (uint256,uint256) with the given flags,
// plus a noop function so Decode("noop") can trigger the lazy load.
func reloadABI(name string, first, second bool) string {
	b := map[bool]string{true: "true", false: "false"}
	return `[{"type":"function","name":"noop","stateMutability":"view","inputs":[],"outputs":[]},
		{"type":"event","name":"` + name + `","inputs":[
		{"name":"a","type":"uint256","indexed":` + b[first] + `},
		{"name":"b","type":"uint256","indexed":` + b[second] + `}]}]`
}

// pbReloadABI is reloadABI as the node publishes it.
func pbReloadABI(name string, first, second bool) *core.SmartContract_ABI {
	return &core.SmartContract_ABI{Entrys: []*core.SmartContract_ABI_Entry{
		{Type: core.SmartContract_ABI_Entry_Function, Name: "noop", StateMutability: core.SmartContract_ABI_Entry_View},
		{Type: core.SmartContract_ABI_Entry_Event, Name: name, Inputs: []*core.SmartContract_ABI_Entry_Param{
			{Name: "a", Type: "uint256", Indexed: first},
			{Name: "b", Type: "uint256", Indexed: second},
		}},
	}}
}

// decodeReload decodes a log of the (first, second) layout carrying a=1, b=2.
func decodeReload(reg *event.Registry, addr tron.Address, name string, first, second bool) error {
	topics := [][]byte{crypto.Keccak256([]byte(name + "(uint256,uint256)"))}
	var data []byte
	for i, indexed := range []bool{first, second} {
		word := abiUint256(int64(i + 1))
		if indexed {
			topics = append(topics, word)
		} else {
			data = append(data, word...)
		}
	}
	lg, err := reg.DecodeFor(addr, topics, data)
	if err != nil {
		return err
	}
	for i, p := range lg.Parameters {
		if got := p.Value.(interface{ Uint64() uint64 }).Uint64(); got != uint64(i+1) {
			return &tron.Error{Code: tron.CodeContractArgMismatch, Hint: "values decoded into the wrong parameters"}
		}
	}
	return nil
}

func newReloadInstance(t *testing.T, sc *core.SmartContract, addr tron.Address, opts ...Option) *Instance {
	t.Helper()
	f := &fakeWallet{GetContractFn: func(context.Context, *api.BytesMessage) (*core.SmartContract, error) {
		return sc, nil
	}}
	i, err := NewInstance(newContractTestClient(t, f), addr, opts...)
	if err != nil {
		t.Fatalf("NewInstance: %v", err)
	}
	return i
}

// Bug 3: a second UseABI replaces the address's definitions for the signatures
// it declares and leaves other events alone.
func TestUseABIReplacesEventLayout(t *testing.T) {
	cases := []struct {
		name       string
		addr       byte
		newA, newB bool
	}{
		{"ReplaceSameCount", 0x61, false, true},
		{"ReplaceOtherCount", 0x62, true, true},
	}
	for _, tc := range cases {
		addr := mustAddr(tc.addr)
		i := newReloadInstance(t, &core.SmartContract{}, addr)
		other := tc.name + "Other"
		if err := i.UseABI(reloadABI(other, true, false)); err != nil {
			t.Fatal(err)
		}
		if err := i.UseABI(reloadABI(tc.name, true, false)); err != nil {
			t.Fatal(err)
		}
		if err := i.UseABI(reloadABI(tc.name, tc.newA, tc.newB)); err != nil {
			t.Fatal(err)
		}
		if err := decodeReload(i.EventRegistry(), addr, tc.name, tc.newA, tc.newB); err != nil {
			t.Errorf("%s: new layout: %v", tc.name, err)
		}
		if tc.newA && tc.newB {
			if err := decodeReload(i.EventRegistry(), addr, tc.name, true, false); !tron.HasCode(err, tron.CodeContractArgMismatch) {
				t.Errorf("%s: old layout: err = %v, want contract.arg_mismatch", tc.name, err)
			}
		}
		if err := decodeReload(i.EventRegistry(), addr, other, true, false); err != nil {
			t.Errorf("%s: unrelated event: %v", tc.name, err)
		}
	}
}

// Bug 3: a lazy load (on-chain or family) never overrides, conflicts with, or
// adds a layout beside an explicit ABI.
func TestLazyLoadDoesNotOverrideExplicitABI(t *testing.T) {
	familyCode := []byte{0x61, 0x62, 0x63}
	cases := []struct {
		name         string
		addr         byte
		lazyA, lazyB bool
		family       bool
	}{
		{"LazySameCount", 0x63, false, true, false},
		{"LazyOtherCount", 0x64, true, true, false},
		{"FamilySameCount", 0x65, false, true, true},
		{"FamilyOtherCount", 0x66, true, true, true},
	}
	for _, tc := range cases {
		addr := mustAddr(tc.addr)
		reg := event.NewRegistry()
		sc := &core.SmartContract{Abi: pbReloadABI(tc.name, tc.lazyA, tc.lazyB)}
		if tc.family {
			sc = &core.SmartContract{Bytecode: append(append([]byte{}, familyCode...), tc.addr)}
			id, err := codeIdentity(sc)
			if err != nil {
				t.Fatal(err)
			}
			reg.StoreABIFamily(id, reloadABI(tc.name, tc.lazyA, tc.lazyB))
		}
		if err := newReloadInstance(t, sc, addr, WithRegistry(reg)).UseABI(reloadABI(tc.name, true, false)); err != nil {
			t.Fatal(err)
		}
		if _, err := newReloadInstance(t, sc, addr, WithRegistry(reg)).DecodeContext(context.Background(), "noop", nil); err != nil {
			t.Fatalf("%s: lazy load: %v", tc.name, err)
		}
		if err := decodeReload(reg, addr, tc.name, true, false); err != nil {
			t.Errorf("%s: explicit layout after lazy load: %v", tc.name, err)
		}
		if tc.lazyA && tc.lazyB {
			if err := decodeReload(reg, addr, tc.name, true, true); !tron.HasCode(err, tron.CodeContractArgMismatch) {
				t.Errorf("%s: lazy layout: err = %v, want contract.arg_mismatch", tc.name, err)
			}
		}
	}
}

// A lazy load into an empty scope still registers.
func TestLazyLoadRegistersWhenAbsent(t *testing.T) {
	addr := mustAddr(0x67)
	i := newReloadInstance(t, &core.SmartContract{Abi: pbReloadABI("LazyAbsent", true, false)}, addr)
	if _, err := i.DecodeContext(context.Background(), "noop", nil); err != nil {
		t.Fatal(err)
	}
	if err := decodeReload(i.EventRegistry(), addr, "LazyAbsent", true, false); err != nil {
		t.Errorf("lazy layout: %v", err)
	}
}

// UseABIFamily is an explicit ABI too: it replaces the instance address's
// definitions.
func TestUseABIFamilyReplacesEventLayout(t *testing.T) {
	addr := mustAddr(0x68)
	i := newReloadInstance(t, &core.SmartContract{Bytecode: []byte{0x61, 0x68}}, addr)
	if err := i.UseABI(reloadABI("FamilyReplace", true, false)); err != nil {
		t.Fatal(err)
	}
	if err := i.UseABIFamily(context.Background(), reloadABI("FamilyReplace", false, true)); err != nil {
		t.Fatal(err)
	}
	if err := decodeReload(i.EventRegistry(), addr, "FamilyReplace", false, true); err != nil {
		t.Errorf("family layout: %v", err)
	}
}
