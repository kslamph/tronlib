package tx

// Comparison of locally built transactions with what a node's build RPCs
// return for the same request. It is test-only: production never asks a node
// to build. The live run is opt-in:
//
//	TRONLIB_NILE_COMPARE=1 go test ./tx -run TestNileBuildCompare -v
//
// It only reads and builds; it never signs or broadcasts and needs no key.

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// compareBuildContract reports how a node-built contract list differs from a
// request for one contract of contractType carrying expected. nil means match.
func compareBuildContract(contracts []*core.Transaction_Contract, contractType core.Transaction_Contract_ContractType, expected proto.Message) error {
	if len(contracts) != 1 || contracts[0] == nil || contracts[0].GetType() != contractType {
		return errors.New("does not contain exactly one contract of the requested type")
	}
	contract := contracts[0]
	if contract.GetPermissionId() != 0 || len(contract.GetProvider()) != 0 ||
		len(contract.GetContractName()) != 0 || len(contract.ProtoReflect().GetUnknown()) != 0 {
		return errors.New("contains unexpected contract envelope fields")
	}
	param := contract.GetParameter()
	if param == nil || !strings.Contains(param.GetTypeUrl(), "/") || len(param.ProtoReflect().GetUnknown()) != 0 {
		return errors.New("has a missing or invalid contract parameter")
	}
	actual := expected.ProtoReflect().New().Interface()
	if err := param.UnmarshalTo(actual); err != nil {
		return errors.New("has a contract parameter that cannot be decoded as the requested type")
	}
	if !proto.Equal(actual, expected) {
		return errors.New("has a contract payload that differs from the request")
	}
	return nil
}

func TestCompareBuildContract(t *testing.T) {
	const typ = core.Transaction_Contract_TransferContract
	req := &core.TransferContract{OwnerAddress: testFrom.Bytes(), ToAddress: testTo.Bytes(), Amount: 1}
	good := func() []*core.Transaction_Contract {
		return []*core.Transaction_Contract{contractAny(typ, req)}
	}
	require.NoError(t, compareBuildContract(good(), typ, req))
	for name, change := range map[string]func([]*core.Transaction_Contract) []*core.Transaction_Contract{
		"none": func([]*core.Transaction_Contract) []*core.Transaction_Contract { return nil },
		"two": func(c []*core.Transaction_Contract) []*core.Transaction_Contract {
			return append(c, c[0])
		},
		"wrong type": func(c []*core.Transaction_Contract) []*core.Transaction_Contract {
			c[0].Type = core.Transaction_Contract_TransferAssetContract
			return c
		},
		"envelope": func(c []*core.Transaction_Contract) []*core.Transaction_Contract {
			c[0].PermissionId = 2
			return c
		},
		"no parameter": func(c []*core.Transaction_Contract) []*core.Transaction_Contract {
			c[0].Parameter = nil
			return c
		},
		"payload": func([]*core.Transaction_Contract) []*core.Transaction_Contract {
			changed := proto.CloneOf(req)
			changed.Amount++
			return []*core.Transaction_Contract{contractAny(typ, changed)}
		},
	} {
		assert.Error(t, compareBuildContract(change(good()), typ, req), name)
	}
}

const nileCompareEndpoint = "grpc://grpc.nile.trongrid.io:50051"

// Public Nile addresses from docs/verification.md.
const (
	nileKey1     = "TLibQrqpdqPyg11VBJR97Q4H2714xa9GT1" // token holder, staker
	nileKey2     = "TLibCZ2i2dFp6a9KZeKriSms5peeXSibks" // receiver; deployer of nileDeployed
	nileToken    = "TWRvzd6FQcsyp7hwCtttjZGpU1kfvVEtNK" // self-issued TRC-20
	nileDeployed = "TL8gvgsYyzVDdupcFEUiYmGHdehLySW5P3" // R8 probe contract
)

// rejectionReason spells out an rpc error: tron.Error.Error() omits the hint
// and the cause, which carries the node's message.
func rejectionReason(err error) string {
	reason := err.Error()
	var te *tron.Error
	if errors.As(err, &te) {
		if te.Hint != "" {
			reason += ": " + te.Hint
		}
		if te.Cause != nil {
			reason += ": " + te.Cause.Error()
		}
	}
	return reason
}

func TestRejectionReasonCarriesNodeMessage(t *testing.T) {
	// The default fake has no build RPCs, so serve one rejection directly.
	cp := newRejectingClient(t, "balance is not sufficient")
	_, err := rpc.CreateTransaction2(cp, t.Context(), &core.TransferContract{})
	require.Error(t, err)
	assert.Contains(t, rejectionReason(err), "balance is not sufficient")
}

type rejectingServer struct {
	api.UnimplementedWalletServer
	message string
}

func (s rejectingServer) CreateTransaction2(context.Context, *core.TransferContract) (*api.TransactionExtention, error) {
	return &api.TransactionExtention{Result: &api.Return{Code: api.Return_CONTRACT_VALIDATE_ERROR, Message: []byte(s.message)}}, nil
}

