// Package contract binds a deployed smart contract's ABI to typed Go calls:
// Instance encodes sealed Arg values into call data, executes reads
// (Call), state-changing calls (Invoke — producing a *tx.ContractTx), and
// decodes raw ABI output into typed Result values with enumerable
// accessors.
//
// The layering is strict: contract depends on tx (Invoke returns
// *tx.ContractTx), rpc, event and tron — never the reverse.
//
// The ABI is loaded once and cached: either explicitly with UseABI(json),
// by registering a reusable code-family ABI with UseABIFamily(ctx, json),
// or lazily from the chain (GetContract) on first use. A no-ABI contract can
// reuse a family ABI when its code hash (or bytecode fallback identity) was
// registered first. Loading also registers the ABI's event definitions in the
// instance's event.Registry (EventRegistry), so that registry's DecodeFor works
// for the instance's events without a second registration step.
//
// Nothing is process-global: event definitions and family ABIs live in the
// registry. Instances from one tronlib.Client share the client's; elsewhere,
// WithRegistry shares one, and an Instance given none has its own.
//
// Address rule: AddressArg strips TRON's 0x41
// prefix and encodes the 20-byte ABI form; Result.Address() re-prepends
// 0x41. AddressSliceArg/Result.Addresses() apply the same rule element-wise
// to address[]/address[N]. Sending the 21-byte value padded to 32 is the
// most common ABI-encoding mistake on TRON — it encodes cleanly, executes,
// and reads the wrong slot. The round-trip is pinned by test.
//
// Result wraps ONE decoded ABI return value. Methods that return no
// values decode to an IsNil Result; methods returning multiple values
// decode to a multi-value Result whose singular accessors fail with
// contract.result_type_mismatch — Result deliberately has no
// positional accessor, so multi-value returns are out of its model.
//
// Call's owner: Call takes no owner parameter (view calls do
// not spend anything), but the node's triggerconstantcontract RPC
// requires an owner_address field. Call sends the 0x41-prefixed null
// address (20 zero bytes). If a node ever rejects that owner, the
// signature will need an owner parameter — an architecture change, not a local
// fix.
//
// Methods()/ABI() are I/O-free accessors over the loaded ABI (empty/nil
// until UseABI or the first ABI-using call triggers the lazy fetch).
//
// CallAtBlock: the node's Wallet API has no block-anchored constant call
// (see its doc); the method returns a classified error rather than faking
// head-state reads. Historical/TWAP callers must poll Call themselves and
// attach block/time samples on the client side; see docs/examples.md.
package contract
