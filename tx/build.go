package tx

import (
	"context"

	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// DefaultFeeLimit is the 150 TRX fee limit applied by BuildTransfer,
// BuildTriggerSmartContract, BuildDeploy, and BuildAssetTransfer. Callers
// can override it before signing.
const DefaultFeeLimit = tron.SUN(150_000_000)

// validateAddress errors on the unset (zero) address via IsZero
// (address.invalid).
func validateAddress(op, field string, a tron.Address) error {
	if a.IsZero() {
		return &tron.Error{
			Code: tron.CodeAddressInvalid,
			Op:   op,
			Hint: field + " is the zero address; pass a parsed tron.Address (tron.ParseAddress)",
		}
	}
	return nil
}

// validateAmount errors on a negative amount (amount.negative) and a zero
// amount (amount.invalid, v1 requires strictly positive). SUN is already
// scaled: construct with tron.TRX(n) or tron.ParseTRX("1.5").
func validateAmount(op string, amt tron.SUN) error {
	if amt < 0 {
		return &tron.Error{
			Code: tron.CodeAmountNegative,
			Op:   op,
			Hint: "amount cannot be negative",
		}
	}
	if amt == 0 {
		return &tron.Error{
			Code: tron.CodeAmountInvalid,
			Op:   op,
			Hint: "amount must be positive; construct with tron.TRX(n) or tron.ParseTRX(\"1.5\")",
		}
	}
	return nil
}

// wrapBuildResult validates the successful RPC response before exposing it
// through the signable transaction type.
func wrapBuildResult[T any](mk func(*baseTx) T, ext *api.TransactionExtention, kind Kind, cp rpc.ConnProvider, op string, contractType core.Transaction_Contract_ContractType, expected proto.Message) (T, error) {
	var zero T
	if err := validateBuildResult(ext, op, contractType, expected); err != nil {
		return zero, err
	}
	ext.Transaction.RawData.FeeLimit = buildFeeLimit(contractType)
	return mk(&baseTx{ext: ext, kind: kind, cp: cp}), nil
}

// BuildTransfer builds a TRX transfer (NativeTx) via the node's
// CreateTransaction2 — the node fills raw_data (TAPOS reference, timestamp,
// expiration); I/O is real.
func BuildTransfer(ctx context.Context, cp rpc.ConnProvider, from, to tron.Address, amt tron.SUN) (*NativeTx, error) {
	const op = "tx.BuildTransfer"
	if err := validateAddress(op, "from", from); err != nil {
		return nil, err
	}
	if err := validateAddress(op, "to", to); err != nil {
		return nil, err
	}
	if err := validateAmount(op, amt); err != nil {
		return nil, err
	}
	req := &core.TransferContract{
		OwnerAddress: from.Bytes(),
		ToAddress:    to.Bytes(),
		Amount:       int64(amt),
	}
	ext, err := rpc.CreateTransaction2(cp, ctx, req)
	if err != nil {
		return nil, err
	}
	return wrapBuildResult(func(b *baseTx) *NativeTx {
		return &NativeTx{baseTx: *b}
	}, ext, KindNative, cp, op, core.Transaction_Contract_TransferContract, req)
}

// BuildTriggerSmartContract builds a TriggerSmartContract transaction
// (ContractTx) via the node's TriggerContract build RPC. data is the ABI
// encoded selector + arguments (a contract-layer concern); callValue
// is the SUN sent with the call and may be zero.
func BuildTriggerSmartContract(ctx context.Context, cp rpc.ConnProvider, owner, contract tron.Address, data []byte, callValue tron.SUN) (*ContractTx, error) {
	const op = "tx.BuildTriggerSmartContract"
	if err := validateAddress(op, "owner", owner); err != nil {
		return nil, err
	}
	if err := validateAddress(op, "contract", contract); err != nil {
		return nil, err
	}
	if callValue < 0 {
		return nil, &tron.Error{Code: tron.CodeAmountNegative, Op: op, Hint: "call value cannot be negative"}
	}
	req := &core.TriggerSmartContract{
		OwnerAddress:    owner.Bytes(),
		ContractAddress: contract.Bytes(),
		Data:            data,
		CallValue:       int64(callValue),
	}
	ext, err := rpc.TriggerContract(cp, ctx, req)
	if err != nil {
		return nil, err
	}
	return wrapBuildResult(func(b *baseTx) *ContractTx {
		return &ContractTx{baseTx: *b}
	}, ext, KindContract, cp, op, core.Transaction_Contract_TriggerSmartContract, req)
}

// BuildDeploy builds a CreateSmartContract transaction (DeployTx) via the
// node's DeployContract build RPC. It validates the DeployParams
// (bytecode non-empty, resource
// percent 0–100, origin energy limit >= 0, call value >= 0, visible-character
// contract name). ABI parsing is a contract-layer concern: p.ABI is the
// already-parsed pb ABI, and p.Bytecode is the final bytecode (constructor
// arguments already appended).
func BuildDeploy(ctx context.Context, cp rpc.ConnProvider, owner tron.Address, p DeployParams) (*DeployTx, error) {
	const op = "tx.BuildDeploy"
	if err := validateAddress(op, "owner", owner); err != nil {
		return nil, err
	}
	if !validContractName(p.Name) {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "contract name contains non-visible (control) characters"}
	}
	if len(p.Bytecode) == 0 {
		return nil, &tron.Error{Code: tron.CodeContractBadABI, Op: op, Hint: "bytecode cannot be empty"}
	}
	if p.CallValue < 0 {
		return nil, &tron.Error{Code: tron.CodeAmountNegative, Op: op, Hint: "call value cannot be negative"}
	}
	if p.ConsumeUserResourcePercent < 0 || p.ConsumeUserResourcePercent > 100 {
		return nil, &tron.Error{
			Code: tron.CodeTxInvalidArgument,
			Op:   op,
			Hint: "consume user resource percent must be between 0 and 100",
		}
	}
	if p.OriginEnergyLimit < 0 {
		return nil, &tron.Error{
			Code: tron.CodeTxInvalidArgument,
			Op:   op,
			Hint: "origin energy limit cannot be negative",
		}
	}
	req := &core.CreateSmartContract{
		OwnerAddress: owner.Bytes(),
		NewContract: &core.SmartContract{
			OriginAddress:              owner.Bytes(),
			Abi:                        p.ABI,
			Bytecode:                   p.Bytecode,
			CallValue:                  int64(p.CallValue),
			ConsumeUserResourcePercent: p.ConsumeUserResourcePercent,
			Name:                       p.Name,
			OriginEnergyLimit:          p.OriginEnergyLimit,
		},
	}
	ext, err := rpc.DeployContract(cp, ctx, req)
	if err != nil {
		return nil, err
	}
	return wrapBuildResult(func(b *baseTx) *DeployTx {
		return &DeployTx{baseTx: *b}
	}, ext, KindDeploy, cp, op, core.Transaction_Contract_CreateSmartContract, req)
}

