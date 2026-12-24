package tx

import (
	"context"
	"math"
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// Estimate is the result of a read-only dry run of a ContractTx against the
// node. It deliberately has NO TxID field: a simulation never becomes a
// transaction, so any id it could carry would be fabricated.
//
// Estimate.Energy is the accurate execution cost — it matches the
// post-broadcast ResourceReceipt.EnergyUsageTotal exactly — and is the
// source CostPreview uses for EnergyNeeded.
type Estimate struct {
	// ConstantResult holds the returned ABI-encoded values of the constant
	// call (one entry per returned value).
	ConstantResult [][]byte
	// Energy is the energy the call is estimated to consume
	// (TransactionExtention.EnergyUsed) — the accurate execution cost, equal
	// to the actual post-broadcast EnergyUsageTotal.
	Energy int64
	// Penalty is the TIP-491 dynamic-model energy surcharge the node already
	// includes in Energy (TransactionExtention.EnergyPenalty, field 8).
	Penalty int64
	// Net is always 0: TriggerConstantContract exposes no bandwidth figure.
	// Receipt.Cost reports actual bandwidth after broadcast.
	Net int64
	// Revert is the node's revert/failure message (ResMessage), when any.
	Revert string
	// Code is the v2 classification of a failed simulation: a node-level
	// rejection, or an execution revert (receipt.reverted, with Revert the
	// node's message). "" means the simulation succeeded, which does NOT mean
	// the eventual broadcast will.
	Code tron.Code
}

// EnergyEstimate is the result of the node's EstimateEnergy RPC: the
// penalty-INCLUSIVE total energy the call is expected to consume. It has
// a single field because that is all the RPC exposes
// (api.EstimateEnergyMessage.EnergyRequired) — a Base/Penalty split here
// would be fabricated; use ContractTx.Simulate (Estimate.Penalty) for the
// split.
//
// EstimateEnergy is the node's CONSERVATIVE fee-limit calculator: it
// returns about 1.5× the actual execution cost, sized so a fee limit set
// from it never runs out of energy. It is the right answer for "what fee
// limit guarantees success", NOT for "what will this cost" — use
// ContractTx.Simulate (Estimate.Energy) for the accurate cost prediction;
// CostPreview does exactly that.
type EnergyEstimate struct {
	// Energy is the total (penalty-inclusive) energy estimate.
	Energy int64
}

// HasResult reports whether the simulated call returned any ABI values. It
// replaces the `len(e.ConstantResult) > 0` idiom and is nil-safe.
func (e *Estimate) HasResult() bool { return e != nil && len(e.ConstantResult) > 0 }

// DeployEstimate is the result of a read-only dry run of a DeployTx
// against the node: the full deployment energy — init execution plus the
// 200-per-byte code deposit — with the TIP-491 factor applied per the
// contract's (nonexistent-yet, hence zero) state. Like Estimate it
// deliberately has NO TxID field.
//
// The estimation path is the node's triggerConstantContract with an empty
// contract address and the init bytecode as data (java-tron Wallet
// synthesizes a CreateSmartContract server-side): the same VM execution
// the broadcast performs, minus persistence. Live-verified: constant 221
// == broadcast receipt 221 on Nile; deposit rate 200/byte verified
// differentially (6200 over 31 bytes).
type DeployEstimate struct {
	// Energy is the full deployment energy the broadcast will consume.
	Energy int64
	// Penalty is the TIP-491 surcharge included in Energy (zero for a
	// contract with no consumption history).
	Penalty int64
	// Revert is the node's revert/failure message, when any.
	Revert string
	// Code is the v2 classification of a node-level rejection; "" means
	// the dry run executed (which does NOT mean the broadcast will — a
	// revert surfaces here, not as an error).
	Code tron.Code
}

// Estimate dry-runs the deployment read-only via the node's deploy
// estimation path and returns the full energy the broadcast will consume.
// It exists ONLY on *DeployTx. The request reuses the built
// transaction's own owner, bytecode and call value, so what is estimated
// is what will be broadcast. A node-level rejection is returned in
// Code/Revert, not as an error; transport failures are *tron.Error.
//
// fee_limit sizing from the estimate follows the documented strategies
// (estimate × SunPerEnergy, plus headroom for the TIP-491 upper bound).
func (t *DeployTx) Estimate(ctx context.Context) (*DeployEstimate, error) {
	const op = "tx.DeployTx.Estimate"
	if t == nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "transaction is nil"}
	}
	if t.cp == nil {
		return nil, noConnection(op)
	}
	raw := t.raw()
	if err := requireOneContract(raw, op); err != nil {
		return nil, err
	}
	if c := raw.GetContract()[0]; c.GetType() != core.Transaction_Contract_CreateSmartContract {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op,
			Hint: "the wrapped contract is not a CreateSmartContract; was the extention replaced via Extension()?"}
	}
	var create core.CreateSmartContract
	if err := proto.Unmarshal(raw.GetContract()[0].GetParameter().GetValue(), &create); err != nil {
		return nil, &tron.Error{
			Code: tron.CodeTxInvalidArgument, Op: op, Cause: err,
			Hint: "the wrapped contract parameter does not decode as CreateSmartContract; was the extention replaced via Extension()?",
		}
	}
	// Empty contract address selects the node's deploy-estimation path:
	// it synthesizes the CreateSmartContract server-side and runs the
	// same VM execution the broadcast would.
	req := &core.TriggerSmartContract{
		OwnerAddress: create.GetOwnerAddress(),
		Data:         create.GetNewContract().GetBytecode(),
		CallValue:    create.GetNewContract().GetCallValue(),
	}
	ext, err := rpc.TriggerConstantContract(t.cp, ctx, req)
	if err != nil {
		return nil, err
	}
	est := &DeployEstimate{
		Energy:  ext.GetEnergyUsed(),
		Penalty: ext.GetEnergyPenalty(),
		Revert:  string(ext.GetResult().GetMessage()),
	}
	ret := ext.GetResult()
	if ret == nil {
		return nil, &tron.Error{Code: tron.CodeContractBadMetadata, Op: op, Hint: "node response carries no result verdict"}
	}
	switch {
	case isSimulatedRevert(ext), !ret.GetResult() && isRevertMessage(est.Revert):
		est.Code = tron.CodeReceiptReverted
	case !ret.GetResult():
		est.Code = mappedReturnCode(ret, op)
	}
	return est, nil
}

