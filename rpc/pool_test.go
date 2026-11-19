package rpc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/tron"
)

// checkoutContext signals when checkout evaluates its blocking select.
type checkoutContext struct {
	context.Context
	waiting chan struct{}
}

func (ctx checkoutContext) Done() <-chan struct{} {
	select {
	case ctx.waiting <- struct{}{}:
	default:
	}
	return ctx.Context.Done()
}

type checkoutResult struct {
	conn *grpc.ClientConn
	err  error
}

func startCheckout(ctx context.Context, c *Client) <-chan checkoutResult {
	result := make(chan checkoutResult, 1)
	go func() {
		conn, err := c.GetConnection(ctx)
		result <- checkoutResult{conn: conn, err: err}
	}()
	return result
}

func receive[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatal("timed out waiting for checkout test event")
		var zero T
		return zero
	}
}

func TestPoolSaturation(t *testing.T) {
	c := newBufconnClient(t, &testWalletServer{}, time.Second)
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()

	first, err := c.GetConnection(ctx)
	require.NoError(t, err)
	second, err := c.GetConnection(ctx)
	require.NoError(t, err)
	_, err = api.NewWalletClient(first).GetNowBlock(ctx, &api.EmptyMessage{})
	require.NoError(t, err)

	waiting := make(chan struct{}, 1)
	cancellable, cancel := context.WithCancel(ctx)
	defer cancel()
	canceled := startCheckout(checkoutContext{cancellable, waiting}, c)
	receive(t, ctx, waiting)
	cancel()
	got := receive(t, ctx, canceled)
	assert.Nil(t, got.conn)
	assert.True(t, tron.HasCode(got.err, tron.CodeChainTimeout), "%v", got.err)
	assert.ErrorIs(t, got.err, context.Canceled)

	resumed := startCheckout(checkoutContext{ctx, waiting}, c)
	receive(t, ctx, waiting)
	c.ReturnConnection(first)
	got = receive(t, ctx, resumed)
	require.NoError(t, got.err)
	require.Same(t, first, got.conn)

	// Shutdown wakes blocked checkouts and closes
	// each outstanding lease when the caller gives it back.
	shutdown := startCheckout(checkoutContext{ctx, waiting}, c)
	receive(t, ctx, waiting)
	require.NoError(t, c.Close())
	closed := receive(t, ctx, shutdown)
	assert.Nil(t, closed.conn)
	assert.True(t, tron.HasCode(closed.err, tron.CodeChainClosed), "%v", closed.err)
	c.ReturnConnection(second)
	c.ReturnConnection(got.conn)
	assert.Equal(t, connectivity.Shutdown, second.GetState())
	assert.Equal(t, connectivity.Shutdown, got.conn.GetState())
}

func TestPoolDialReservation(t *testing.T) {
	dialErr := errors.New("factory failure")
	for _, scenario := range []string{"failure", "cancellation", "shutdown"} {
		t.Run(scenario, func(t *testing.T) {
			c := newBufconnClient(t, &testWalletServer{}, time.Second)
			c.pool.max = 1
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			entered := make(chan struct{})
			proceed := make(chan struct{})
			created := make(chan *grpc.ClientConn, 1)
			factory := c.pool.factory
			var calls atomic.Int32
			c.pool.factory = func(callCtx context.Context) (*grpc.ClientConn, error) {
				if calls.Add(1) != 1 {
					return factory(callCtx)
				}
				close(entered)
				select {
				case <-proceed:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				if scenario == "failure" {
					return nil, dialErr
				}
				conn, err := factory(callCtx)
				created <- conn
				return conn, err
			}

			dialCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			first := startCheckout(dialCtx, c)
			receive(t, ctx, entered)
			waiting := make(chan struct{}, 1)
			second := startCheckout(checkoutContext{ctx, waiting}, c)
			receive(t, ctx, waiting)
			switch scenario {
			case "shutdown":
				require.NoError(t, c.Close())
				got := receive(t, ctx, second)
				assert.True(t, tron.HasCode(got.err, tron.CodeChainClosed), "%v", got.err)
			case "cancellation":
				cancel()
			}
			close(proceed)

			got := receive(t, ctx, first)
			assert.Nil(t, got.conn)
			switch scenario {
			case "failure":
				assert.ErrorIs(t, got.err, dialErr)
			case "cancellation":
				assert.ErrorIs(t, got.err, context.Canceled)
			case "shutdown":
				assert.True(t, tron.HasCode(got.err, tron.CodeChainClosed), "%v", got.err)
			}
			if scenario != "failure" {
				conn := receive(t, ctx, created)
				require.NotNil(t, conn)
				assert.Equal(t, connectivity.Shutdown, conn.GetState())
			}
			if scenario != "shutdown" {
				got := receive(t, ctx, second)
				require.NoError(t, got.err)
				require.NotNil(t, got.conn)
				c.ReturnConnection(got.conn)
				require.NoError(t, c.Close())
				assert.Equal(t, connectivity.Shutdown, got.conn.GetState())
			}
		})
	}
}