func newRejectingClient(t *testing.T, message string) *rpc.Client {
	t.Helper()
	lis := bufconn.Listen(1024 * 1024)
	srv := grpc.NewServer()
	api.RegisterWalletServer(srv, rejectingServer{message: message})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	c, err := rpc.NewClientWithDialer("passthrough:///bufnet", func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}, rpc.WithTimeout(5*time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// compareWithNode sends the locally built parameter through the node's build
// RPC and logs match, mismatch (failing) or not compared.
func compareWithNode[M proto.Message](t *testing.T, name string, built Tx, buildErr error, req M,
	call func(M) (*api.TransactionExtention, error),
) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		require.NoError(t, buildErr, "local build")
		contract := built.Transaction().GetRawData().GetContract()[0]
		require.NoError(t, contract.GetParameter().UnmarshalTo(req))

		ext, err := call(req)
		if err != nil {
			t.Logf("%s: not compared: %s", name, rejectionReason(err))
			return
		}
		contracts := ext.GetTransaction().GetRawData().GetContract()
		if len(contracts) == 0 {
			t.Logf("%s: not compared: node returned no contract", name)
			return
		}
		err = compareBuildContract(contracts, contract.GetType(), req)
		if contract.GetType() == core.Transaction_Contract_CreateSmartContract {
			got := new(core.CreateSmartContract)
			decodeErr := contracts[0].GetParameter().UnmarshalTo(got)
			t.Logf("%s: proto.Equal = %t", name, decodeErr == nil && proto.Equal(got, any(req).(proto.Message)))
		}
		if err != nil {
			t.Errorf("%s: mismatch: node response %v", name, err)
			return
		}
		t.Logf("%s: match", name)
	})
}

