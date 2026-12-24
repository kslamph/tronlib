package tx

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/sha3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

var (
	localOwner = tron.MustAddress("TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t")
	localPeer  = localAddressFill(0x22)
)

func localAddressFill(b byte) tron.Address {
	raw := make([]byte, 21)
	raw[0] = 0x41
	for i := 1; i < len(raw); i++ {
		raw[i] = b
	}
	a, err := tron.AddressFromBytes(raw)
	if err != nil {
		panic(err)
	}
	return a
}

// localBlockID returns a block id for number whose bytes 8..32 are distinct.
func localBlockID(number int64) []byte {
	id := make([]byte, 32)
	binary.BigEndian.PutUint64(id, uint64(number))
	for i := 8; i < len(id); i++ {
		id[i] = byte(i)
	}
	return id
}

func localParams() OfflineParams {
	return OfflineParams{
		RefBlockNumber: 0x0102030405,
		RefBlockID:     localBlockID(0x0102030405),
		TimestampMS:    1_700_000_000_000,
		ExpirationMS:   1_700_000_060_000,
	}
}

func localTransfer() *core.TransferContract {
	return &core.TransferContract{OwnerAddress: localOwner.Bytes(), ToAddress: localPeer.Bytes(), Amount: 1}
}

func sunPtr(s tron.SUN) *tron.SUN { return &s }

func requireCode(t *testing.T, err error, code tron.Code) {
	t.Helper()
	var te *tron.Error
	require.True(t, errors.As(err, &te), "want *tron.Error, got %v", err)
	require.Equal(t, code, te.Code, te.Error())
}

func hasUnknownFields(m protoreflect.Message) bool {
	if len(m.GetUnknown()) > 0 {
		return true
	}
	found := false
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind || fd.IsMap() {
			return true
		}
		if fd.IsList() {
			for i := 0; i < v.List().Len(); i++ {
				found = found || hasUnknownFields(v.List().Get(i).Message())
			}
		} else {
			found = hasUnknownFields(v.Message())
		}
		return !found
	})
	return found
}

func TestLocalBuildVectors(t *testing.T) {
	files, err := filepath.Glob("testdata/vectors/*.json")
	require.NoError(t, err)
	require.NotEmpty(t, files)

	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(filepath.Clean(file))
			require.NoError(t, err)
			var v struct {
				TxID       string `json:"txID"`
				Type       string `json:"type"`
				RawDataHex string `json:"raw_data_hex"`
			}
			require.NoError(t, json.Unmarshal(data, &v))
			want, err := hex.DecodeString(v.RawDataHex)
			require.NoError(t, err)
			sum := sha256.Sum256(want)
			require.Equal(t, v.TxID, hex.EncodeToString(sum[:]), "vector is self-inconsistent")

			raw := new(core.TransactionRaw)
			require.NoError(t, proto.Unmarshal(want, raw))
			require.Len(t, raw.GetContract(), 1)
			c := raw.GetContract()[0]
			require.Equal(t, v.Type, c.GetType().String())
			msg, err := c.GetParameter().UnmarshalNew()
			require.NoError(t, err)

			// Fields the constructor cannot express.
			require.Zero(t, raw.GetRefBlockNum())
			require.Empty(t, raw.GetAuths())
			require.Empty(t, raw.GetData())
			require.Empty(t, raw.GetScripts())
			require.Empty(t, c.GetProvider())
			require.Empty(t, c.GetContractName())
			require.False(t, hasUnknownFields(raw.ProtoReflect()))
			require.False(t, hasUnknownFields(msg.ProtoReflect()))

			require.Len(t, raw.GetRefBlockBytes(), 2)
			require.Len(t, raw.GetRefBlockHash(), 8)
			number := int64(binary.BigEndian.Uint16(raw.GetRefBlockBytes()))
			blockID := localBlockID(number)
			copy(blockID[8:16], raw.GetRefBlockHash())
			p := OfflineParams{
				RefBlockNumber: number,
				RefBlockID:     blockID,
				TimestampMS:    raw.GetTimestamp(),
				ExpirationMS:   raw.GetExpiration(),
				FeeLimit:       sunPtr(tron.SUN(raw.GetFeeLimit())),
				PermissionID:   c.GetPermissionId(),
			}

			built, err := newRawTransaction(p, c.GetType(), msg)
			require.NoError(t, err)
			got, err := proto.MarshalOptions{Deterministic: true}.Marshal(built)
			require.NoError(t, err)
			require.Equal(t, v.RawDataHex, hex.EncodeToString(got))

			signable, err := BuildOffline(msg, p)
			require.NoError(t, err)
			got, err = proto.Marshal(signable.Transaction().GetRawData())
			require.NoError(t, err)
			require.Equal(t, v.RawDataHex, hex.EncodeToString(got))
			require.Equal(t, v.TxID, signable.ID())
			require.Equal(t, v.TxID, hex.EncodeToString(signable.Extension().GetTxid()))

			if create, ok := msg.(*core.CreateSmartContract); ok {
				owner, err := tron.AddressFromBytes(create.GetOwnerAddress())
				require.NoError(t, err)
				addr, err := DeployAddress(sum[:], owner)
				require.NoError(t, err)
				t.Logf("deploy txid=%s owner=%s contract=%s (%s)", v.TxID, owner, addr, addr.Hex())
			}
		})
	}
}

