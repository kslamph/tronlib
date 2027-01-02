package shielded

import (
	"context"
	"fmt"
	"math/big"

	zk "github.com/kslamph/tron-zksnark/shielded"

	"github.com/kslamph/tronlib/v2/contract"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
	"github.com/kslamph/tronlib/v2/tx"
)

// shieldedABI is the view surface this package reads from a shielded TRC-20
// contract. The state-changing functions are not declared: calls arrive
// already built (and proved) from tron-zksnark, and Tx sends their calldata
// unchanged.
const shieldedABI = `[
  {"type":"function","name":"scalingFactor","stateMutability":"view",
   "inputs":[],"outputs":[{"name":"","type":"uint256"}]},
  {"type":"function","name":"leafCount","stateMutability":"view",
   "inputs":[],"outputs":[{"name":"","type":"uint256"}]},
  {"type":"function","name":"getPath","stateMutability":"view",
   "inputs":[{"name":"index","type":"uint256"}],
   "outputs":[{"name":"root","type":"bytes32"},{"name":"siblings","type":"bytes32[32]"}]},
  {"type":"function","name":"nullifiers","stateMutability":"view",
   "inputs":[{"name":"nf","type":"bytes32"}],
   "outputs":[{"name":"","type":"bytes32"}]}
]`

// Handle is a pinned view of one shielded TRC-20 contract: its scaling
// factor is read once at construction and immutable for the Handle's life.
// Construct with New; the zero value is not usable. A Handle holds no key
// and never signs.
type Handle struct {
	cp            rpc.ConnProvider
	instance      *contract.Instance
	contract      tron.Address
	scalingFactor *big.Int
}

// New returns a Handle for the shielded contract at address, reading its
// scalingFactor() with one constant call. The factor must be a single
// positive uint256 word; anything else is contract.bad_metadata. It queries
// the network.
func New(ctx context.Context, cp rpc.ConnProvider, contractAddr tron.Address) (*Handle, error) {
	const op = "shielded.New"
	if cp == nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "cp is nil; pass a connected *rpc.Client"}
	}
	inst, err := contract.NewInstance(cp, contractAddr)
	if err != nil {
		return nil, err
	}
	if err := inst.UseABI(shieldedABI); err != nil {
		return nil, err // unreachable with the compiled-in ABI; kept for exhaustiveness
	}
	raw, err := inst.CallRaw(ctx, "scalingFactor")
	if err != nil {
		return nil, err
	}
	factor, err := word(op, "scalingFactor()", raw)
	if err != nil {
		return nil, err
	}
	if factor.Sign() == 0 {
		return nil, badMetadata(op, "scalingFactor() returned zero; a shielded contract's factor is positive")
	}
	return &Handle{cp: cp, instance: inst, contract: contractAddr, scalingFactor: factor}, nil
}

// Contract returns the shielded contract's address. It performs no I/O.
func (h *Handle) Contract() tron.Address {
	if h == nil {
		return tron.Address{}
	}
	return h.contract
}

// ScalingFactor returns the contract's scaling factor, read once by New. It
// returns a copy, so mutating the result cannot corrupt the Handle. It
// performs no I/O.
func (h *Handle) ScalingFactor() *big.Int {
	if h == nil || h.scalingFactor == nil {
		return nil
	}
	return new(big.Int).Set(h.scalingFactor)
}

// Path returns the Merkle path for the leaf at position, parsed leaf-first:
// the node's getPath answer (root, then siblings root-first) is reversed by
// zk.ParsePath. A malformed answer is chain.unavailable, never a shorter
// path. It queries the network at head state.
//
// Asking for a path tells the node which leaf is about to be spent; see the
// package documentation.
func (h *Handle) Path(ctx context.Context, position uint64) (zk.MerklePath, error) {
	const op = "shielded.Handle.Path"
	if err := h.ready(op); err != nil {
		return zk.MerklePath{}, err
	}
	raw, err := h.instance.CallRaw(ctx, "getPath", contract.BigIntArg(new(big.Int).SetUint64(position)))
	if err != nil {
		return zk.MerklePath{}, err
	}
	path, err := zk.ParsePath(raw)
	if err != nil {
		return zk.MerklePath{}, unavailable(op, fmt.Sprintf("getPath(%d) answer is damaged", position), err)
	}
	return path, nil
}

