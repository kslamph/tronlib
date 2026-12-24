package contract

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"

	eABI "github.com/ethereum/go-ethereum/accounts/abi"
	eCommon "github.com/ethereum/go-ethereum/common"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
	"github.com/kslamph/tronlib/v2/tx"
)

// Instance is a typed view of one deployed contract: its ABI (fetched
// lazily from the chain or supplied via UseABI) drives encode, call,
// invoke and decode. Construct with NewInstance; the zero value is not
// usable.
type Instance struct {
	cp      rpc.ConnProvider
	address tron.Address
	events  *event.Registry

	mu      sync.Mutex
	abiJSON string // the loaded ABI JSON ("" until loaded)
	parsed  *eABI.ABI
}

// NewInstance returns an Instance for the contract at address. The ABI is
// NOT fetched here — loading happens lazily on first use (Call, Invoke,
// Decode), so constructing instances for contracts that are never touched
// costs nothing. Supply the ABI up front with UseABI to skip the network
// fetch; without it the first ABI-using call performs a GetContract RPC
// and fails with contract.not_found (no contract at the address),
// contract.no_abi (contract exists, publishes no ABI and no family ABI is
// registered) or contract.bad_abi (ABI present but unparseable). For
// factory-deployed contracts, UseABIFamily can register one ABI for all
// instances sharing a registry and the same code identity.
//
// Event definitions and family ABIs live in the Instance's event.Registry:
// the one given by WithRegistry, else a new one private to this Instance.
func NewInstance(cp rpc.ConnProvider, address tron.Address, opts ...Option) (*Instance, error) {
	const op = "contract.NewInstance"
	if cp == nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "cp is nil; pass a connected *rpc.Client"}
	}
	if address.IsZero() {
		return nil, &tron.Error{Code: tron.CodeAddressInvalid, Op: op, Hint: "contract address is unset; parse it with tron.ParseAddress"}
	}
	var events *event.Registry
	for _, o := range opts {
		if o.events != nil {
			events = o.events
		}
	}
	if events == nil {
		events = event.NewRegistry()
	}
	return &Instance{cp: cp, address: address, events: events}, nil
}

// EventRegistry returns the registry holding this contract's event
// definitions. Pass it to tx.WithRegistry to decode receipts with them, or
// decode logs through it directly.
func (i *Instance) EventRegistry() *event.Registry { return i.events }

// DynamicEnergy reads the contract's TIP-491 dynamic-energy state: the
// surcharge factor the node's VM is currently applying to this contract,
// with the tracked usage and the maintenance cycle it is effective for.
// It is a constant-call-cheap read (GetContractInfo) — no key, no
// signature, no spend. A fresh contract reads as the zero DynamicEnergy
// (factor 0, no penalty); an address with no contract is
// contract.not_found. See tx.DynamicEnergy for the factor semantics and
// tx.DynamicEnergy.PredictPenalty for turning it into a surcharge.
func (i *Instance) DynamicEnergy(ctx context.Context) (*tx.DynamicEnergy, error) {
	return tx.DynamicEnergyOf(ctx, i.cp, i.address)
}

// UpdateSetting builds an UpdateSettingContract transaction setting this
// contract's consume_user_resource_percent (0..100): the deployer's share
// of every call's energy cost. Only the deployer account may broadcast
// it. Bandwidth-only (NativeTx) — no energy, no simulation path.
func (i *Instance) UpdateSetting(ctx context.Context, owner tron.Address, percent int64) (*tx.NativeTx, error) {
	return tx.BuildUpdateSetting(ctx, i.cp, owner, i.address, percent)
}

// UpdateEnergyLimit builds an UpdateEnergyLimitContract transaction
// setting this contract's origin_energy_limit. Only the deployer account
// may broadcast it. Bandwidth-only (NativeTx).
func (i *Instance) UpdateEnergyLimit(ctx context.Context, owner tron.Address, limit int64) (*tx.NativeTx, error) {
	return tx.BuildUpdateEnergyLimit(ctx, i.cp, owner, i.address, limit)
}

// ClearABI builds a ClearABIContract transaction dropping this contract's
// published ABI. The contract keeps running. Only the deployer account
// may broadcast it. Bandwidth-only (NativeTx).
func (i *Instance) ClearABI(ctx context.Context, owner tron.Address) (*tx.NativeTx, error) {
	return tx.BuildClearABI(ctx, i.cp, owner, i.address)
}