func TestLocalBuildReferenceBlock(t *testing.T) {
	p := localParams()
	raw, err := newRawTransaction(p, core.Transaction_Contract_TransferContract, localTransfer())
	require.NoError(t, err)
	assert.Equal(t, []byte{0x04, 0x05}, raw.GetRefBlockBytes())
	assert.Equal(t, []byte{8, 9, 10, 11, 12, 13, 14, 15}, raw.GetRefBlockHash())
	assert.Equal(t, "type.googleapis.com/protocol.TransferContract", raw.GetContract()[0].GetParameter().GetTypeUrl())
	assert.Zero(t, raw.GetFeeLimit(), "the pure constructor applies no default")

	p.RefBlockID[8] = 0xff
	assert.Equal(t, byte(8), raw.GetRefBlockHash()[0], "the result must not alias the input")
}

func TestLocalBuildOptions(t *testing.T) {
	msg := localTransfer()
	p := localParams()
	p.PermissionID = 2
	got, err := BuildOffline(msg, p)
	require.NoError(t, err)
	assert.EqualValues(t, 2, got.PermissionID())
	assert.Equal(t, KindNative, got.Kind())
	assert.IsType(t, &NativeTx{}, got)

	id := got.ID()
	msg.Amount = 99
	assert.Equal(t, id, got.ID(), "mutating the input after the build must not change the tx")
}

func TestLocalBuildFeeLimit(t *testing.T) {
	owner := localOwner.Bytes()
	for name, tc := range map[string]struct {
		msg  proto.Message
		kind Kind
		def  tron.SUN
	}{
		"transfer": {localTransfer(), KindNative, DefaultFeeLimit},
		"asset":    {&core.TransferAssetContract{OwnerAddress: owner, ToAddress: localPeer.Bytes(), AssetName: []byte("1"), Amount: 1}, KindAssetTransfer, DefaultFeeLimit},
		"trigger":  {&core.TriggerSmartContract{OwnerAddress: owner, ContractAddress: localPeer.Bytes()}, KindContract, DefaultFeeLimit},
		"deploy": {&core.CreateSmartContract{OwnerAddress: owner, NewContract: &core.SmartContract{
			OriginAddress: owner, Bytecode: []byte{1},
		}}, KindDeploy, DefaultFeeLimit},
		"rewards": {&core.WithdrawBalanceContract{OwnerAddress: owner}, KindNative, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := localParams()
			got, err := BuildOffline(tc.msg, p)
			require.NoError(t, err)
			assert.Equal(t, tc.kind, got.Kind())
			assert.Equal(t, tc.def, got.FeeLimit())

			for _, fee := range []tron.SUN{0, 7} {
				p.FeeLimit = sunPtr(fee)
				got, err = BuildOffline(tc.msg, p)
				require.NoError(t, err)
				assert.Equal(t, fee, got.FeeLimit())
			}
		})
	}
}

func TestLocalBuildSignAndPortable(t *testing.T) {
	signer := mustSigner(t, "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318")
	built, err := BuildOffline(localTransfer(), localParams())
	require.NoError(t, err)
	signed, err := Sign(built, signer)
	require.NoError(t, err)
	assert.Equal(t, built.ID(), signed.ID())
	enc, err := Encode(signed)
	require.NoError(t, err)
	decoded, err := Decode(enc)
	require.NoError(t, err)
	signers, err := decoded.Signers()
	require.NoError(t, err)
	assert.Equal(t, []tron.Address{signer.Address()}, signers)
}

func TestLocalBuildHasNoConnection(t *testing.T) {
	built, err := BuildOffline(&core.TriggerSmartContract{OwnerAddress: localOwner.Bytes(), ContractAddress: localPeer.Bytes()}, localParams())
	require.NoError(t, err)
	ct, ok := built.(*ContractTx)
	require.True(t, ok)
	_, err = ct.Simulate(context.Background())
	requireCode(t, err, tron.CodeChainConnection)
}

