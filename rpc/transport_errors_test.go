package rpc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

func TestMapCallErrorTransportStatus(t *testing.T) {
	for _, tc := range []struct {
		status codes.Code
		want   tron.Code
		action tron.Action
	}{
		{codes.Unavailable, tron.CodeChainUnavailable, tron.ActionRetry},
		{codes.Unauthenticated, tron.Code("chain.unauthorized"), tron.ActionFixCall},
		{codes.PermissionDenied, tron.Code("chain.unauthorized"), tron.ActionFixCall},
		{codes.Internal, tron.CodeRPCMethodFailed, tron.ActionRetry},
	} {
		t.Run(tc.status.String(), func(t *testing.T) {
			err := mapCallError("op", status.Error(tc.status, "boom"))
			te := tron.ErrorOf(err)
			require.NotNil(t, te)
			assert.Equal(t, tc.want, te.Code)
			assert.Equal(t, tc.action, te.Action())
			assert.Equal(t, "op", te.Op)
			assert.Equal(t, tc.status, status.Code(err), "gRPC status must stay reachable")
			if tc.want == "chain.unauthorized" {
				assert.Contains(t, te.Hint, "API key")
			}
		})
	}
}

func TestCallUnreachableNodeIsUnavailable(t *testing.T) {
	c, err := NewClientWithDialer("passthrough:///bufnet", func(context.Context, string) (net.Conn, error) {
		return nil, errors.New("refused")
	}, WithTimeout(5*time.Second))
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	_, err = Call(c, t.Context(), "op", func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
		return cl.GetNowBlock(ctx, &api.EmptyMessage{})
	})
	assert.True(t, tron.HasCode(err, tron.CodeChainUnavailable), "Call: %v", err)

	_, err = GetTransactionInfoByIdSolidity(c, t.Context(), &api.BytesMessage{})
	assert.True(t, tron.HasCode(err, tron.CodeChainUnavailable), "callSolidity: %v", err)
}

func TestWithPoolInitExceedsMaxIsArgumentError(t *testing.T) {
	for name, sizes := range map[string][2]int{"explicit": {5, 3}, "above default max": {10, 0}} {
		t.Run(name, func(t *testing.T) {
			_, err := Dial(t.Context(), "grpc://127.0.0.1:1", WithPool(sizes[0], sizes[1]))
			assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "Dial: %v", err)
			_, err = NewClientWithDialer("passthrough:///bufnet", nil, WithPool(5, 3))
			assert.True(t, tron.HasCode(err, tron.CodeTxInvalidArgument), "NewClientWithDialer: %v", err)
		})
	}
}

func TestCloseMarksClosedBeforePoolShutdown(t *testing.T) {
	c, err := Dial(t.Context(), "grpc://127.0.0.1:1")
	require.NoError(t, err)

	// Holding the pool lock stalls pool.close inside Close.
	c.pool.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- c.Close() }()

	deadline := time.Now().Add(2 * time.Second)
	for c.IsConnected() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	assert.False(t, c.IsConnected(), "closed flag must be set before the pool is shut down")
	c.pool.mu.Unlock()

	require.NoError(t, <-done)
	require.NoError(t, c.Close())
}

func TestDialRejectsIgnoredURLParts(t *testing.T) {
	const secret = "hunter2secret"
	for _, endpoint := range []string{
		"grpc://node:50051/path",
		"grpc://node:50051//",
		"grpc://node:50051?token=" + secret,
		"grpc://node:50051#" + secret,
		"grpc://user@node:50051",
		"grpc://user:" + secret + "@node:50051",
		"grpcs://user:" + secret + "@node:50051",
		"grpc://user:12#" + secret + "@node:50051",
		"grpc://user:12/" + secret + "@node:50051",
		"grpc://user:" + secret + "/x@node:50051",
		"grpc://user:%zz" + secret + "@node:50051",
	} {
		t.Run(endpoint, func(t *testing.T) {
			c, err := Dial(t.Context(), endpoint)
			if !assert.Error(t, err) {
				_ = c.Close()
				return
			}
			assert.True(t, tron.HasCode(err, tron.CodeChainConnection), "%v", err)
			for e := err; e != nil; e = errors.Unwrap(e) {
				assert.NotContains(t, e.Error(), secret)
			}
			assert.NotContains(t, tron.ErrorOf(err).Hint, secret)
		})
	}
	for _, endpoint := range []string{"grpc://node:50051", "grpc://node:50051/", "grpcs://[::1]:50051"} {
		c, err := Dial(t.Context(), endpoint)
		if assert.NoError(t, err, endpoint) {
			_ = c.Close()
		}
	}
}