// UseABI loads the contract's ABI from a Solidity JSON string, replacing
// any previously loaded ABI. Loading parses the JSON (contract.bad_abi on
// failure) and registers the ABI's event definitions for THIS contract's
// address in the Instance's registry (ReplaceABIJSONForAddress: earlier
// definitions of the same signatures at this address are dropped, others are
// kept), so logs emitted by this contract decode with their correct layout —
// that registry's DecodeFor and receipts read with it see them — without
// feeding its global scope, where another contract's conflicting layout for
// the same signature could not coexist.
func (i *Instance) UseABI(abiJSON string) error {
	parsed, err := parseAndRegisterABI(i.address, abiJSON, "contract.UseABI", i.events.ReplaceABIJSONForAddress)
	if err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.abiJSON = abiJSON
	i.parsed = parsed
	return nil
}

// parseAndRegisterABI validates the JSON (parse + event registration) and
// returns the parsed ABI — everything UseABI must do, WITHOUT taking the
// instance lock (the lazy load path calls it while i.mu is already held;
// locking here would deadlock). op is the operation to report in errors, so
// the lazy load path (contract.loadABI) is not mislabelled as UseABI.
// Event definitions land in addr's per-address scope: NewInstance rejects
// the unset address, so the scope is always a real contract's. register is
// ReplaceABIJSONForAddress for an ABI the caller supplied and
// RegisterABIJSONForAddressIfAbsent for one loaded lazily.
func parseAndRegisterABI(addr tron.Address, abiJSON, op string, register func(tron.Address, string) error) (*eABI.ABI, error) {
	if strings.TrimSpace(abiJSON) == "" {
		return nil, &tron.Error{Code: tron.CodeContractBadABI, Op: op, Hint: "ABI JSON is empty; pass the contract's Solidity ABI JSON"}
	}
	parsed, err := parseABIJSON(abiJSON)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeContractBadABI, Op: op, Hint: "the ABI JSON does not parse as a Solidity ABI", Cause: err}
	}
	if len(parsed.Methods) == 0 && len(parsed.Events) == 0 {
		return nil, &tron.Error{Code: tron.CodeContractBadABI, Op: op, Hint: "the ABI JSON carries no functions or events"}
	}
	// Feed this contract's scope so its logs decode with their own layout —
	// receipts and DecodeFor consult the address scope first, and the global
	// scope is not polluted (two contracts may disagree about a layout).
	if err := register(addr, abiJSON); err != nil {
		return nil, &tron.Error{Code: tron.CodeContractBadABI, Op: op, Hint: "the ABI JSON's event entries do not parse", Cause: err}
	}
	return parsed, nil
}

// loadABI performs the lazy network load (its event definitions are added only
// for signatures this address has none for): GetContract returns the
// SmartContract; no contract at the address is contract.not_found, a
// missing/empty ABI is looked up in the code-family registry before it is
// reported as contract.no_abi, and an unparseable one is contract.bad_abi.
// Failures are NOT cached — a transient transport error (chain.connection)
// retries on the next use.
func (i *Instance) loadABI(ctx context.Context) error {
	const op = "contract.loadABI"
	msg := &api.BytesMessage{Value: i.address.Bytes()}
	sc, err := rpc.GetContract(i.cp, ctx, msg)
	if err != nil {
		return err
	}
	if sc == nil || (len(sc.GetAbi().GetEntrys()) == 0 && len(sc.GetBytecode()) == 0 && len(sc.GetCodeHash()) == 0) {
		return &tron.Error{
			Code: tron.CodeContractNotFound,
			Op:   op,
			Hint: "no contract exists at this address; check the address (tron.ParseAddress) and the network",
		}
	}
	if sc.GetAbi() == nil || len(sc.GetAbi().GetEntrys()) == 0 {
		identity, identityErr := codeIdentity(sc)
		if identityErr == nil {
			if abiJSON, ok := i.events.ABIFamily(identity); ok {
				parsed, perr := parseAndRegisterABI(i.address, abiJSON, op, i.events.RegisterABIJSONForAddressIfAbsent)
				if perr == nil {
					i.abiJSON = abiJSON
					i.parsed = parsed
					return nil
				}
				return perr
			}
		}
		return &tron.Error{
			Code: tron.CodeContractNoABI,
			Op:   op,
			Hint: "the contract publishes no ABI on-chain; supply it with UseABI(json) or register a family ABI with UseABIFamily(ctx, json)",
		}
	}
	abiJSON, err := pbABIToJSON(sc.GetAbi())
	if err == nil {
		parsed, perr := parseAndRegisterABI(i.address, abiJSON, op, i.events.RegisterABIJSONForAddressIfAbsent)
		if perr == nil {
			// i.mu is already held by ensureABI — set the fields directly.
			i.abiJSON = abiJSON
			i.parsed = parsed
		} else {
			err = perr
		}
	}
	if err != nil {
		var te *tron.Error
		if !errors.As(err, &te) {
			err = &tron.Error{Code: tron.CodeContractBadABI, Op: op, Hint: "the on-chain ABI does not parse", Cause: err}
		}
		return err
	}
	return nil
}