func TestLocalBuildRejectsParams(t *testing.T) {
	for name, mutate := range map[string]func(*OfflineParams){
		"negative block number":    func(p *OfflineParams) { p.RefBlockNumber = -1 },
		"short block id":           func(p *OfflineParams) { p.RefBlockID = p.RefBlockID[:16] },
		"block id of other number": func(p *OfflineParams) { p.RefBlockNumber++ },
		"zero timestamp":           func(p *OfflineParams) { p.TimestampMS = 0 },
		"expiration not after":     func(p *OfflineParams) { p.ExpirationMS = p.TimestampMS },
		"negative fee limit":       func(p *OfflineParams) { p.FeeLimit = sunPtr(-1) },
		"negative permission id":   func(p *OfflineParams) { p.PermissionID = -1 },
	} {
		t.Run(name, func(t *testing.T) {
			p := localParams()
			mutate(&p)
			_, err := BuildOffline(localTransfer(), p)
			requireCode(t, err, tron.CodeTxInvalidArgument)
		})
	}
}

func TestLocalBuildRejectsContractType(t *testing.T) {
	_, err := newRawTransaction(localParams(), core.Transaction_Contract_TriggerSmartContract, localTransfer())
	requireCode(t, err, tron.CodeTxInvalidArgument)

	_, err = BuildOffline(nil, localParams())
	requireCode(t, err, tron.CodeTxInvalidArgument)
	_, err = BuildOffline((*core.TransferContract)(nil), localParams())
	requireCode(t, err, tron.CodeTxInvalidArgument)
	_, err = BuildOffline(&core.Account{}, localParams())
	requireCode(t, err, tron.CodeTxUnknownContract)
	// A protocol contract type with no Go kind.
	_, err = BuildOffline(&core.WitnessCreateContract{OwnerAddress: localOwner.Bytes()}, localParams())
	requireCode(t, err, tron.CodeTxUnknownContract)
}

