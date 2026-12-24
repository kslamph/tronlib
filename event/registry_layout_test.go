package event

import (
	"math/big"
	"testing"

	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// The registry is process-wide, so every test here (except the Transfer one,
// which is about a built-in signature) uses its own event names.

func wantCode(t *testing.T, label string, err error, code tron.Code) {
	t.Helper()
	if !tron.HasCode(err, code) {
		t.Errorf("%s: err = %v, want %v", label, err, code)
	}
}

// Bug 1: registering a renamed TRC-20 Transfer or a TRC-721 Transfer must not
// disable TRC-20 decoding.
func TestTransferVariantsCoexistGlobally(t *testing.T) {
	reg := NewRegistry()
	const renamed = `[{"type":"event","name":"Transfer","inputs":[
		{"name":"src","type":"address","indexed":true},
		{"name":"dst","type":"address","indexed":true},
		{"name":"wad","type":"uint256"}]}]`
	const nft = `[{"type":"event","name":"Transfer","inputs":[
		{"name":"from","type":"address","indexed":true},
		{"name":"to","type":"address","indexed":true},
		{"name":"tokenId","type":"uint256","indexed":true}]}]`
	for _, abi := range []string{renamed, nft} {
		if err := reg.RegisterABIJSON(abi); err != nil {
			t.Fatalf("RegisterABIJSON: %v", err)
		}
	}
	sig := mustHex(transferFixture.sig)

	lg, err := reg.Decode([][]byte{sig, transferFixture.from, transferFixture.to}, transferFixture.value)
	if err != nil {
		t.Fatalf("TRC-20 decode: %v", err)
	}
	if lg.EventName != "Transfer" || lg.Parameters[2].Name != "value" {
		t.Errorf("TRC-20 = %q, third param %q; want Transfer with the first-registered name %q", lg.EventName, lg.Parameters[2].Name, "value")
	}

	lg, err = reg.Decode([][]byte{sig, transferFixture.from, transferFixture.to, u256Topic(9)}, nil)
	if err != nil {
		t.Fatalf("TRC-721 decode: %v", err)
	}
	if lg.Parameters[2].Name != "tokenId" || lg.Parameters[2].Value.(*big.Int).Int64() != 9 {
		t.Errorf("TRC-721 third param = %+v, want tokenId=9", lg.Parameters[2])
	}
	if s, ok := reg.DecodeEventSignature(sig); !ok || s != "Transfer(address,address,uint256)" {
		t.Errorf("DecodeEventSignature = (%q, %v)", s, ok)
	}
}

// Bug 2: a topic count no definition has is arg_mismatch, not a silent decode.
func TestTopicCountMismatch(t *testing.T) {
	reg := NewRegistry()
	abi := abiWithLayout("CountMismatch", true, false, false)
	if err := reg.RegisterABIJSON(abi); err != nil {
		t.Fatal(err)
	}
	sig := keccakTopic(t, "CountMismatch(address,address,uint256)")
	data := append(append([]byte{}, wordB...), u256Topic(1)...)

	_, err := reg.Decode([][]byte{sig, wordA, wordB}, data)
	wantCode(t, "surplus topic", err, tron.CodeContractArgMismatch)
	_, err = reg.DecodeLenient([][]byte{sig, wordA, wordB}, data)
	wantCode(t, "surplus topic, lenient", err, tron.CodeContractArgMismatch)
	_, err = reg.Decode([][]byte{sig}, data)
	wantCode(t, "missing topic", err, tron.CodeContractArgMismatch)
}

// A scoped definition of one shape must not hide the global one of another: a
// contract whose ABI declares a different Transfer can still emit the standard
// one, and losing its name loses a deposit.
func TestScopedCountMissFallsBackToGlobal(t *testing.T) {
	reg := NewRegistry()
	addr := tronAddr(t, "1010101010101010101010101010101010101010")
	if err := reg.RegisterABIJSON(abiWithLayout("ScopedCount", true, true, false)); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterABIJSONForAddress(addr, abiWithLayout("ScopedCount", true, false, false)); err != nil {
		t.Fatal(err)
	}
	sig := keccakTopic(t, "ScopedCount(address,address,uint256)")
	lg, err := reg.DecodeFor(addr, [][]byte{sig, wordA, wordB}, u256Topic(1))
	if err != nil || lg.EventName != "ScopedCount" || len(lg.Parameters) != 3 {
		t.Fatalf("log=%+v err=%v", lg, err)
	}
	_, err = reg.DecodeFor(addr, [][]byte{sig, wordA, wordB, u256Topic(1)}, nil)
	wantCode(t, "no scope has 3", err, tron.CodeContractArgMismatch)
}

// Bug 2: surplus data is rejected when every non-indexed type is static.
func TestSurplusData(t *testing.T) {
	reg := NewRegistry()
	const abi = `[
		{"type":"event","name":"AllTopics","inputs":[{"name":"a","type":"uint256","indexed":true}]},
		{"type":"event","name":"StaticData","inputs":[{"name":"a","type":"uint256[2][2]"},{"name":"b","type":"bool"}]},
		{"type":"event","name":"DynData","inputs":[{"name":"a","type":"uint256"},{"name":"s","type":"string"}]}
	]`
	if err := reg.RegisterABIJSON(abi); err != nil {
		t.Fatal(err)
	}

	sig := keccakTopic(t, "AllTopics(uint256)")
	_, err := reg.Decode([][]byte{sig, u256Topic(1)}, u256Topic(2))
	wantCode(t, "data with no non-indexed params", err, tron.CodeContractArgMismatch)

	sig = keccakTopic(t, "StaticData(uint256[2][2],bool)")
	exact := make([]byte, 5*32)
	if _, err := reg.Decode([][]byte{sig}, exact); err != nil {
		t.Errorf("exact static data: %v", err)
	}
	_, err = reg.Decode([][]byte{sig}, make([]byte, 6*32))
	wantCode(t, "surplus static data", err, tron.CodeContractArgMismatch)

	// uint256 1, offset 0x40, length 0, then a trailing word.
	data := append(append(append(u256Topic(1), u256Topic(0x40)...), u256Topic(0)...), u256Topic(0)...)
	if _, err := reg.Decode([][]byte{keccakTopic(t, "DynData(uint256,string)")}, data); err != nil {
		t.Errorf("trailing data after a dynamic type is tolerated: %v", err)
	}
}

// Bug 2: noncanonical indexed address and bool words are arg_mismatch.
func TestNoncanonicalIndexedValues(t *testing.T) {
	reg := NewRegistry()
	const abi = `[
		{"type":"event","name":"CanonAddr","inputs":[{"name":"a","type":"address","indexed":true}]},
		{"type":"event","name":"CanonBool","inputs":[{"name":"b","type":"bool","indexed":true}]}
	]`
	if err := reg.RegisterABIJSON(abi); err != nil {
		t.Fatal(err)
	}
	addrSig := keccakTopic(t, "CanonAddr(address)")
	boolSig := keccakTopic(t, "CanonBool(bool)")
	dirty := append([]byte{}, wordA...)
	dirty[11] = 0x42
	high := u256Topic(1)
	high[0] = 1
	for label, topics := range map[string][][]byte{
		"address upper bytes": {addrSig, dirty},
		"address short topic": {addrSig, wordA[12:]},
		"bool 2":              {boolSig, u256Topic(2)},
		"bool upper bytes":    {boolSig, high},
		"bool short topic":    {boolSig, {1}},
	} {
		_, err := reg.Decode(topics, nil)
		wantCode(t, label, err, tron.CodeContractArgMismatch)
	}
	for _, v := range []int64{0, 1} {
		lg, err := reg.Decode([][]byte{boolSig, u256Topic(v)}, nil)
		if err != nil || lg.Parameters[0].Value.(bool) != (v == 1) {
			t.Errorf("bool %d: log=%+v err=%v", v, lg, err)
		}
	}
}

// Bug 4: tuple events have no derivable topic hash here, so they are skipped.
func TestTupleEventsAreSkipped(t *testing.T) {
	reg := NewRegistry()
	const abi = `[
		{"type":"event","name":"TupleA","inputs":[{"name":"t","type":"tuple"}]},
		{"type":"event","name":"TupleB","inputs":[{"name":"n","type":"uint256"},{"name":"t","type":"tuple[]"}]}
	]`
	if err := reg.RegisterABIJSON(abi); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"TupleA(tuple)", "TupleB(uint256,tuple[])"} {
		if got, ok := reg.DecodeEventSignature(keccakTopic(t, s)); ok {
			t.Errorf("registered %q, want skipped", got)
		}
	}
}