// UseABIFamily validates abiJSON and registers it for this deployed
// contract's code identity in the Instance's registry. Other Instances sharing
// that registry (all of one tronlib.Client's) and the same code can then load
// it lazily when their node response has no ABI entries. The current
// instance also loads the ABI immediately and registers its events by address,
// replacing that address's definitions for the same signatures (as UseABI
// does). Instances that load it lazily never override an explicit ABI.
func (i *Instance) UseABIFamily(ctx context.Context, abiJSON string) error {
	const op = "contract.UseABIFamily"
	sc, err := rpc.GetContract(i.cp, ctx, &api.BytesMessage{Value: i.address.Bytes()})
	if err != nil {
		return err
	}
	if sc == nil || (len(sc.GetAbi().GetEntrys()) == 0 && len(sc.GetBytecode()) == 0 && len(sc.GetCodeHash()) == 0) {
		return &tron.Error{Code: tron.CodeContractNotFound, Op: op, Hint: "no contract exists at this address; check the address and network"}
	}
	identity, err := codeIdentity(sc)
	if err != nil {
		return &tron.Error{Code: tron.CodeContractNoABI, Op: op, Hint: "the node did not return a code hash or bytecode for this contract", Cause: err}
	}
	parsed, err := parseAndRegisterABI(i.address, abiJSON, op, i.events.ReplaceABIJSONForAddress)
	if err != nil {
		return err
	}
	i.events.StoreABIFamily(identity, abiJSON)
	i.mu.Lock()
	i.abiJSON = abiJSON
	i.parsed = parsed
	i.mu.Unlock()
	return nil
}

// ensureABI returns the parsed ABI, loading it lazily on first use.
func (i *Instance) ensureABI(ctx context.Context) (*eABI.ABI, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.parsed == nil {
		if err := i.loadABI(ctx); err != nil {
			return nil, err
		}
	}
	return i.parsed, nil
}

// ABI returns the loaded ABI JSON — empty until an ABI is loaded (UseABI,
// or the lazy fetch triggered by the first Call/Invoke/Decode). It
// performs no I/O.
func (i *Instance) ABI() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.abiJSON
}

// Methods returns the loaded ABI's function names, sorted: the call
// surface is enumerable, not an interface{} guess. Empty until an
// ABI is loaded (UseABI, or the lazy fetch triggered by the first
// Call/Invoke/Decode). It performs no I/O.
func (i *Instance) Methods() []string {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.parsed == nil {
		return nil
	}
	names := make([]string, 0, len(i.parsed.Methods))
	for name := range i.parsed.Methods {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// method looks a method up by name, triggering the lazy ABI load when
// needed. contract.method_unknown when absent.
func (i *Instance) method(ctx context.Context, name string) (*eABI.Method, error) {
	parsed, err := i.ensureABI(ctx)
	if err != nil {
		return nil, err
	}
	if m, ok := parsed.Methods[name]; ok {
		return &m, nil
	}
	return nil, &tron.Error{
		Code: tron.CodeContractMethodUnknown,
		Op:   "contract.Instance.method",
		Hint: fmt.Sprintf("method %q is not in the contract ABI; enumerate with Methods()", name),
	}
}

// encodeCall ABI-encodes method(args...) into call data: 4-byte selector
// + packed arguments (ported from v1 utils.EncodeMethod). Count and type
// mismatches are contract.arg_mismatch; the packing itself (dynamic
// offsets, the 0x41-stripped address form) is geth's.
func (i *Instance) encodeCall(ctx context.Context, name string, args []Arg) ([]byte, error) {
	const op = "contract.Instance.encode"
	m, err := i.method(ctx, name)
	if err != nil {
		return nil, err
	}
	if len(args) != len(m.Inputs) {
		return nil, &tron.Error{
			Code: tron.CodeContractArgMismatch,
			Op:   op,
			Hint: fmt.Sprintf("method %s takes %d argument(s), got %d; the declared types are (%s)",
				name, len(m.Inputs), len(args), strings.Join(inputTypeNames(m), ", ")),
		}
	}
	values := make([]any, len(args))
	for idx, arg := range args {
		declared := m.Inputs[idx].Type.String()
		got := arg.argABI()
		if declared != got {
			return nil, &tron.Error{
				Code: tron.CodeContractArgMismatch,
				Op:   op,
				Hint: fmt.Sprintf("argument %d of %s is declared %s but the Arg encodes %s", idx, name, declared, got),
			}
		}
		v, err := toEVMValue(arg)
		if err != nil {
			return nil, &tron.Error{Code: tron.CodeContractArgMismatch, Op: op, Hint: fmt.Sprintf("argument %d of %s: %v", idx, name, err)}
		}
		values[idx] = v
	}
	packed, err := m.Inputs.Pack(values...)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeContractArgMismatch, Op: op, Hint: fmt.Sprintf("arguments do not pack for %s's declared types", name), Cause: err}
	}
	return append(append([]byte{}, m.ID...), packed...), nil
}

