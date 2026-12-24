package tx

import (
	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// Payload rules for BuildOffline. They mirror the argument checks the Build*
// functions make before reading from the node, applied to the wire message.

// validateOfflinePayload checks the owner of any contract, then the rules of
// the specific type. Types with no Build* function get the owner check only.
func validateOfflinePayload(msg proto.Message) error {
	owned, ok := msg.(interface{ GetOwnerAddress() []byte })
	if !ok {
		return offlineError("contract message has no owner address")
	}
	if _, err := offlineAddress("owner", owned.GetOwnerAddress()); err != nil {
		return err
	}
	switch m := msg.(type) {
	case *core.TransferContract:
		return validateOfflineTransfer(m)
	case *core.TransferAssetContract:
		return validateOfflineAsset(m)
	case *core.TriggerSmartContract:
		return validateOfflineTrigger(m)
	case *core.CreateSmartContract:
		return validateOfflineDeploy(m)
	case *core.VoteWitnessContract:
		return validateOfflineVotes(m)
	case *core.AccountPermissionUpdateContract:
		return validateOfflinePermissions(m)
	default:
		// Only the kinds with a Build* counterpart have argument rules; the
		// rest are refused rather than signed unchecked.
		switch msg.(type) {
		case *core.FreezeBalanceV2Contract, *core.UnfreezeBalanceV2Contract,
			*core.WithdrawExpireUnfreezeContract, *core.CancelAllUnfreezeV2Contract,
			*core.DelegateResourceContract, *core.UnDelegateResourceContract,
			*core.WithdrawBalanceContract:
			return validateOfflineStake(msg)
		case *core.UpdateSettingContract, *core.UpdateEnergyLimitContract, *core.ClearABIContract:
			return validateOfflineManage(msg)
		}
		return offlineError("this contract type is not supported offline")
	}
}

// offlineAddress parses a 21-byte wire address.
func offlineAddress(field string, b []byte) (tron.Address, error) {
	a, err := tron.AddressFromBytes(b)
	if err != nil {
		return tron.Address{}, &tron.Error{Code: tron.CodeAddressInvalid, Op: opBuildOffline, Cause: err,
			Hint: field + " must be a 21-byte 0x41-prefixed address"}
	}
	return a, nil
}

func validateOfflineTransfer(m *core.TransferContract) error {
	if _, err := offlineAddress("to", m.GetToAddress()); err != nil {
		return err
	}
	return validateAmount(opBuildOffline, tron.SUN(m.GetAmount()))
}

func validateOfflineAsset(m *core.TransferAssetContract) error {
	if _, err := offlineAddress("to", m.GetToAddress()); err != nil {
		return err
	}
	if len(m.GetAssetName()) == 0 {
		return offlineError("asset name cannot be empty")
	}
	if string(m.GetToAddress()) == string(m.GetOwnerAddress()) {
		return offlineError("from and to are the same address")
	}
	// Same sign rules as SUN: negative and zero are rejected.
	return validateAmount(opBuildOffline, tron.SUN(m.GetAmount()))
}

func validateOfflineTrigger(m *core.TriggerSmartContract) error {
	if _, err := offlineAddress("contract", m.GetContractAddress()); err != nil {
		return err
	}
	if m.GetCallValue() < 0 {
		return &tron.Error{Code: tron.CodeAmountNegative, Op: opBuildOffline, Hint: "call value cannot be negative"}
	}
	return nil
}

func validateOfflineDeploy(m *core.CreateSmartContract) error {
	c := m.GetNewContract()
	switch {
	case c == nil:
		return offlineError("new contract is missing")
	case string(c.GetOriginAddress()) != string(m.GetOwnerAddress()):
		return offlineError("origin address must equal the owner address")
	case !validContractName(c.GetName()):
		return offlineError("contract name contains non-visible (control) characters")
	case len(c.GetBytecode()) == 0:
		return &tron.Error{Code: tron.CodeContractBadABI, Op: opBuildOffline, Hint: "bytecode cannot be empty"}
	case c.GetCallValue() < 0:
		return &tron.Error{Code: tron.CodeAmountNegative, Op: opBuildOffline, Hint: "call value cannot be negative"}
	case c.GetConsumeUserResourcePercent() < 0 || c.GetConsumeUserResourcePercent() > 100:
		return offlineError("consume user resource percent must be between 0 and 100")
	case c.GetOriginEnergyLimit() < 0:
		return offlineError("origin energy limit cannot be negative")
	}
	return nil
}

func validateOfflineVotes(m *core.VoteWitnessContract) error {
	if len(m.GetVotes()) == 0 {
		return offlineError("a vote transaction must name at least one witness")
	}
	seen := make(map[tron.Address]struct{}, len(m.GetVotes()))
	for _, v := range m.GetVotes() {
		witness, err := offlineAddress("vote witness", v.GetVoteAddress())
		if err != nil {
			return err
		}
		if _, dup := seen[witness]; dup {
			return offlineError("witness " + witness.String() + " appears more than once")
		}
		seen[witness] = struct{}{}
		if v.GetVoteCount() <= 0 {
			return offlineError("vote count must be positive")
		}
	}
	return nil
}

// validateOfflineStake covers Stake 2.0 and delegation; other messages pass.
func validateOfflineStake(msg proto.Message) error {
	switch m := msg.(type) {
	case *core.FreezeBalanceV2Contract:
		return validateOfflineResource(m.GetResource(), m.GetFrozenBalance())
	case *core.UnfreezeBalanceV2Contract:
		return validateOfflineResource(m.GetResource(), m.GetUnfreezeBalance())
	case *core.DelegateResourceContract:
		return validateOfflineDelegate(m)
	case *core.UnDelegateResourceContract:
		if err := validateOfflineReceiver(m.GetOwnerAddress(), m.GetReceiverAddress()); err != nil {
			return err
		}
		return validateOfflineResource(m.GetResource(), m.GetBalance())
	}
	return nil
}

func validateOfflineResource(r core.ResourceCode, amount int64) error {
	if r != core.ResourceCode_BANDWIDTH && r != core.ResourceCode_ENERGY {
		return offlineError("resource must be ENERGY or BANDWIDTH")
	}
	return validateAmount(opBuildOffline, tron.SUN(amount))
}

func validateOfflineReceiver(owner, receiver []byte) error {
	if _, err := offlineAddress("receiver", receiver); err != nil {
		return err
	}
	if string(owner) == string(receiver) {
		return offlineError("receiver must differ from the owner")
	}
	return nil
}

func validateOfflineDelegate(m *core.DelegateResourceContract) error {
	if err := validateOfflineReceiver(m.GetOwnerAddress(), m.GetReceiverAddress()); err != nil {
		return err
	}
	if err := validateOfflineResource(m.GetResource(), m.GetBalance()); err != nil {
		return err
	}
	switch {
	case tron.SUN(m.GetBalance()) < tron.TRX(1):
		return offlineError("a delegation needs at least 1 TRX of stake")
	case m.GetLockPeriod() < 0:
		return offlineError("lock period cannot be negative")
	case !m.GetLock() && m.GetLockPeriod() != 0:
		return offlineError("lock period is only meaningful with lock")
	}
	return nil
}

// validateOfflineManage covers contract management; other messages pass.
func validateOfflineManage(msg proto.Message) error {
	managed, ok := msg.(interface{ GetContractAddress() []byte })
	if !ok {
		return nil
	}
	if _, err := offlineAddress("contract", managed.GetContractAddress()); err != nil {
		return err
	}
	switch m := msg.(type) {
	case *core.UpdateSettingContract:
		if p := m.GetConsumeUserResourcePercent(); p < 0 || p > 100 {
			return offlineError("consume_user_resource_percent must be between 0 and 100")
		}
	case *core.UpdateEnergyLimitContract:
		if m.GetOriginEnergyLimit() < 0 {
			return offlineError("origin_energy_limit cannot be negative")
		}
	}
	return nil
}

func validateOfflinePermissions(m *core.AccountPermissionUpdateContract) error {
	if m.GetOwner() == nil {
		return offlineError("owner permission is required")
	}
	if err := validateOfflinePermission("owner", m.GetOwner(), core.Permission_Owner, 0); err != nil {
		return err
	}
	if w := m.GetWitness(); w != nil {
		if err := validateOfflinePermission("witness", w, core.Permission_Witness, 1); err != nil {
			return err
		}
	}
	if n := len(m.GetActives()); n == 0 || n > 8 {
		return offlineError("actives must hold 1-8 active permissions")
	}
	for i, active := range m.GetActives() {
		field := "actives[" + itoa(int64(i)) + "]"
		if err := validateOfflinePermission(field, active, core.Permission_Active, int32(2+i)); err != nil { //nolint:gosec // i < 8
			return err
		}
		if len(active.GetOperations()) != operationsLen {
			return offlineError(field + " needs a 32-byte operations bitmap")
		}
	}
	return nil
}

// validateOfflinePermission checks the slot type and applies permissionPB's
// rules to the wire form.
func validateOfflinePermission(field string, p *core.Permission, ptype core.Permission_PermissionType, id int32) error {
	if p.GetType() != ptype {
		return offlineError(field + " has the wrong permission type for its slot")
	}
	// The message is signed as given, so reject shapes permissionPB would
	// normalize away.
	switch {
	case p.GetId() != id:
		return offlineError(field + " id must be " + itoa(int64(id)))
	case p.GetParentId() != 0:
		return offlineError(field + " parent id must be 0")
	case ptype != core.Permission_Active && len(p.GetOperations()) != 0:
		return offlineError(field + " cannot carry operations")
	}
	perm := Permission{ID: p.GetId(), Name: p.GetPermissionName(), Threshold: p.GetThreshold()}
	for _, k := range p.GetKeys() {
		a, err := offlineAddress(field+".keys", k.GetAddress())
		if err != nil {
			return err
		}
		perm.Keys = append(perm.Keys, PermissionKey{Address: a, Weight: k.GetWeight()})
	}
	_, err := permissionPB(opBuildOffline, field, perm, ptype, id, ptype == core.Permission_Witness)
	return err
}
