package tx

import (
	"bytes"
	"encoding/binary"

	"github.com/ethereum/go-ethereum/crypto"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// Local (offline) transaction construction: no I/O, no clock, no randomness.
// The caller supplies the reference data the Build* functions read from a node.

const (
	opBuildOffline = "tx.BuildOffline"
	blockIDLen     = 32
	txIDLen        = 32
)

// OfflineParams carries the raw_data fields a node would fill in at build time.
type OfflineParams struct {
	// RefBlockNumber and RefBlockID identify the TAPOS reference block. The id
	// is 32 bytes and starts with the 8-byte big-endian block number.
	RefBlockNumber int64
	RefBlockID     []byte
	// TimestampMS and ExpirationMS are Unix milliseconds. Expiration must be
	// after the timestamp; the chain's own window is not checked here.
	TimestampMS  int64
	ExpirationMS int64
	// FeeLimit, when nil, takes the builders' default for the contract type
	// (DefaultFeeLimit for transfers, asset transfers, calls and deploys, 0
	// otherwise). A non-nil value is used verbatim, including 0.
	FeeLimit *tron.SUN
	// PermissionID selects the signing permission (0 = owner).
	PermissionID int32
}

// BuildOffline builds an unsigned transaction for msg without a node. The
// contract type is taken from the message's type, and the result is the same
// concrete kind the corresponding Build* function returns (*NativeTx,
// *ContractTx, *DeployTx or *AssetTx).
//
// The result carries no connection: Simulate and estimation return
// chain.connection. Nothing is checked against chain state (balances, account
// existence, reference block age).
//
// For a deploy, use DeployAddress with the final transaction id: any With* call
// changes the id and therefore the contract address; signing does not.
func BuildOffline(msg proto.Message, p OfflineParams) (Tx, error) {
	if msg == nil || !msg.ProtoReflect().IsValid() {
		return nil, offlineError("contract message is nil")
	}
	name := string(msg.ProtoReflect().Descriptor().Name())
	if string(msg.ProtoReflect().Descriptor().FullName()) != "protocol."+name {
		return nil, &tron.Error{Code: tron.CodeTxUnknownContract, Op: opBuildOffline,
			Hint: name + " is not a TRON protocol message"}
	}
	number, known := core.Transaction_Contract_ContractType_value[name]
	contractType := core.Transaction_Contract_ContractType(number)
	kind, modelled := kindOfContract(contractType)
	if !known || !modelled {
		return nil, &tron.Error{Code: tron.CodeTxUnknownContract, Op: opBuildOffline,
			Hint: name + " is not a contract type this SDK models"}
	}
	if err := validateOfflinePayload(msg); err != nil {
		return nil, err
	}
	if p.FeeLimit == nil {
		fee := tron.SUN(buildFeeLimit(contractType))
		p.FeeLimit = &fee
	}
	raw, err := newRawTransaction(p, contractType, msg)
	if err != nil {
		return nil, err
	}
	digest, err := rawDigest(raw)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: opBuildOffline, Cause: err,
			Hint: "the transaction could not be marshalled"}
	}
	ext := &api.TransactionExtention{Transaction: &core.Transaction{RawData: raw}, Txid: digest}
	return leafOf(&baseTx{ext: ext, kind: kind}), nil
}

// DeployAddress returns the address of the contract created by the deploy
// transaction txid sent by owner: 0x41 || keccak256(txid || owner)[12:].
func DeployAddress(txid []byte, owner tron.Address) (tron.Address, error) {
	const op = "tx.DeployAddress"
	if len(txid) != txIDLen {
		return tron.Address{}, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: "transaction id must be 32 bytes"}
	}
	if err := validateAddress(op, "owner", owner); err != nil {
		return tron.Address{}, err
	}
	hash := crypto.Keccak256(txid, owner.Bytes())
	return tron.AddressFromBytes(append([]byte{0x41}, hash[12:]...))
}

// newRawTransaction is the pure raw_data constructor for a single contract. It
// writes p.FeeLimit verbatim (nil writes none) and checks only the envelope,
// not the contract payload.
func newRawTransaction(p OfflineParams, contractType core.Transaction_Contract_ContractType, msg proto.Message) (*core.TransactionRaw, error) {
	if err := validateOfflineParams(p); err != nil {
		return nil, err
	}
	if msg == nil || !msg.ProtoReflect().IsValid() ||
		string(msg.ProtoReflect().Descriptor().FullName()) != "protocol."+contractType.String() {
		return nil, offlineError("contract message does not match contract type " + contractType.String())
	}
	param := new(anypb.Any)
	if err := anypb.MarshalFrom(param, msg, proto.MarshalOptions{Deterministic: true}); err != nil {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: opBuildOffline, Cause: err,
			Hint: "the contract message could not be marshalled"}
	}
	var number [8]byte
	binary.BigEndian.PutUint64(number[:], uint64(p.RefBlockNumber)) //nolint:gosec // validated non-negative
	raw := &core.TransactionRaw{
		RefBlockBytes: bytes.Clone(number[6:8]),
		RefBlockHash:  bytes.Clone(p.RefBlockID[8:16]),
		Expiration:    p.ExpirationMS,
		Timestamp:     p.TimestampMS,
		Contract: []*core.Transaction_Contract{{
			Type:         contractType,
			Parameter:    param,
			PermissionId: p.PermissionID,
		}},
	}
	if p.FeeLimit != nil {
		raw.FeeLimit = int64(*p.FeeLimit)
	}
	return raw, nil
}

func validateOfflineParams(p OfflineParams) error {
	switch {
	case p.RefBlockNumber < 0:
		return offlineError("reference block number cannot be negative")
	case len(p.RefBlockID) != blockIDLen:
		return offlineError("reference block id must be 32 bytes")
	case binary.BigEndian.Uint64(p.RefBlockID) != uint64(p.RefBlockNumber): //nolint:gosec // checked non-negative above
		return offlineError("reference block id does not belong to the reference block number")
	case p.TimestampMS <= 0:
		return offlineError("timestamp must be positive Unix milliseconds")
	case p.ExpirationMS <= p.TimestampMS:
		return offlineError("expiration must be after the timestamp")
	case p.FeeLimit != nil && *p.FeeLimit < 0:
		return offlineError("fee limit cannot be negative")
	case p.PermissionID < 0:
		return offlineError("permission id cannot be negative")
	}
	return nil
}

func offlineError(hint string) *tron.Error {
	return &tron.Error{Code: tron.CodeTxInvalidArgument, Op: opBuildOffline, Hint: hint}
}