// BuildAssetTransfer builds a TransferAssetContract transaction (AssetTx)
// via the node's TransferAsset2 build RPC. assetName is the TRC-10 token
// identifier (its id or name form as the node expects it) and must be
// non-empty; qty must be positive; a self-transfer is rejected.
func BuildAssetTransfer(ctx context.Context, cp rpc.ConnProvider, from, to tron.Address, assetName string, qty int64) (*AssetTx, error) {
	const op = "tx.BuildAssetTransfer"
	if err := validateAddress(op, "from", from); err != nil {
		return nil, err
	}
	if err := validateAddress(op, "to", to); err != nil {
		return nil, err
	}
	if assetName == "" {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "asset name cannot be empty"}
	}
	if qty < 0 {
		return nil, &tron.Error{Code: tron.CodeAmountNegative, Op: op, Hint: "quantity cannot be negative"}
	}
	if qty == 0 {
		return nil, &tron.Error{Code: tron.CodeAmountInvalid, Op: op, Hint: "quantity must be positive"}
	}
	if from == to {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "from and to are the same address"}
	}
	req := &core.TransferAssetContract{
		OwnerAddress: from.Bytes(),
		ToAddress:    to.Bytes(),
		AssetName:    []byte(assetName),
		Amount:       qty,
	}
	ext, err := rpc.TransferAsset2(cp, ctx, req)
	if err != nil {
		return nil, err
	}
	return wrapBuildResult(func(b *baseTx) *AssetTx {
		return &AssetTx{baseTx: *b}
	}, ext, KindAssetTransfer, cp, op, core.Transaction_Contract_TransferAssetContract, req)
}