// EffectiveFactor derives the TIP-491 surcharge factor the node applied to
// this simulation, from the node's own two numbers:
//
//	FactorDecimal*Energy/(Energy-Penalty) - FactorDecimal
//
// It is the second independent read of the same factor DynamicEnergyOf
// reports (the first). The aggregate derivation floors at or below the
// stored factor — derived > stored is impossible under the per-opcode
// formula, so it contradicts the model rather than approximating it.
// A penalty-free simulation derives exactly 0.
//
// ok is false when the estimate carries no information to derive from:
// a nil estimate, non-positive energy, a negative penalty, or a penalty
// at or above the energy (a degenerate node answer — penalty scales with
// base cost, so it cannot meet or exceed the total).
func (e *Estimate) EffectiveFactor() (factor int64, ok bool) {
	if e == nil || e.Energy <= 0 || e.Penalty < 0 || e.Penalty >= e.Energy {
		return 0, false
	}
	if e.Penalty == 0 {
		return 0, true
	}
	base := e.Energy - e.Penalty
	if e.Energy > math.MaxInt64/FactorDecimal {
		return 0, false
	}
	return FactorDecimal*e.Energy/base - FactorDecimal, true
}

// Simulate dry-runs the contract call read-only via the node's
// TriggerConstantContract (no fee_limit is spent, nothing is broadcast) and
// returns the decoded constant results, the energy/penalty split and any
// revert message. It exists ONLY on *ContractTx —
// calling it on any other kind is a compile error, pinned in
// v2/internal/compilecheck. A node-level rejection or a revert is returned in
// Estimate.Code/Revert, not as an error; transport failures and a reply
// without a Return are *tron.Error.
func (t *ContractTx) Simulate(ctx context.Context) (*Estimate, error) {
	const op = "tx.Simulate"
	req, err := triggerParam(&t.baseTx, op)
	if err != nil {
		return nil, err
	}
	ext, err := rpc.TriggerConstantContract(t.cp, ctx, req)
	if err != nil {
		return nil, err
	}
	ret := ext.GetResult()
	if ret == nil {
		// Without a Return there is no verdict to report in-band.
		return nil, rpc.ValidateTransactionResult(ext, op)
	}
	est := &Estimate{
		ConstantResult: ext.GetConstantResult(),
		Energy:         ext.GetEnergyUsed(),
		Penalty:        ext.GetEnergyPenalty(),
		// TransactionExtention carries no message of its own; the node's
		// revert/diagnostic text rides on the embedded Result (Return.Message).
		Revert: string(ret.GetMessage()),
	}
	// A revert is classified receipt-style, the same way a real broadcast
	// receipt would carry it. Live nodes report one with a SUCCESS Return, so
	// it is checked independently of ret.Result. Any other rejection maps
	// through rpc's table.
	switch {
	case isSimulatedRevert(ext), !ret.GetResult() && isRevertMessage(est.Revert):
		est.Code = tron.CodeReceiptReverted
	case !ret.GetResult():
		est.Code = mappedReturnCode(ret, op)
	}
	return est, nil
}

