package tx

import (
	"strings"

	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// validContractName reports whether name is empty or contains only visible
// (non-control) characters — the rule BuildDeploy enforces. Empty names are
// allowed.
func validContractName(name string) bool {
	if name == "" {
		return true
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

// buildFeeLimit returns the applicable local default for a node-built contract.
func buildFeeLimit(contractType core.Transaction_Contract_ContractType) int64 {
	switch contractType {
	case core.Transaction_Contract_TransferContract,
		core.Transaction_Contract_TransferAssetContract,
		core.Transaction_Contract_TriggerSmartContract,
		core.Transaction_Contract_CreateSmartContract:
		return int64(DefaultFeeLimit)
	default:
		return 0
	}
}

func validateBuildResult(ext *api.TransactionExtention, op string, contractType core.Transaction_Contract_ContractType, expected proto.Message) error {
	if err := requireRaw(ext, op); err != nil {
		return err
	}
	tx := ext.GetTransaction()
	if len(tx.GetSignature()) != 0 || len(tx.GetRet()) != 0 || len(tx.ProtoReflect().GetUnknown()) != 0 {
		return buildResponseError(op, "contains signatures, execution results, or unknown transaction fields")
	}
	raw := tx.GetRawData()
	if len(raw.GetAuths()) != 0 || len(raw.GetData()) != 0 || len(raw.GetScripts()) != 0 || len(raw.ProtoReflect().GetUnknown()) != 0 {
		return buildResponseError(op, "contains unexpected raw transaction fields")
	}
	if fee := raw.GetFeeLimit(); fee != 0 && fee != buildFeeLimit(contractType) {
		return buildResponseError(op, "carries an unexpected fee limit")
	}
	return validateBuildContract(raw.GetContract(), op, contractType, expected)
}

func validateBuildContract(contracts []*core.Transaction_Contract, op string, contractType core.Transaction_Contract_ContractType, expected proto.Message) error {
	if len(contracts) != 1 || contracts[0] == nil || contracts[0].GetType() != contractType {
		return buildResponseError(op, "does not contain exactly one contract of the requested type")
	}
	contract := contracts[0]
	if contract.GetPermissionId() != 0 || len(contract.GetProvider()) != 0 ||
		len(contract.GetContractName()) != 0 || len(contract.ProtoReflect().GetUnknown()) != 0 {
		return buildResponseError(op, "contains unexpected contract envelope fields")
	}
	param := contract.GetParameter()
	if param == nil || !strings.Contains(param.GetTypeUrl(), "/") || len(param.ProtoReflect().GetUnknown()) != 0 {
		return buildResponseError(op, "has a missing or invalid contract parameter")
	}
	actual := expected.ProtoReflect().New().Interface()
	if err := param.UnmarshalTo(actual); err != nil {
		return buildResponseError(op, "has a contract parameter that cannot be decoded as the requested type")
	}
	if !proto.Equal(actual, expected) {
		return buildResponseError(op, "has a contract payload that differs from the request")
	}
	return nil
}

func buildResponseError(op, reason string) error {
	return &tron.Error{Code: tron.CodeRPCMethodFailed, Op: op, Hint: "node build response " + reason}
}