func TestLocalBuildRejectsPayload(t *testing.T) {
	o, peer := localOwner.Bytes(), localPeer.Bytes()
	bad := tron.CodeTxInvalidArgument
	deploy := func(mutate func(*core.SmartContract)) proto.Message {
		c := &core.SmartContract{OriginAddress: o, Bytecode: []byte{1}}
		mutate(c)
		return &core.CreateSmartContract{OwnerAddress: o, NewContract: c}
	}
	key := func(weight int64) []*core.Key { return []*core.Key{{Address: o, Weight: weight}} }
	owner := &core.Permission{Threshold: 1, Keys: key(1)}
	active := &core.Permission{Type: core.Permission_Active, Id: 2, Threshold: 1, Keys: key(1), Operations: make([]byte, 32)}

	for name, tc := range map[string]struct {
		msg  proto.Message
		code tron.Code
	}{
		"missing owner":      {&core.WithdrawBalanceContract{}, tron.CodeAddressInvalid},
		"missing owner only": {&core.AccountUpdateContract{}, tron.CodeAddressInvalid},
		"transfer to":        {&core.TransferContract{OwnerAddress: o, Amount: 1}, tron.CodeAddressInvalid},
		"transfer zero":      {&core.TransferContract{OwnerAddress: o, ToAddress: peer}, tron.CodeAmountInvalid},
		"asset empty name":   {&core.TransferAssetContract{OwnerAddress: o, ToAddress: peer, Amount: 1}, bad},
		"asset to self":      {&core.TransferAssetContract{OwnerAddress: o, ToAddress: o, AssetName: []byte("1"), Amount: 1}, bad},
		"trigger contract":   {&core.TriggerSmartContract{OwnerAddress: o}, tron.CodeAddressInvalid},
		"trigger value":      {&core.TriggerSmartContract{OwnerAddress: o, ContractAddress: peer, CallValue: -1}, tron.CodeAmountNegative},
		"deploy no contract": {&core.CreateSmartContract{OwnerAddress: o}, bad},
		"deploy origin":      {deploy(func(c *core.SmartContract) { c.OriginAddress = peer }), bad},
		"deploy name":        {deploy(func(c *core.SmartContract) { c.Name = "a\n" }), bad},
		"deploy bytecode":    {deploy(func(c *core.SmartContract) { c.Bytecode = nil }), tron.CodeContractBadABI},
		"deploy value":       {deploy(func(c *core.SmartContract) { c.CallValue = -1 }), tron.CodeAmountNegative},
		"deploy percent":     {deploy(func(c *core.SmartContract) { c.ConsumeUserResourcePercent = 101 }), bad},
		"deploy limit":       {deploy(func(c *core.SmartContract) { c.OriginEnergyLimit = -1 }), bad},
		"freeze resource":    {&core.FreezeBalanceV2Contract{OwnerAddress: o, FrozenBalance: 1, Resource: core.ResourceCode_TRON_POWER}, bad},
		"unfreeze amount":    {&core.UnfreezeBalanceV2Contract{OwnerAddress: o}, tron.CodeAmountInvalid},
		"delegate self":      {&core.DelegateResourceContract{OwnerAddress: o, ReceiverAddress: o, Balance: 1_000_000}, bad},
		"delegate small":     {&core.DelegateResourceContract{OwnerAddress: o, ReceiverAddress: peer, Balance: 1}, bad},
		"delegate unlocked":  {&core.DelegateResourceContract{OwnerAddress: o, ReceiverAddress: peer, Balance: 1_000_000, LockPeriod: 1}, bad},
		"undelegate self":    {&core.UnDelegateResourceContract{OwnerAddress: o, ReceiverAddress: o, Balance: 1}, bad},
		"vote empty":         {&core.VoteWitnessContract{OwnerAddress: o}, bad},
		"vote duplicate": {&core.VoteWitnessContract{OwnerAddress: o, Votes: []*core.VoteWitnessContract_Vote{
			{VoteAddress: peer, VoteCount: 1}, {VoteAddress: peer, VoteCount: 1},
		}}, bad},
		"vote count":         {&core.VoteWitnessContract{OwnerAddress: o, Votes: []*core.VoteWitnessContract_Vote{{VoteAddress: peer}}}, bad},
		"setting percent":    {&core.UpdateSettingContract{OwnerAddress: o, ContractAddress: peer, ConsumeUserResourcePercent: 101}, bad},
		"energy limit":       {&core.UpdateEnergyLimitContract{OwnerAddress: o, ContractAddress: peer, OriginEnergyLimit: -1}, bad},
		"clear abi contract": {&core.ClearABIContract{OwnerAddress: o}, tron.CodeAddressInvalid},
		"permission no owner": {&core.AccountPermissionUpdateContract{
			OwnerAddress: o, Actives: []*core.Permission{active},
		}, bad},
		"permission no actives": {&core.AccountPermissionUpdateContract{OwnerAddress: o, Owner: owner}, bad},
		"permission active type": {&core.AccountPermissionUpdateContract{
			OwnerAddress: o, Owner: owner, Actives: []*core.Permission{owner},
		}, bad},
		"permission active id": {&core.AccountPermissionUpdateContract{
			OwnerAddress: o, Owner: owner, Actives: []*core.Permission{{Type: core.Permission_Active, Threshold: 1, Keys: key(1), Operations: make([]byte, 32)}},
		}, bad},
		"permission parent id": {&core.AccountPermissionUpdateContract{
			OwnerAddress: o, Owner: &core.Permission{ParentId: 1, Threshold: 1, Keys: key(1)}, Actives: []*core.Permission{active},
		}, bad},
		"permission owner operations": {&core.AccountPermissionUpdateContract{
			OwnerAddress: o, Owner: &core.Permission{Threshold: 1, Keys: key(1), Operations: make([]byte, 32)}, Actives: []*core.Permission{active},
		}, bad},
		"permission threshold": {&core.AccountPermissionUpdateContract{
			OwnerAddress: o, Owner: &core.Permission{Threshold: 2, Keys: key(1)}, Actives: []*core.Permission{active},
		}, bad},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := BuildOffline(tc.msg, localParams())
			requireCode(t, err, tc.code)
		})
	}
}

// The UpdateSettingContract vector 260cc211... targets the contract created by
// the deploy vector cda8755b... from the same owner, which pins the derivation
// to a chain-used address.
func TestDeployAddressMatchesVectors(t *testing.T) {
	txid, err := hex.DecodeString("cda8755bd871b3b4ae0278c5efc30b56d8870be1094c1b9bf86cbf674f05e72b")
	require.NoError(t, err)
	owner, err := tron.AddressFromHex("4175e5ac9eb362ab3ed4c303240641b2e47c6362c1")
	require.NoError(t, err)
	got, err := DeployAddress(txid, owner)
	require.NoError(t, err)
	assert.Equal(t, "416f7c4fd2dfe93bcd16ccc1ec86151639a2eb9789", got.Hex())
}

func TestDeployAddress(t *testing.T) {
	txid := localBlockID(1)
	h := sha3.NewLegacyKeccak256()
	h.Write(txid)
	h.Write(localOwner.Bytes())

	got, err := DeployAddress(txid, localOwner)
	require.NoError(t, err)
	assert.Equal(t, append([]byte{0x41}, h.Sum(nil)[12:]...), got.Bytes())

	_, err = DeployAddress(txid[:31], localOwner)
	requireCode(t, err, tron.CodeTxInvalidArgument)
	_, err = DeployAddress(txid, tron.Address{})
	requireCode(t, err, tron.CodeAddressInvalid)
}