// isSimulatedRevert reports whether a constant call reverted whatever its
// Return says: by VM status, or by the node's exact revert message. A
// successful Return may carry other text, so this is narrower than
// isRevertMessage.
func isSimulatedRevert(ext *api.TransactionExtention) bool {
	for _, r := range ext.GetTransaction().GetRet() {
		if r.GetContractRet() == core.Transaction_Result_REVERT {
			return true
		}
	}
	return strings.Contains(strings.ToLower(string(ext.GetResult().GetMessage())), "revert opcode executed")
}

// EstimateEnergy asks the node's EstimateEnergy RPC for the penalty-inclusive
// total energy of the call. Like Simulate it exists ONLY on
// *ContractTx. A node-level rejection surfaces as a *tron.Error (the RPC's
// Return mapped through the v2 table), unlike Simulate's in-band Code.
//
// The result is a CONSERVATIVE upper bound (~1.5× the actual execution
// cost) for fee-limit setting, NOT the accurate cost. Use it when you need
// a fee limit that guarantees the call completes without OUT_OF_ENERGY;
// for an accurate cost prediction use Simulate (Estimate.Energy), which is
// what CostPreview does.
func (t *ContractTx) EstimateEnergy(ctx context.Context) (*EnergyEstimate, error) {
	const op = "tx.EstimateEnergy"
	req, err := triggerParam(&t.baseTx, op)
	if err != nil {
		return nil, err
	}
	msg, err := rpc.EstimateEnergy(t.cp, ctx, req)
	if err != nil {
		return nil, err
	}
	if ret := msg.GetResult(); !ret.GetResult() {
		return nil, &tron.Error{Code: mappedReturnCode(ret, op), Op: op, Hint: "the node rejected the EstimateEnergy request"}
	}
	return &EnergyEstimate{Energy: msg.GetEnergyRequired()}, nil
}

// triggerParam decodes the wrapped contract message of a ContractTx as the
// TriggerSmartContract request shape Simulate and EstimateEnergy re-submit.
// The contract TYPE is checked before the decode: TransferContract
// {1 owner, 2 to, 3 amount} is wire-compatible with TriggerSmartContract
// {1 owner, 2 contract_address, 3 call_value}, so an unchecked decode turns a
// transfer swapped in via Extension() into a plausible-looking constant call
// against the recipient — silently describing a different operation.
func triggerParam(b *baseTx, op string) (*core.TriggerSmartContract, error) {
	if b.cp == nil {
		return nil, noConnection(op)
	}
	raw := b.raw()
	if raw == nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "transaction has no raw data; build it with the tx.Build* functions"}
	}
	if err := requireOneContract(raw, op); err != nil {
		return nil, err
	}
	if c := raw.GetContract()[0]; c.GetType() != core.Transaction_Contract_TriggerSmartContract {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op,
			Hint: "the wrapped contract is not a TriggerSmartContract; was the extention replaced via Extension()?"}
	}
	req := new(core.TriggerSmartContract)
	if err := proto.Unmarshal(raw.GetContract()[0].GetParameter().GetValue(), req); err != nil {
		return nil, &tron.Error{
			Code:  tron.CodeTxInvalidArgument,
			Op:    op,
			Cause: err,
			Hint:  "the wrapped contract parameter does not decode as TriggerSmartContract; was the extention replaced via Extension()?",
		}
	}
	return req, nil
}
