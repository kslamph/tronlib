package rpc

import (
	"context"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// Transaction related gRPC calls (1:1 port of lowlevel/transaction.go).

// CreateTransaction2 creates a transfer transaction (v2 - preferred)
func CreateTransaction2(cp ConnProvider, ctx context.Context, req *core.TransferContract) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "create transaction2", func(cl api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return cl.CreateTransaction2(ctx, req)
	})
}

// BroadcastTransaction broadcasts a signed transaction
func BroadcastTransaction(cp ConnProvider, ctx context.Context, req *core.Transaction) (*api.Return, error) {
	ret, _, err := BroadcastTransactionWithInvocation(cp, ctx, req)
	return ret, err
}

// BroadcastTransactionWithInvocation reports whether the WalletClient method
// was called. Invocation does not establish that the request reached the node.
func BroadcastTransactionWithInvocation(cp ConnProvider, ctx context.Context, req *core.Transaction) (*api.Return, bool, error) {
	const op = "broadcast transaction"
	if err := ctx.Err(); err != nil {
		return nil, false, &tron.Error{Code: tron.CodeChainTimeout, Op: op, Cause: err}
	}
	invoked := false
	ret, err := Call(cp, ctx, op, func(client api.WalletClient, ctx context.Context) (*api.Return, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		invoked = true
		return client.BroadcastTransaction(ctx, req)
	})
	return ret, invoked, err
}

// GetTransactionById gets transaction by ID
func GetTransactionById(cp ConnProvider, ctx context.Context, req *api.BytesMessage) (*core.Transaction, error) {
	return Call(cp, ctx, "get transaction by id", func(client api.WalletClient, ctx context.Context) (*core.Transaction, error) {
		return client.GetTransactionById(ctx, req)
	})
}

// GetTransactionInfoById gets transaction info by ID
func GetTransactionInfoById(cp ConnProvider, ctx context.Context, req *api.BytesMessage) (*core.TransactionInfo, error) {
	return Call(cp, ctx, "get transaction info by id", func(client api.WalletClient, ctx context.Context) (*core.TransactionInfo, error) {
		return client.GetTransactionInfoById(ctx, req)
	})
}

// GetTransactionInfoByIdSolidity gets transaction info by ID from the
// solidity node (WalletSolidity variant; the poll answer of tx.WaitForSolid).
func GetTransactionInfoByIdSolidity(cp ConnProvider, ctx context.Context, req *api.BytesMessage) (*core.TransactionInfo, error) {
	return callSolidity(cp, ctx, "get transaction info by id (solidity)", func(client api.WalletSolidityClient, ctx context.Context) (*core.TransactionInfo, error) {
		return client.GetTransactionInfoById(ctx, req)
	})
}

// GetTransactionCountByBlockNum gets transaction count by block number
func GetTransactionCountByBlockNum(cp ConnProvider, ctx context.Context, req *api.NumberMessage) (*api.NumberMessage, error) {
	return Call(cp, ctx, "get transaction count by block num", func(client api.WalletClient, ctx context.Context) (*api.NumberMessage, error) {
		return client.GetTransactionCountByBlockNum(ctx, req)
	})
}

// GetTransactionSignWeight gets transaction signature weight
func GetTransactionSignWeight(cp ConnProvider, ctx context.Context, req *core.Transaction) (*api.TransactionSignWeight, error) {
	return Call(cp, ctx, "get transaction sign weight", func(client api.WalletClient, ctx context.Context) (*api.TransactionSignWeight, error) {
		return client.GetTransactionSignWeight(ctx, req)
	})
}

// GetTransactionApprovedList gets transaction approved list
func GetTransactionApprovedList(cp ConnProvider, ctx context.Context, req *core.Transaction) (*api.TransactionApprovedList, error) {
	return Call(cp, ctx, "get transaction approved list", func(client api.WalletClient, ctx context.Context) (*api.TransactionApprovedList, error) {
		return client.GetTransactionApprovedList(ctx, req)
	})
}

// CreateCommonTransaction creates a common transaction
func CreateCommonTransaction(cp ConnProvider, ctx context.Context, req *core.Transaction) (*api.TransactionExtention, error) {
	return TxCall(cp, ctx, "create common transaction", func(client api.WalletClient, ctx context.Context) (*api.TransactionExtention, error) {
		return client.CreateCommonTransaction(ctx, req)
	})
}

// GetTransactionFromPending gets transaction from pending
func GetTransactionFromPending(cp ConnProvider, ctx context.Context, req *api.BytesMessage) (*core.Transaction, error) {
	return Call(cp, ctx, "get transaction from pending", func(client api.WalletClient, ctx context.Context) (*core.Transaction, error) {
		return client.GetTransactionFromPending(ctx, req)
	})
}

// GetTransactionListFromPending gets transaction list from pending
func GetTransactionListFromPending(cp ConnProvider, ctx context.Context, req *api.EmptyMessage) (*api.TransactionIdList, error) {
	return Call(cp, ctx, "get transaction list from pending", func(client api.WalletClient, ctx context.Context) (*api.TransactionIdList, error) {
		return client.GetTransactionListFromPending(ctx, req)
	})
}

// GetPendingSize gets pending size
func GetPendingSize(cp ConnProvider, ctx context.Context, req *api.EmptyMessage) (*api.NumberMessage, error) {
	return Call(cp, ctx, "get pending size", func(client api.WalletClient, ctx context.Context) (*api.NumberMessage, error) {
		return client.GetPendingSize(ctx, req)
	})
}
