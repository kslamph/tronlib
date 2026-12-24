package event

// Two registries never affect each other, nor the package-level decoders.

import (
	"sync"
	"testing"

	"github.com/kslamph/tronlib/v2/tron"
)

func isolationLog(name string) (topics [][]byte, data []byte) {
	key := hashSignature(name + "(uint256)")
	return [][]byte{key[:], u256Topic(7)}, nil
}

func TestRegistriesAreIsolated(t *testing.T) {
	a, b := NewRegistry(), NewRegistry()
	addr := tronAddr(t, "00000000000000000000000000000000000000a1")
	const name = "Isolated"
	abiA := `[{"type":"event","name":"Isolated","inputs":[{"name":"fromA","type":"uint256","indexed":true}]}]`
	abiB := `[{"type":"event","name":"Isolated","inputs":[{"name":"fromB","type":"uint256","indexed":true}]}]`
	topics, data := isolationLog(name)

	// Global scope.
	if err := a.RegisterABIJSON(abiA); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Decode(topics, data); !tron.HasCode(err, tron.CodeEventUnknown) {
		t.Fatalf("b.Decode saw a's global registration: %v", err)
	}
	if _, ok := b.DecodeEventSignature(topics[0]); ok {
		t.Fatal("b.DecodeEventSignature saw a's registration")
	}
	if _, err := Decode(topics, data); !tron.HasCode(err, tron.CodeEventUnknown) {
		t.Fatalf("package Decode saw a's registration: %v", err)
	}
	if err := b.RegisterABIJSON(abiB); err != nil {
		t.Fatal(err)
	}

	// The same address scope in both.
	if err := a.RegisterABIJSONForAddress(addr, abiA); err != nil {
		t.Fatal(err)
	}
	if err := b.ReplaceABIJSONForAddress(addr, abiB); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		r    *Registry
		want string
	}{{a, "fromA"}, {b, "fromB"}} {
		for _, decode := range []func() (*Log, error){
			func() (*Log, error) { return tc.r.Decode(topics, data) },
			func() (*Log, error) { return tc.r.DecodeLenient(topics, data) },
			func() (*Log, error) { return tc.r.DecodeFor(addr, topics, data) },
			func() (*Log, error) { return tc.r.DecodeLenientFor(addr, topics, data) },
		} {
			lg, err := decode()
			if err != nil || len(lg.Parameters) != 1 || lg.Parameters[0].Name != tc.want {
				t.Fatalf("want parameter %s, got log=%+v err=%v", tc.want, lg, err)
			}
		}
	}
	for _, decode := range []func() (*Log, error){
		func() (*Log, error) { return DecodeLenient(topics, data) },
		func() (*Log, error) { return DecodeLenientFor(addr, topics, data) },
	} {
		if lg, err := decode(); err != nil || lg.EventName != "" {
			t.Fatalf("package lenient decode saw a registration: %+v %v", lg, err)
		}
	}
}

// Making a built-in key ambiguous in one registry must not touch another: the
// copy covers the layout records, which registration mutates.
func TestRegistryBuiltinsAreDeepCopied(t *testing.T) {
	a := NewRegistry()
	conflicting := `[{"type":"event","name":"Transfer","inputs":[
		{"name":"x","type":"address","indexed":true},
		{"name":"y","type":"address","indexed":false},
		{"name":"z","type":"uint256","indexed":true}]}]`
	if err := a.RegisterABIJSON(conflicting); err != nil {
		t.Fatal(err)
	}
	key := hashSignature("Transfer(address,address,uint256)")
	topics := [][]byte{key[:], padAddr("1111111111111111111111111111111111111111"), padAddr("2222222222222222222222222222222222222222")}
	if _, err := a.Decode(topics, u256Topic(1)); !tron.HasCode(err, tron.CodeEventUnknown) {
		t.Fatalf("a: want ambiguous, got %v", err)
	}
	for name, decode := range map[string]func([][]byte, []byte) (*Log, error){"package": Decode, "fresh": NewRegistry().Decode} {
		if lg, err := decode(topics, u256Topic(1)); err != nil || lg.EventName != "Transfer" {
			t.Fatalf("%s: built-in Transfer was affected: %+v %v", name, lg, err)
		}
	}
	// a owns a copy of the signature it wrote; a fresh registry owns nothing.
	if a.global.defs[key] == builtins.global.defs[key] || len(NewRegistry().global.defs) != 0 {
		t.Fatal("a global write reached the shared built-ins")
	}
}

func TestRegistryABIFamiliesAreIsolated(t *testing.T) {
	a, b := NewRegistry(), NewRegistry()
	a.StoreABIFamily("codehash:01", "[]")
	if got, ok := a.ABIFamily("codehash:01"); !ok || got != "[]" {
		t.Fatalf("a.ABIFamily = %q, %v", got, ok)
	}
	if _, ok := b.ABIFamily("codehash:01"); ok {
		t.Fatal("b sees a's family ABI")
	}
}

func TestRegistryConcurrentUse(t *testing.T) {
	r := NewRegistry()
	addr := tronAddr(t, "00000000000000000000000000000000000000a2")
	abi := `[{"type":"event","name":"Concurrent","inputs":[{"name":"v","type":"uint256","indexed":true}]}]`
	topics, data := isolationLog("Concurrent")
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				if err := r.RegisterABIJSON(abi); err != nil {
					t.Error(err)
				}
				if err := r.ReplaceABIJSONForAddress(addr, abi); err != nil {
					t.Error(err)
				}
				r.StoreABIFamily("x", abi)
				r.ABIFamily("x")
				if _, err := r.DecodeLenientFor(addr, topics, data); err != nil {
					t.Error(err)
				}
				r.DecodeEventSignature(topics[0])
				if _, err := DecodeLenient(topics, data); err != nil {
					t.Error(err)
				}
				NewRegistry()
			}
		}()
	}
	wg.Wait()
}