func inputTypeNames(m *eABI.Method) []string {
	names := make([]string, len(m.Inputs))
	for idx, in := range m.Inputs {
		names[idx] = in.Type.String()
	}
	return names
}

// nullOwner is the owner_address Call sends: the node's
// triggerconstantcontract RPC requires the field, view calls spend
// nothing, and Call's signature has no owner. See the package doc.
var nullOwner = func() tron.Address {
	b := make([]byte, 21) // 20 zero bytes
	b[0] = 0x41           // the network prefix — the 0x41-prefixed null address
	a, err := tron.AddressFromBytes(b)
	if err != nil {
		panic("contract: null owner address is not constructible: " + err.Error())
	}
	return a
}()

// Call executes a view (constant) method end to end and returns the
// decoded result in one step: triggerconstantcontract, then decode the
// ConstantResult against the method's declared outputs. The call value is
// always 0 — a read cannot spend.
//
// The owner address is the null address (see the package doc). A
// node-level rejection surfaces as a *tron.Error classified through
// rpc's Return table. An explicit VM revert surfaces as contract.reverted,
// with a decoded Solidity reason in the Hint when available.
func (i *Instance) Call(ctx context.Context, method string, args ...Arg) (*Result, error) {
	blob, err := i.callRaw(ctx, "contract.Instance.Call", rpc.TriggerConstantContract, method, args)
	if err != nil {
		return nil, err
	}
	return i.decodeResult(ctx, method, blob)
}

// CallSolid is Call on solidified (final) state: the same encoding, revert
// handling and decoding, with the execution on the node's WalletSolidity
// service. A not-yet-loaded ABI is still fetched through the Wallet service
// (WalletSolidity has no GetContract); UseABI avoids that read.
func (i *Instance) CallSolid(ctx context.Context, method string, args ...Arg) (*Result, error) {
	blob, err := i.callRaw(ctx, "contract.Instance.CallSolid", rpc.TriggerConstantContractSolidity, method, args)
	if err != nil {
		return nil, err
	}
	return i.decodeResult(ctx, method, blob)
}

// CallRaw executes a view method like Call and returns the concatenated
// ConstantResult bytes for callers that need to validate the wire format.
func (i *Instance) CallRaw(ctx context.Context, method string, args ...Arg) ([]byte, error) {
	return i.callRaw(ctx, "contract.Instance.CallRaw", rpc.TriggerConstantContract, method, args)
}

// constantCall is the shape shared by the Wallet and WalletSolidity
// triggerconstantcontract wrappers.
type constantCall func(rpc.ConnProvider, context.Context, *core.TriggerSmartContract) (*api.TransactionExtention, error)

func (i *Instance) callRaw(ctx context.Context, op string, trigger constantCall, method string, args []Arg) ([]byte, error) {
	data, err := i.encodeCall(ctx, method, args)
	if err != nil {
		return nil, err
	}
	req := &core.TriggerSmartContract{
		OwnerAddress:    nullOwner.Bytes(),
		ContractAddress: i.address.Bytes(),
		Data:            data,
		CallValue:       0,
	}
	ext, err := trigger(i.cp, ctx, req)
	if err != nil {
		return nil, err
	}
	nodeReverted := isVMRevert(ext)
	if !nodeReverted {
		if err := rpc.ValidateTransactionResult(ext, op); err != nil {
			return nil, err
		}
	}
	// The node returns one entry per output value; v1 concatenated them
	// and so does this decode path (a single-blob decode).
	var blob []byte
	for _, r := range ext.GetConstantResult() {
		blob = append(blob, r...)
	}
	if nodeReverted {
		return nil, revertError(op, blob)
	}
	return blob, nil
}