// IsSpent reports whether nullifier nf has been spent on chain: the
// contract's nullifiers(bytes32) word is non-zero. A node failure is an
// error, never a false that would read as "unspent". It queries the network
// at head state.
func (h *Handle) IsSpent(ctx context.Context, nf zk.Nullifier) (bool, error) {
	const op = "shielded.Handle.IsSpent"
	if err := h.ready(op); err != nil {
		return false, err
	}
	b := nf.Bytes()
	raw, err := h.instance.CallRaw(ctx, "nullifiers", contract.BytesNArg(b[:]))
	if err != nil {
		return false, err
	}
	v, err := word(op, "nullifiers(bytes32)", raw)
	if err != nil {
		return false, err
	}
	return v.Sign() != 0, nil
}

// LeafCount returns the number of leaves in the contract's note tree: the
// next leaf's position. It queries the network at head state.
func (h *Handle) LeafCount(ctx context.Context) (uint64, error) {
	const op = "shielded.Handle.LeafCount"
	if err := h.ready(op); err != nil {
		return 0, err
	}
	raw, err := h.instance.CallRaw(ctx, "leafCount")
	if err != nil {
		return 0, err
	}
	v, err := word(op, "leafCount()", raw)
	if err != nil {
		return 0, err
	}
	if !v.IsUint64() {
		return 0, badMetadata(op, fmt.Sprintf("leafCount() returned %s, which does not fit in 64 bits", v))
	}
	return v.Uint64(), nil
}

// Tx builds the transaction for a call built by tron-zksnark: the call's
// calldata is sent unchanged to this Handle's contract, with call value 0.
// A nil call is tx.invalid_argument; a call built for another contract is
// shielded.contract_mismatch, because its signatures are valid for no other
// contract. It queries the network for the head and reference blocks, like
// every transaction builder.
//
// The result carries the contract builder's default fee limit
// (tx.DefaultFeeLimit, 150 TRX). Shielded calls often need more: estimate
// the transaction and raise it with (*tx.ContractTx).WithFeeLimit before
// signing.
func (h *Handle) Tx(ctx context.Context, owner tron.Address, call *zk.Call) (*tx.ContractTx, error) {
	const op = "shielded.Handle.Tx"
	if err := h.ready(op); err != nil {
		return nil, err
	}
	if call == nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "call is nil; build one with shielded.BuildMint, BuildTransfer or BuildBurn from tron-zksnark"}
	}
	var body [20]byte
	copy(body[:], h.contract.Bytes()[1:])
	if call.Contract() != body {
		return nil, &tron.Error{
			Code: tron.CodeShieldedContractMismatch,
			Op:   op,
			Hint: fmt.Sprintf("the call was built for contract %x, this handle is %s; rebuild it for this contract", call.Contract(), h.contract.String()),
		}
	}
	return tx.BuildTriggerSmartContract(ctx, h.cp, owner, h.contract, call.Data(), 0)
}

// ready rejects a nil or zero Handle with a classified error instead of a
// panic.
func (h *Handle) ready(op string) error {
	if h == nil {
		return &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "handle is nil; construct one with shielded.New"}
	}
	if h.cp == nil || h.instance == nil {
		return &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "handle is not connected; construct one with shielded.New"}
	}
	return nil
}

// word reads one canonical uint256 ABI word. A wrong width means the
// contract did not answer as declared: contract.bad_metadata.
func word(op, what string, raw []byte) (*big.Int, error) {
	if len(raw) != 32 {
		return nil, badMetadata(op, fmt.Sprintf("%s must return exactly one uint256 word, got %d bytes", what, len(raw)))
	}
	return new(big.Int).SetBytes(raw), nil
}

func badMetadata(op, hint string) error {
	return &tron.Error{Code: tron.CodeContractBadMetadata, Op: op, Hint: hint}
}

func unavailable(op, hint string, cause error) error {
	return &tron.Error{Code: tron.CodeChainUnavailable, Op: op, Hint: hint, Cause: cause}
}
