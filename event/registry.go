package event

import (
	"fmt"
	"strings"
	"sync"

	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// ParamDef is a compact representation of an event parameter definition.
type ParamDef struct {
	Type    string
	Indexed bool
	Name    string
}

// Definition is a compact representation of an event definition. It is keyed in
// the registry by the FULL 32 bytes of keccak256("Name(type,...)") — a log's
// entire first topic, not a prefix of it — together with its number of indexed
// parameters. Keying on a 4-byte prefix let two unrelated signatures share one
// slot, and one of them silently decoded against the other's definition.
type Definition struct {
	Name   string
	Inputs []ParamDef
}

// signature returns the canonical event signature whose keccak256 is the
// registry key ("Transfer(address,address,uint256)"). It delegates to
// CanonicalSignature, the exported single source of the join rule, so the
// registry and out-of-process tooling derive identical hashes.
func (d *Definition) signature() string {
	types := make([]string, len(d.Inputs))
	for i, in := range d.Inputs {
		types[i] = in.Type
	}
	return CanonicalSignature(d.Name, types)
}

// sigKey is the registry key: the whole signature hash, matching the length of
// a real topics[0].
type sigKey [32]byte

// sigKeyOf hashes a full signature string through the package's one keccak
// primitive (hashSignature), the same one SignatureKey uses.
func sigKeyOf(signature string) sigKey {
	return sigKey(hashSignature(signature))
}

// scope is one namespace of event definitions: the process-wide global
// registry, or the per-address registry of one emitting contract.
//
// Definitions are keyed by (signature hash, number of indexed parameters),
// because a log's topic count selects between them: TRC-20's Transfer (2
// indexed) and TRC-721's (3 indexed) share a signature and coexist.
type scope struct {
	defs map[sigKey]*sigEntry
}

// sigEntry holds the layouts on file for one signature. It always has at least
// one layout.
type sigEntry struct {
	// first is the first definition registered for the signature.
	first   *Definition
	layouts map[int]*layout // by indexed parameter count
}

// layout is the definition for one (signature, indexed count) key. ambiguous
// marks that two definitions with that key index different parameters: it
// then refuses to decode, since either choice would mis-assign values for at
// least one of the two contracts.
type layout struct {
	def       *Definition
	ambiguous bool
}

func newScope() *scope {
	return &scope{defs: make(map[sigKey]*sigEntry)}
}

var (
	mu     sync.RWMutex
	global = newScope()
	// scoped holds per-emitting-contract registries, consulted by DecodeFor
	// before the global registry. tron.Address is a value struct (a base58
	// string plus a [21]byte array), so it is usable as a map key.
	scoped = make(map[tron.Address]*scope)
)

// RegisterABIJSON registers all event entries from a Solidity JSON ABI
// string in the global registry. Non-event entries are ignored; registering an
// empty or event-free ABI is a no-op, not an error. Events with a tuple
// parameter are skipped too: without the tuple's components their signature
// hash cannot be derived, so they do not decode.
//
// Definitions are keyed by signature and number of indexed parameters, so
// layouts that differ in that number coexist and a log's topic count picks
// one. Two definitions under one key that differ only in names keep the first
// one (built-ins are registered first). Two that differ in types or in which
// parameters are indexed make that key ambiguous: it no longer decodes,
// globally or through DecodeFor, until the emitting contract registers its own
// ABI with RegisterABIJSONForAddress. Overwriting is not allowed: last writer
// would win, and the other contract's logs would decode against the wrong
// layout.
func RegisterABIJSON(abiJSON string) error {
	parsed, err := newSimpleABIParser().parseABI(abiJSON)
	if err != nil {
		return err
	}
	return RegisterABIObject(parsed)
}

// RegisterABIObject registers all event entries from a SmartContract_ABI
// protobuf object. Same semantics as RegisterABIJSON.
func RegisterABIObject(abi *core.SmartContract_ABI) error {
	if abi == nil {
		return fmt.Errorf("nil ABI")
	}
	registerDefs(tron.Address{}, eventDefs(abi.Entrys), registerAdd)
	return nil
}

// RegisterABIJSONForAddress registers all event entries from a Solidity JSON
// ABI string for one emitting contract. Logs from that address decode with
// these definitions even when the global registry disagrees about the layout;
// logs from any other address never see them. A signature registered for the
// address is answered by the address alone: a log whose topic count none of
// its layouts has is rejected, not retried against the global registry.
//
// Registrations accumulate under the same rules as RegisterABIJSON; use
// ReplaceABIJSONForAddress to supersede earlier ones. addr must be a real
// address: the unset one is the global registry, not a scope.
func RegisterABIJSONForAddress(addr tron.Address, abiJSON string) error {
	return registerJSONForAddress("event.RegisterABIJSONForAddress", addr, abiJSON, registerAdd)
}

// ReplaceABIJSONForAddress is RegisterABIJSONForAddress, except that it first
// drops the address's definitions for every signature abiJSON declares.
// Definitions for other signatures are left alone.
func ReplaceABIJSONForAddress(addr tron.Address, abiJSON string) error {
	return registerJSONForAddress("event.ReplaceABIJSONForAddress", addr, abiJSON, registerReplace)
}

// RegisterABIJSONForAddressIfAbsent is RegisterABIJSONForAddress, except that
// it only registers signatures the address has no definition for, so it never
// overrides or conflicts with an earlier registration. It suits ABIs obtained
// implicitly, such as one fetched from the chain.
func RegisterABIJSONForAddressIfAbsent(addr tron.Address, abiJSON string) error {
	return registerJSONForAddress("event.RegisterABIJSONForAddressIfAbsent", addr, abiJSON, registerIfAbsent)
}

func registerJSONForAddress(op string, addr tron.Address, abiJSON string, mode registerMode) error {
	if err := requireScopeAddress(op, addr); err != nil {
		return err
	}
	parsed, err := newSimpleABIParser().parseABI(abiJSON)
	if err != nil {
		return err
	}
	registerDefs(addr, eventDefs(parsed.Entrys), mode)
	return nil
}

// RegisterABIObjectForAddress registers all event entries from a
// SmartContract_ABI protobuf object for one emitting contract. Same semantics
// as RegisterABIJSONForAddress.
func RegisterABIObjectForAddress(addr tron.Address, abi *core.SmartContract_ABI) error {
	if err := requireScopeAddress("event.RegisterABIObjectForAddress", addr); err != nil {
		return err
	}
	if abi == nil {
		return fmt.Errorf("nil ABI")
	}
	registerDefs(addr, eventDefs(abi.Entrys), registerAdd)
	return nil
}

// requireScopeAddress rejects the unset address: registering against it would
// silently mean "global" while looking like an address-scoped call.
func requireScopeAddress(op string, addr tron.Address) error {
	if addr.IsZero() {
		return &tron.Error{
			Code: tron.CodeAddressInvalid,
			Op:   op,
			Hint: "the unset address is not a scope; pass the emitting contract's address, or use RegisterABIJSON to register globally",
		}
	}
	return nil
}

// eventDefs converts ABI entries into definitions, ignoring entries that are
// not events and events with a tuple parameter (a *core.SmartContract_ABI
// carries no tuple components, so their topic hash cannot be derived). Nil
// inputs are dropped. Shared by every registration entry point.
func eventDefs(entries []*core.SmartContract_ABI_Entry) []*Definition {
	var defs []*Definition
next:
	for _, entry := range entries {
		if entry == nil || entry.Type != core.SmartContract_ABI_Entry_Event {
			continue
		}
		inputs := make([]ParamDef, 0, len(entry.Inputs))
		for _, in := range entry.Inputs {
			if in == nil {
				continue
			}
			if strings.HasPrefix(in.Type, "tuple") {
				continue next
			}
			inputs = append(inputs, ParamDef{Type: in.Type, Indexed: in.Indexed, Name: in.Name})
		}
		defs = append(defs, &Definition{Name: entry.Name, Inputs: inputs})
	}
	return defs
}

// registerMode says how a registration treats what a scope already holds.
type registerMode int

const (
	registerAdd      registerMode = iota // accumulate; disagreements become ambiguous
	registerReplace                      // drop the batch's signatures first
	registerIfAbsent                     // skip signatures already on file
)

// registerDefs registers defs in the scope for addr (global when addr is
// unset). Registrations are applied in order under one lock so that a
// self-conflicting ABI is deterministic to decode.
func registerDefs(addr tron.Address, defs []*Definition, mode registerMode) {
	if len(defs) == 0 {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	s := global
	if !addr.IsZero() {
		s = scoped[addr]
		if s == nil {
			s = newScope()
			scoped[addr] = s
		}
	}
	// Both modes are decided for the whole batch before anything is inserted,
	// so two layouts of one signature within a batch are treated alike.
	keys := make([]sigKey, len(defs))
	present := make(map[sigKey]bool)
	for i, def := range defs {
		keys[i] = sigKeyOf(def.signature())
		if _, ok := s.defs[keys[i]]; ok {
			present[keys[i]] = true
		}
	}
	for i, def := range defs {
		switch mode {
		case registerReplace:
			if present[keys[i]] {
				delete(s.defs, keys[i])
				delete(present, keys[i])
			}
		case registerIfAbsent:
			if present[keys[i]] {
				continue
			}
		}
		s.register(keys[i], def)
	}
}

// register applies the identity/ambiguity rule to one definition.
func (s *scope) register(key sigKey, def *Definition) {
	entry, ok := s.defs[key]
	if !ok {
		entry = &sigEntry{first: def, layouts: make(map[int]*layout)}
		s.defs[key] = entry
	}
	n := def.indexedCount()
	existing, ok := entry.layouts[n]
	if !ok {
		entry.layouts[n] = &layout{def: def}
		return
	}
	if !sameLayout(existing.def, def) {
		existing.ambiguous = true
	}
	// Same layout: the first definition (and its names) stays, and an existing
	// ambiguity is not repaired.
}

// indexedCount is the number of indexed parameters: a log of this definition
// carries that many topics after the signature topic.
func (d *Definition) indexedCount() int {
	n := 0
	for _, in := range d.Inputs {
		if in.Indexed {
			n++
		}
	}
	return n
}

// sameLayout reports whether two definitions read a log identically: same
// types and indexed flags in the same order. Names are ignored.
func sameLayout(a, b *Definition) bool {
	if len(a.Inputs) != len(b.Inputs) {
		return false
	}
	for i := range a.Inputs {
		if a.Inputs[i].Type != b.Inputs[i].Type || a.Inputs[i].Indexed != b.Inputs[i].Indexed {
			return false
		}
	}
	return true
}

// registerBuiltin inserts defs into the global registry without overwriting or
// conflicting with what is already there — built-ins never displace an
// explicit registration. Called by BuiltinTRC20's explicit re-assertion and by
// the generated table's init().
//
// Every key is derived from the definition itself (sigKeyOf of its canonical
// signature, plus its indexed count), so built-ins land on the same keys as
// ABI registrations; generated entries carry no selector at all.
// TestBuiltinTableCountAndKeys pins that each generated entry's table key
// equals that derived key, that the keys are distinct, and that every
// definition is reachable in the global registry by it.
func registerBuiltin(defs []*Definition) {
	mu.Lock()
	defer mu.Unlock()
	for _, def := range defs {
		key := sigKeyOf(def.signature())
		if entry, ok := global.defs[key]; ok {
			if _, exists := entry.layouts[def.indexedCount()]; exists {
				continue
			}
		}
		global.register(key, def)
	}
}

// lookupResult is the outcome of resolving a log's signature and topic count.
type lookupResult int

const (
	lookupFound         lookupResult = iota
	lookupUnknown                    // no definition for the signature
	lookupAmbiguous                  // conflicting layouts for the key
	lookupCountMismatch              // signature known, but not with this count
)

// lookup resolves the definition for a signature topic emitted by addr with
// indexed further topics. addr's registry answers if it has that signature
// with that count; otherwise the global registry does, so a scoped definition
// of one shape never hides the global one of another.
func lookup(addr tron.Address, key sigKey, indexed int) (*Definition, lookupResult) {
	mu.RLock()
	defer mu.RUnlock()
	scopes := []*scope{global}
	if !addr.IsZero() {
		if s, ok := scoped[addr]; ok {
			scopes = []*scope{s, global}
		}
	}
	known := false
	for _, s := range scopes {
		entry := s.defs[key]
		if entry == nil {
			continue
		}
		known = true
		if l, ok := entry.layouts[indexed]; ok {
			if l.ambiguous {
				return nil, lookupAmbiguous
			}
			return l.def, lookupFound
		}
	}
	if known {
		return nil, lookupCountMismatch
	}
	return nil, lookupUnknown
}

// globalDef returns the first definition the global registry holds for key,
// ignoring indexed counts and ambiguity. DecodeEventSignature can afford that:
// definitions sharing a key have the same hashed signature by construction, so
// the signature string is the same whichever layout answers.
func globalDef(key sigKey) *Definition {
	mu.RLock()
	defer mu.RUnlock()
	if entry, ok := global.defs[key]; ok {
		return entry.first
	}
	return nil
}