// CallAtBlock is the block-anchored read. The v4.8.2 Wallet API
// has NO block anchor on triggerconstantcontract — the pb
// TriggerSmartContract message carries owner/contract/value/data/token
// fields only — so v2 refuses instead of silently calling at head, which
// would return the wrong block's state with no signal. Use Call in a
// caller-controlled polling loop for client-side historical/TWAP samples;
// archive-node reads need an upstream API addition.
func (i *Instance) CallAtBlock(ctx context.Context, block uint64, method string, args ...Arg) (*Result, error) { //nolint:revive // unused-parameter: unimplemented stub — ctx belongs to the archive-node RPC this reserves a signature for
	const op = "contract.Instance.CallAtBlock"
	return nil, &tron.Error{
		Code:  tron.CodeRPCMethodFailed,
		Op:    op,
		Hint:  fmt.Sprintf("block-anchored constant calls are not supported by the node's Wallet API: TriggerSmartContract carries no block anchor (block %d requested); use Call for head state", block),
		Cause: errors.New("triggerconstantcontract has no block-anchored variant in the Wallet API"),
	}
}

// Invoke builds a state-changing call transaction: encode, then
// the tx builder's TriggerSmartContract. Returns *tx.ContractTx — the DAG
// direction contract → tx. The ABI is loaded (and its events
// registered in EventRegistry()) before encoding, so the
// transaction's eventual receipt decodes this contract's events when it is
// read with that registry (Client.Broadcast/Wait, or tx.WithRegistry).
func (i *Instance) Invoke(ctx context.Context, owner tron.Address, value tron.SUN, method string, args ...Arg) (*tx.ContractTx, error) {
	const op = "contract.Instance.Invoke"
	if owner.IsZero() {
		return nil, &tron.Error{Code: tron.CodeAddressInvalid, Op: op, Hint: "owner address is unset; Invoke needs the account that will sign and broadcast"}
	}
	data, err := i.encodeCall(ctx, method, args)
	if err != nil {
		return nil, err
	}
	return tx.BuildTriggerSmartContract(ctx, i.cp, owner, i.address, data, value)
}

// Decode decodes a raw ABI return value for a known method into a typed
// Result — the partner of tx.Estimate.ConstantResult, which tx
// cannot decode itself (the DAG direction contract → tx forbids it).
// If no ABI is loaded yet, the lazy network fetch runs against a
// background context; use DecodeContext to bound that fetch, or load the
// ABI with UseABI first to decode offline.
func (i *Instance) Decode(method string, data []byte) (*Result, error) {
	return i.decodeResult(context.Background(), method, data)
}

// DecodeContext is Decode with a caller-supplied context, so the lazy ABI
// fetch (when no ABI is loaded yet) honors the caller's deadline and
// cancellation. Decode itself is the context.Background shorthand.
func (i *Instance) DecodeContext(ctx context.Context, method string, data []byte) (*Result, error) {
	return i.decodeResult(ctx, method, data)
}

// decodeResult unpacks data against method's declared outputs (ported
// from v1 abiProcessor.DecodeResult) and maps the decoded values onto
// Result's accessor shapes: addresses re-prepended with 0x41, integers as
// *big.Int, bytesN normalized to slices, multi-output returns as []any.
func (i *Instance) decodeResult(ctx context.Context, method string, data []byte) (*Result, error) {
	const op = "contract.Instance.Decode"
	m, err := i.method(ctx, method)
	if err != nil {
		return nil, err
	}
	if len(m.Outputs) == 0 {
		return &Result{}, nil
	}
	raw, err := m.Outputs.Unpack(data)
	if err != nil {
		return nil, &tron.Error{
			Code:  tron.CodeContractArgMismatch,
			Op:    op,
			Hint:  fmt.Sprintf("data does not decode as %s's declared output types (%s)", method, strings.Join(outputTypeNames(m), ", ")),
			Cause: err,
		}
	}
	return &Result{val: convertDecoded(raw, m.Outputs)}, nil
}

func outputTypeNames(m *eABI.Method) []string {
	names := make([]string, len(m.Outputs))
	for idx, out := range m.Outputs {
		names[idx] = out.Type.String()
	}
	return names
}

