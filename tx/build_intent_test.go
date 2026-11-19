package tx

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

func TestBuildTransferRejectsUnexpectedResponseFields(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*core.Transaction, *core.TransactionRaw, *core.Transaction_Contract)
	}{
		{"second contract", func(_ *core.Transaction, raw *core.TransactionRaw, c *core.Transaction_Contract) {
			raw.Contract = append(raw.Contract, c)
		}},
		{"missing contract", func(_ *core.Transaction, raw *core.TransactionRaw, _ *core.Transaction_Contract) {
			raw.Contract = nil
		}},
		{"wrong contract enum", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Type = core.Transaction_Contract_TransferAssetContract
		}},
		{"missing Any", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Parameter = nil
		}},
		{"wrong Any type", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Parameter.TypeUrl = "type.googleapis.com/protocol.TransferAssetContract"
		}},
		{"missing Any URL prefix", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Parameter.TypeUrl = "protocol.TransferContract"
		}},
		{"malformed Any value", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Parameter.Value = []byte{0x80}
		}},
		{"unknown payload field", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Parameter.Value = append(c.Parameter.Value, 0x78, 0x01)
		}},
		{"permission ID", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.PermissionId = 2
		}},
		{"provider", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Provider = []byte("provider")
		}},
		{"contract name", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.ContractName = []byte("name")
		}},
		{"signature", func(tx *core.Transaction, _ *core.TransactionRaw, _ *core.Transaction_Contract) {
			tx.Signature = [][]byte{{}}
		}},
		{"execution result", func(tx *core.Transaction, _ *core.TransactionRaw, _ *core.Transaction_Contract) {
			tx.Ret = []*core.Transaction_Result{{}}
		}},
		{"memo", func(_ *core.Transaction, raw *core.TransactionRaw, _ *core.Transaction_Contract) {
			raw.Data = []byte("memo")
		}},
		{"scripts", func(_ *core.Transaction, raw *core.TransactionRaw, _ *core.Transaction_Contract) {
			raw.Scripts = []byte{1}
		}},
		{"authorizations", func(_ *core.Transaction, raw *core.TransactionRaw, _ *core.Transaction_Contract) {
			raw.Auths = []*core.Authority{{}}
		}},
		{"unknown transaction field", func(tx *core.Transaction, _ *core.TransactionRaw, _ *core.Transaction_Contract) {
			tx.ProtoReflect().SetUnknown([]byte{0x78, 0x01})
		}},
		{"unknown contract field", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.ProtoReflect().SetUnknown([]byte{0x78, 0x01})
		}},
		{"unknown Any field", func(_ *core.Transaction, _ *core.TransactionRaw, c *core.Transaction_Contract) {
			c.Parameter.ProtoReflect().SetUnknown([]byte{0x78, 0x01})
		}},
		{"unknown raw field", func(_ *core.Transaction, raw *core.TransactionRaw, _ *core.Transaction_Contract) {
			raw.ProtoReflect().SetUnknown([]byte{0x78, 0x01})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cp := newTxTestClient(t, &fakeWalletServer{
				CreateTx2: func(_ context.Context, req *core.TransferContract) (*api.TransactionExtention, error) {
					ext := nativeOpExt(core.Transaction_Contract_TransferContract, req)
					tx := ext.GetTransaction()
					raw := tx.GetRawData()
					tc.change(tx, raw, raw.GetContract()[0])
					return ext, nil
				},
			})
			tx, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 1)
			assert.Nil(t, tx)
			assert.True(t, tron.HasCode(err, tron.CodeRPCMethodFailed), "error = %v", err)
		})
	}
}

func TestBuildTransferPreservesNodeMetadata(t *testing.T) {
	refBytes := []byte{0x12, 0x34}
	refHash := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	const blockNum, timestamp, expires = 0x1234, 1_700_000_000_000, 1_700_000_060_000
	cp := newTxTestClient(t, &fakeWalletServer{
		CreateTx2: func(_ context.Context, req *core.TransferContract) (*api.TransactionExtention, error) {
			ext := nativeOpExt(core.Transaction_Contract_TransferContract, req)
			raw := ext.GetTransaction().GetRawData()
			raw.RefBlockBytes, raw.RefBlockHash, raw.RefBlockNum = refBytes, refHash, blockNum
			raw.Timestamp, raw.Expiration = timestamp, expires
			// A protobuf Any permits a different type URL prefix for the same message name.
			raw.Contract[0].Parameter.TypeUrl = "example.com/protocol.TransferContract"
			ext.EnergyUsed = 100
			return ext, nil
		},
	})
	tx, err := BuildTransfer(t.Context(), cp, testFrom, testTo, 9)
	require.NoError(t, err)
	raw := tx.Transaction().GetRawData()
	assert.Equal(t, refBytes, raw.GetRefBlockBytes())
	assert.Equal(t, refHash, raw.GetRefBlockHash())
	assert.EqualValues(t, blockNum, raw.GetRefBlockNum())
	assert.EqualValues(t, timestamp, raw.GetTimestamp())
	assert.EqualValues(t, expires, raw.GetExpiration())
	assert.EqualValues(t, 100, tx.Extension().GetEnergyUsed())
	assert.Equal(t, DefaultFeeLimit, tx.FeeLimit())
}

