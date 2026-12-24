package rpc

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// Voting and witness related gRPC calls, including the v4.8.2
// GetPaginatedNowWitnessList addition in both Wallet and WalletSolidity
// variants.

// VoteWitnessAccount2 votes for witnesses (v2 - preferred)
func VoteWitnessAccount2(cp ConnProvider, ctx context.Context, req *core.VoteWitnessContract) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "vote witness account2", func(cl api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return cl.VoteWitnessAccount2(ctx, req)
	})
}

// WithdrawBalance2 withdraws balance (claim rewards) (v2 - preferred)
func WithdrawBalance2(cp ConnProvider, ctx context.Context, req *core.WithdrawBalanceContract) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "withdraw balance2", func(cl api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return cl.WithdrawBalance2(ctx, req)
	})
}

// CreateWitness2 creates a witness (v2 - preferred)
func CreateWitness2(cp ConnProvider, ctx context.Context, req *core.WitnessCreateContract) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "create witness2", func(cl api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return cl.CreateWitness2(ctx, req)
	})
}

// UpdateWitness2 updates witness information (v2 - preferred)
func UpdateWitness2(cp ConnProvider, ctx context.Context, req *core.WitnessUpdateContract) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "update witness2", func(cl api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return cl.UpdateWitness2(ctx, req)
	})
}

// ListWitnesses gets list of witnesses
func ListWitnesses(cp ConnProvider, ctx context.Context, req *api.EmptyMessage) (*api.WitnessList, error) {
	return Call(cp, ctx, "list witnesses", func(cl api.WalletClient, ctx context.Context) (*api.WitnessList, error) {
		return cl.ListWitnesses(ctx, req)
	})
}

// GetRewardInfo gets reward information
func GetRewardInfo(cp ConnProvider, ctx context.Context, req *api.BytesMessage) (*api.NumberMessage, error) {
	return Call(cp, ctx, "get reward info", func(cl api.WalletClient, ctx context.Context) (*api.NumberMessage, error) {
		return cl.GetRewardInfo(ctx, req)
	})
}

// GetBrokerageInfo gets brokerage information
func GetBrokerageInfo(cp ConnProvider, ctx context.Context, req *api.BytesMessage) (*api.NumberMessage, error) {
	return Call(cp, ctx, "get brokerage info", func(cl api.WalletClient, ctx context.Context) (*api.NumberMessage, error) {
		return cl.GetBrokerageInfo(ctx, req)
	})
}

// UpdateBrokerage updates brokerage
func UpdateBrokerage(cp ConnProvider, ctx context.Context, req *core.UpdateBrokerageContract) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "update brokerage", func(cl api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return cl.UpdateBrokerage(ctx, req)
	})
}

// GetPaginatedNowWitnessList gets a page of the current witness list
// (WalletFullNode; new RPC introduced in java-tron v4.8.2, absent from v1).
func GetPaginatedNowWitnessList(cp ConnProvider, ctx context.Context, req *api.PaginatedMessage) (*api.WitnessList, error) {
	return Call(cp, ctx, "get paginated now witness list", func(cl api.WalletClient, ctx context.Context) (*api.WitnessList, error) {
		return cl.GetPaginatedNowWitnessList(ctx, req)
	})
}

// GetPaginatedNowWitnessListSolidity gets a page of the current witness list
// from the solidity node (WalletSolidity variant of the v4.8.2 RPC).
func GetPaginatedNowWitnessListSolidity(cp ConnProvider, ctx context.Context, req *api.PaginatedMessage) (*api.WitnessList, error) {
	return callSolidity(cp, ctx, "get paginated now witness list", func(cl api.WalletSolidityClient, ctx context.Context) (*api.WitnessList, error) {
		return cl.GetPaginatedNowWitnessList(ctx, req)
	})
}

// Witnesses returns one page of the current witness list (the
// GetPaginatedNowWitnessList wrapper, decoded onto the Witness value
// shape: address, vote count, isJobs).
// offset/limit pass through to the node's PaginatedMessage unchanged;
// limit 0 means the node's rpc default, never "all".
func Witnesses(cp ConnProvider, ctx context.Context, offset, limit int64) ([]Witness, error) {
	wl, err := GetPaginatedNowWitnessList(cp, ctx, &api.PaginatedMessage{Offset: offset, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]Witness, 0, len(wl.GetWitnesses()))
	for _, w := range wl.GetWitnesses() {
		addr, err := tron.AddressFromBytes(w.GetAddress())
		if err != nil {
			return nil, &tron.Error{Code: tron.CodeAddressInvalid, Op: "rpc.Witnesses", Cause: err,
				Hint: "the node returned a witness whose address is not a 0x41-prefixed 21-byte value"}
		}
		out = append(out, Witness{Address: addr, VoteCount: w.GetVoteCount(), IsJobs: w.GetIsJobs()})
	}
	return out, nil
}

// Witness is one super-representative candidate as the facade's Witnesses
// page returns it (a decoded view of core.Witness).
type Witness struct {
	// Address is the witness's TRON address.
	Address tron.Address
	// VoteCount is the total votes the witness currently holds.
	VoteCount int64
	// IsJobs reports whether the witness is currently producing blocks.
	IsJobs bool
}

// callSolidity mirrors Call for the WalletSolidity service: identical
// timeout handling and error-code mapping, backed by
// api.NewWalletSolidityClient over the provider's solidity connection (see
// SolidityConnProvider). A gRPC Unimplemented answer is rpc.method_failed with
// Next fix_call: retrying the same endpoint cannot succeed. It lives beside the
// solidity wrappers that use it.
func callSolidity[T any](cp ConnProvider, ctx context.Context, operation string, call func(client api.WalletSolidityClient, ctx context.Context) (T, error)) (T, error) {
	var zero T

	if cp == nil {
		return zero, &tron.Error{Code: tron.CodeChainConnection, Op: operation, Hint: "connection provider is nil; dial a node with rpc.Dial"}
	}

	getConn := cp.GetConnection
	if sp, ok := cp.(SolidityConnProvider); ok {
		getConn = sp.GetSolidityConnection
	}
	conn, err := getConn(ctx)
	if err != nil {
		return zero, classifyConnError(operation, err)
	}
	cl := api.NewWalletSolidityClient(conn)

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cp.GetTimeout())
		defer cancel()
	}

	result, err := call(cl, ctx)
	if err != nil {
		if status.Code(err) == codes.Unimplemented {
			return zero, &tron.Error{Code: tron.CodeRPCMethodFailed, Op: operation, Cause: err,
				Next: tron.ActionFixCall, Hint: noSolidityHint}
		}
		// Same mapping as Call; see callError.
		return zero, callError(ctx, conn, operation, err)
	}
	return result, nil
}

const noSolidityHint = "this endpoint does not serve this WalletSolidity method; set (or check) " +
	"rpc.WithSolidityEndpoint / tronlib.WithSolidityEndpoint to the node's WalletSolidity gRPC port: " +
	"grpc.trongrid.io:50052 (Mainnet), grpc.shasta.trongrid.io:50052, grpc.nile.trongrid.io:50061"