// convertDecoded maps geth's unpacked values onto Result's accessor shapes.
// Single-output methods yield the converted value directly; multi-output
// methods yield []any (the singular accessors then fail with
// contract.result_type_mismatch — see the package doc).
func convertDecoded(values []any, args eABI.Arguments) any {
	converted := make([]any, len(values))
	for idx, v := range values {
		var paramType string
		if idx < len(args) {
			paramType = args[idx].Type.String()
		}
		converted[idx] = convertOne(v, paramType)
	}
	if len(args) == 1 && len(values) == 1 {
		return converted[0]
	}
	return converted
}

// convertOne maps one geth-decoded value (or one element of a collection)
// onto Result's accessor shapes. paramType is the declared Solidity type of
// that value ("address[]", "bytes32[2]", ...); it names the element type
// when a collection is empty and there is no element to infer it from.
//
// Scalars: an address is re-prepended with 0x41, a bytesN [N]byte becomes a
// []byte copy. Collections: geth decodes these as TYPED slices/arrays
// ([]common.Address, [2][32]byte, ...), NOT []any, so each element is
// converted recursively and re-collected into a typed slice of the
// converted element type. A []byte (dynamic bytes, bytesN) is passed
// through untouched — it is a slice of uint8, not a collection of values.
func convertOne(v any, paramType string) any {
	switch val := v.(type) {
	case eCommon.Address:
		if a, err := tronAddressFromEVM(val); err == nil {
			return a
		}
		return v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Array:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return bytesFromUintArray(rv)
		}
		return convertCollection(rv, paramType)
	case reflect.Slice:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			return v // dynamic bytes: already []byte
		}
		return convertCollection(rv, paramType)
	}
	return v
}

// bytesFromUintArray copies a fixed [N]byte (geth's bytesN shape) into a
// fresh []byte, so the Result never aliases the unpacker's buffer.
func bytesFromUintArray(rv reflect.Value) []byte {
	out := make([]byte, rv.Len())
	for i := range out {
		out[i] = byte(rv.Index(i).Uint()) //nolint:gosec // G115: reflect Kind is Uint8 (a []byte value), so Uint() holds 0..255
	}
	return out
}

// convertCollection converts each element of a geth-decoded slice/array and
// re-collects them into a typed slice. When no element changes type and the
// declared base needs no conversion (e.g. uint256[]), the original value is
// returned as-is.
func convertCollection(rv reflect.Value, paramType string) any {
	base := baseABIType(paramType)
	elems := make([]any, rv.Len())
	changed := false
	for i := 0; i < rv.Len(); i++ {
		elems[i] = convertOne(rv.Index(i).Interface(), base)
		if reflect.TypeOf(elems[i]) != rv.Type().Elem() {
			changed = true
		}
	}
	if !changed && !baseNeedsConversion(base) {
		return rv.Interface()
	}
	return typedSlice(elems, base)
}

// baseABIType strips the array suffix from a declared type: "address[][]"
// -> "address", "bytes32[2]" -> "bytes32".
func baseABIType(paramType string) string {
	if k := strings.Index(paramType, "["); k >= 0 {
		return paramType[:k]
	}
	return paramType
}

// baseNeedsConversion reports whether a declared base type is one whose
// elements convert, so an EMPTY collection must still be re-typed (an empty
// address[] must yield []tron.Address, not geth's []common.Address).
func baseNeedsConversion(base string) bool {
	return base == "address" || strings.HasPrefix(base, "bytes")
}

// typedSlice builds a []T from converted elements, where T is the first
// element's type (or, for an empty collection, the type the declared base
// maps to). A heterogeneous slice cannot be typed and is returned as []any
// so the accessors fail closed rather than mis-typing.
func typedSlice(elems []any, base string) any {
	var elemType reflect.Type
	switch {
	case len(elems) > 0:
		elemType = reflect.TypeOf(elems[0])
	case base == "address":
		elemType = reflect.TypeOf(tron.Address{})
	case strings.HasPrefix(base, "bytes"):
		elemType = reflect.TypeOf([]byte{})
	default:
		return elems
	}
	out := reflect.MakeSlice(reflect.SliceOf(elemType), len(elems), len(elems))
	for i, e := range elems {
		if reflect.TypeOf(e) != elemType {
			return elems
		}
		out.Index(i).Set(reflect.ValueOf(e))
	}
	return out.Interface()
}
