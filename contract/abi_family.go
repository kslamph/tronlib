package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/kslamph/tronlib/v2/pb/core"
)

func codeIdentity(sc *core.SmartContract) (string, error) {
	if sc == nil {
		return "", fmt.Errorf("smart contract is nil")
	}
	if hash := sc.GetCodeHash(); len(hash) != 0 {
		return "codehash:" + hex.EncodeToString(hash), nil
	}
	if bytecode := sc.GetBytecode(); len(bytecode) != 0 {
		sum := sha256.Sum256(bytecode)
		return "bytecode:" + hex.EncodeToString(sum[:]), nil
	}
	return "", fmt.Errorf("the node returned no code hash or bytecode")
}