// Bug 5: a nil input leaves no empty ParamDef behind.
func TestNilInputsAreDropped(t *testing.T) {
	reg := NewRegistry()
	err := reg.RegisterABIObject(&core.SmartContract_ABI{Entrys: []*core.SmartContract_ABI_Entry{{
		Type:   core.SmartContract_ABI_Entry_Event,
		Name:   "NilInput",
		Inputs: []*core.SmartContract_ABI_Entry_Param{nil, {Name: "n", Type: "uint256"}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	lg, err := reg.Decode([][]byte{keccakTopic(t, "NilInput(uint256)")}, u256Topic(3))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(lg.Parameters) != 1 {
		t.Errorf("params = %+v, want 1", lg.Parameters)
	}
}

// Two layouts of one signature within a single batch both land, whether the
// batch replaces an earlier definition or fills an empty scope.
func TestAddressBatchKeepsBothLayouts(t *testing.T) {
	reg := NewRegistry()
	const both = `[
		{"type":"event","name":"Batch","inputs":[{"name":"a","type":"uint256","indexed":true},{"name":"b","type":"uint256"}]},
		{"type":"event","name":"Batch","inputs":[{"name":"a","type":"uint256","indexed":true},{"name":"b","type":"uint256","indexed":true}]}]`
	replaced := tronAddr(t, "2020202020202020202020202020202020202020")
	fresh := tronAddr(t, "3030303030303030303030303030303030303030")
	old := `[{"type":"event","name":"Batch","inputs":[{"name":"a","type":"uint256"},{"name":"b","type":"uint256"}]}]`
	if err := reg.RegisterABIJSONForAddress(replaced, old); err != nil {
		t.Fatal(err)
	}
	if err := reg.ReplaceABIJSONForAddress(replaced, both); err != nil {
		t.Fatal(err)
	}
	if err := reg.RegisterABIJSONForAddressIfAbsent(fresh, both); err != nil {
		t.Fatal(err)
	}
	sig := keccakTopic(t, "Batch(uint256,uint256)")
	for _, addr := range []tron.Address{replaced, fresh} {
		if _, err := reg.DecodeFor(addr, [][]byte{sig, u256Topic(1)}, u256Topic(2)); err != nil {
			t.Errorf("%v one indexed: %v", addr, err)
		}
		if _, err := reg.DecodeFor(addr, [][]byte{sig, u256Topic(1), u256Topic(2)}, nil); err != nil {
			t.Errorf("%v two indexed: %v", addr, err)
		}
	}
	_, err := reg.DecodeFor(replaced, [][]byte{sig}, append(u256Topic(1), u256Topic(2)...))
	wantCode(t, "replaced layout", err, tron.CodeContractArgMismatch)
}