func TestNileBuildCompare(t *testing.T) {
	if os.Getenv("TRONLIB_NILE_COMPARE") != "1" {
		t.Skip("set TRONLIB_NILE_COMPARE=1 to compare against the Nile node")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cp, err := rpc.Dial(ctx, nileCompareEndpoint)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cp.Close() })

	parse := func(s string) tron.Address {
		a, err := tron.ParseAddress(s)
		require.NoError(t, err)
		return a
	}
	owner, other := parse(nileKey1), parse(nileKey2)
	token, deployed := parse(nileToken), parse(nileDeployed)

	// A witness to vote for is read from the node; any candidate will do.
	witness := other
	if list, err := rpc.ListWitnesses(cp, ctx, &api.EmptyMessage{}); err != nil || len(list.GetWitnesses()) == 0 {
		t.Logf("no witness list, voting for %s: %v", other, err)
	} else {
		witness, err = tron.AddressFromBytes(list.GetWitnesses()[0].GetAddress())
		require.NoError(t, err)
	}

	{
		tx, err := BuildTransfer(ctx, cp, owner, other, 1)
		compareWithNode(t, "BuildTransfer", tx, err, &core.TransferContract{},
			func(m *core.TransferContract) (*api.TransactionExtention, error) {
				return rpc.CreateTransaction2(cp, ctx, m)
			})
	}
	{
		totalSupply := []byte{0x18, 0x16, 0x0d, 0xdd}
		tx, err := BuildTriggerSmartContract(ctx, cp, owner, token, totalSupply, 0)
		compareWithNode(t, "BuildTriggerSmartContract", tx, err, &core.TriggerSmartContract{},
			func(m *core.TriggerSmartContract) (*api.TransactionExtention, error) {
				return rpc.TriggerContract(cp, ctx, m)
			})
	}
	for name, abi := range map[string]*core.SmartContract_ABI{"BuildDeploy/nil ABI": nil, "BuildDeploy/empty ABI": {}} {
		// 1-byte STOP runtime (verification.md R8).
		code := []byte{0x60, 0x01, 0x60, 0x0c, 0x60, 0x00, 0x39, 0x60, 0x01, 0x60, 0x00, 0xf3, 0x00}
		tx, err := BuildDeploy(ctx, cp, owner, DeployParams{Name: "tronlib-compare", ABI: abi, Bytecode: code,
			ConsumeUserResourcePercent: 100, OriginEnergyLimit: 10_000_000})
		compareWithNode(t, name, tx, err, &core.CreateSmartContract{},
			func(m *core.CreateSmartContract) (*api.TransactionExtention, error) {
				return rpc.DeployContract(cp, ctx, m)
			})
	}
	{
		// A TRC-10 id; the owner need not hold it, then it is "not compared".
		tx, err := BuildAssetTransfer(ctx, cp, owner, other, "1000001", 1)
		compareWithNode(t, "BuildAssetTransfer", tx, err, &core.TransferAssetContract{},
			func(m *core.TransferAssetContract) (*api.TransactionExtention, error) {
				return rpc.TransferAsset2(cp, ctx, m)
			})
	}
	{
		tx, err := BuildFreezeBalanceV2(ctx, cp, owner, ResourceEnergy, tron.TRX(1))
		compareWithNode(t, "BuildFreezeBalanceV2", tx, err, &core.FreezeBalanceV2Contract{},
			func(m *core.FreezeBalanceV2Contract) (*api.TransactionExtention, error) {
				return rpc.FreezeBalanceV2(cp, ctx, m)
			})
	}
	{
		tx, err := BuildUnfreezeBalanceV2(ctx, cp, owner, ResourceEnergy, tron.TRX(1))
		compareWithNode(t, "BuildUnfreezeBalanceV2", tx, err, &core.UnfreezeBalanceV2Contract{},
			func(m *core.UnfreezeBalanceV2Contract) (*api.TransactionExtention, error) {
				return rpc.UnfreezeBalanceV2(cp, ctx, m)
			})
	}
	{
		tx, err := BuildWithdrawExpireUnfreeze(ctx, cp, owner)
		compareWithNode(t, "BuildWithdrawExpireUnfreeze", tx, err, &core.WithdrawExpireUnfreezeContract{},
			func(m *core.WithdrawExpireUnfreezeContract) (*api.TransactionExtention, error) {
				return rpc.WithdrawExpireUnfreeze(cp, ctx, m)
			})
	}
	{
		tx, err := BuildCancelAllUnfreezeV2(ctx, cp, owner)
		compareWithNode(t, "BuildCancelAllUnfreezeV2", tx, err, &core.CancelAllUnfreezeV2Contract{},
			func(m *core.CancelAllUnfreezeV2Contract) (*api.TransactionExtention, error) {
				return rpc.CancelAllUnfreezeV2(cp, ctx, m)
			})
	}
	{
		tx, err := BuildDelegateResource(ctx, cp, owner, other, ResourceEnergy, tron.TRX(1),
			DelegateOptions{Lock: true, LockBlocks: 100})
		compareWithNode(t, "BuildDelegateResource", tx, err, &core.DelegateResourceContract{},
			func(m *core.DelegateResourceContract) (*api.TransactionExtention, error) {
				return rpc.DelegateResource(cp, ctx, m)
			})
	}
	{
		tx, err := BuildUnDelegateResource(ctx, cp, owner, other, ResourceEnergy, tron.TRX(1))
		compareWithNode(t, "BuildUnDelegateResource", tx, err, &core.UnDelegateResourceContract{},
			func(m *core.UnDelegateResourceContract) (*api.TransactionExtention, error) {
				return rpc.UnDelegateResource(cp, ctx, m)
			})
	}
	{
		tx, err := BuildVoteWitness(ctx, cp, owner, []Vote{{Witness: witness, Count: 1}})
		compareWithNode(t, "BuildVoteWitness", tx, err, &core.VoteWitnessContract{},
			func(m *core.VoteWitnessContract) (*api.TransactionExtention, error) {
				return rpc.VoteWitnessAccount2(cp, ctx, m)
			})
	}
	{
		tx, err := BuildWithdrawRewards(ctx, cp, owner)
		compareWithNode(t, "BuildWithdrawRewards", tx, err, &core.WithdrawBalanceContract{},
			func(m *core.WithdrawBalanceContract) (*api.TransactionExtention, error) {
				return rpc.WithdrawBalance2(cp, ctx, m)
			})
	}
	{
		bitmap, err := OperationsBitmap(TypeTransfer)
		require.NoError(t, err)
		tx, err := BuildAccountPermissionUpdate(ctx, cp, owner, PermissionSet{
			Owner: Permission{Name: "owner", Threshold: 1, Keys: []PermissionKey{{Address: owner, Weight: 1}}},
			Actives: []Permission{{Name: "active", Threshold: 1,
				Keys: []PermissionKey{{Address: owner, Weight: 1}}, Operations: bitmap}},
		})
		compareWithNode(t, "BuildAccountPermissionUpdate", tx, err, &core.AccountPermissionUpdateContract{},
			func(m *core.AccountPermissionUpdateContract) (*api.TransactionExtention, error) {
				return rpc.AccountPermissionUpdate(cp, ctx, m)
			})
	}
	// Management operations are deployer-only: the owner is the deployer.
	{
		tx, err := BuildUpdateSetting(ctx, cp, other, deployed, 42)
		compareWithNode(t, "BuildUpdateSetting", tx, err, &core.UpdateSettingContract{},
			func(m *core.UpdateSettingContract) (*api.TransactionExtention, error) {
				return rpc.UpdateSetting(cp, ctx, m)
			})
	}
	{
		tx, err := BuildUpdateEnergyLimit(ctx, cp, other, deployed, 10_000_000)
		compareWithNode(t, "BuildUpdateEnergyLimit", tx, err, &core.UpdateEnergyLimitContract{},
			func(m *core.UpdateEnergyLimitContract) (*api.TransactionExtention, error) {
				return rpc.UpdateEnergyLimit(cp, ctx, m)
			})
	}
	{
		tx, err := BuildClearABI(ctx, cp, other, deployed)
		compareWithNode(t, "BuildClearABI", tx, err, &core.ClearABIContract{},
			func(m *core.ClearABIContract) (*api.TransactionExtention, error) {
				return rpc.ClearContractABI(cp, ctx, m)
			})
	}
}