func changedBuildPayload[M proto.Message](typ core.Transaction_Contract_ContractType, change func(M)) func(context.Context, M) (*api.TransactionExtention, error) {
	return func(_ context.Context, req M) (*api.TransactionExtention, error) {
		change(req)
		return nativeOpExt(typ, req), nil
	}
}

func assertChangedBuildRejected(t *testing.T, tx Tx, err error) {
	t.Helper()
	assert.Nil(t, tx)
	assert.True(t, tron.HasCode(err, tron.CodeRPCMethodFailed), "error = %v", err)
}

func TestBuildRejectsChangedPayloads(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fake  *fakeWalletServer
		build func(*testing.T, rpc.ConnProvider) (Tx, error)
	}{
		{"TRX recipient", &fakeWalletServer{
			CreateTx2: changedBuildPayload(core.Transaction_Contract_TransferContract, func(p *core.TransferContract) {
				p.ToAddress = mustAddr(0x33).Bytes()
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildTransfer(t.Context(), cp, testFrom, testTo, 10)
		}},
		{"TRC-10 amount", &fakeWalletServer{
			TransferAssetFn: changedBuildPayload(core.Transaction_Contract_TransferAssetContract, func(p *core.TransferAssetContract) {
				p.Amount++
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildAssetTransfer(t.Context(), cp, testFrom, testTo, "1000001", 10)
		}},
		{"trigger token attachment", &fakeWalletServer{
			Trigger: changedBuildPayload(core.Transaction_Contract_TriggerSmartContract, func(p *core.TriggerSmartContract) {
				p.CallTokenValue, p.TokenId = 1, 1000001
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildTriggerSmartContract(t.Context(), cp, testFrom, testTo, []byte{0x60}, 10)
		}},
		{"deployment bytecode", &fakeWalletServer{
			Deploy: changedBuildPayload(core.Transaction_Contract_CreateSmartContract, func(p *core.CreateSmartContract) {
				p.NewContract.Bytecode = []byte{0xff}
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildDeploy(t.Context(), cp, testFrom, DeployParams{Bytecode: []byte{0x60}})
		}},
		{"delegation lock", &fakeWalletServer{
			DelegateFn: changedBuildPayload(core.Transaction_Contract_DelegateResourceContract, func(p *core.DelegateResourceContract) {
				p.Lock = true
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildDelegateResource(t.Context(), cp, testFrom, testTo, ResourceEnergy, 1_000_000, DelegateOptions{})
		}},
		{"vote count", &fakeWalletServer{
			VoteWitnessFn: changedBuildPayload(core.Transaction_Contract_VoteWitnessContract, func(p *core.VoteWitnessContract) {
				p.Votes[0].VoteCount++
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildVoteWitness(t.Context(), cp, testFrom, []Vote{{Witness: testTo, Count: 10}})
		}},
		{"origin energy limit", &fakeWalletServer{
			UpdateEnergyFn: changedBuildPayload(core.Transaction_Contract_UpdateEnergyLimitContract, func(p *core.UpdateEnergyLimitContract) {
				p.OriginEnergyLimit++
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			return BuildUpdateEnergyLimit(t.Context(), cp, testFrom, testTo, 1_000_000)
		}},
		{"nested account permission", &fakeWalletServer{
			PermissionUpd: changedBuildPayload(core.Transaction_Contract_AccountPermissionUpdateContract, func(p *core.AccountPermissionUpdateContract) {
				p.Actives[0].Keys[0].Weight++
			}),
		}, func(t *testing.T, cp rpc.ConnProvider) (Tx, error) {
			bitmap, err := OperationsBitmap(TypeTransfer)
			require.NoError(t, err)
			return BuildAccountPermissionUpdate(t.Context(), cp, testFrom, twoOfThree(t, bitmap))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := tc.build(t, newTxTestClient(t, tc.fake))
			assertChangedBuildRejected(t, tx, err)
		})
	}
}

func TestBuildNativeOperationRejectsNonzeroFee(t *testing.T) {
	cp := newTxTestClient(t, &fakeWalletServer{
		WithdrawBalFn: func(_ context.Context, req *core.WithdrawBalanceContract) (*api.TransactionExtention, error) {
			ext := nativeOpExt(core.Transaction_Contract_WithdrawBalanceContract, req)
			ext.Transaction.RawData.FeeLimit = int64(DefaultFeeLimit)
			return ext, nil
		},
	})
	tx, err := BuildWithdrawRewards(t.Context(), cp, testFrom)
	assertChangedBuildRejected(t, tx, err)
}
