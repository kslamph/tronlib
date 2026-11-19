package contract

import (
	"strings"

	eABI "github.com/ethereum/go-ethereum/accounts/abi"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// A node may report a revert as a VM status or as a message even when its
// outer Return says success. ConstantResult bytes can also be valid output,
// so only the node's execution status and message establish a revert.
func isVMRevert(ext *api.TransactionExtention) bool {
	for _, ret := range ext.GetTransaction().GetRet() {
		if ret.GetContractRet() == core.Transaction_Result_REVERT {
			return true
		}
	}
	return strings.Contains(strings.ToLower(string(ext.GetResult().GetMessage())), "revert opcode executed")
}

func revertError(op string, data []byte) error {
	hint := "the contract reverted the call"
	if reason, err := eABI.UnpackRevert(data); err == nil && reason != "" {
		hint += ": " + reason
	}
	return &tron.Error{Code: tron.CodeContractReverted, Op: op, Hint: hint}
}
