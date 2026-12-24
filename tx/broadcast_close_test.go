package tx

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

func TestBroadcastInterruptedByCloseIsUnconfirmed(t *testing.T) {
	entered := make(chan struct{})
	f := &fakeWalletServer{
		Broadcast: func(ctx context.Context, _ *core.Transaction) (*api.Return, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	signed, _ := signedNative(t, f)
	cp := newTxTestClient(t, f)

	result := make(chan error, 1)
	go func() {
		_, err := Broadcast(context.Background(), cp, signed)
		result <- err
	}()
	<-entered
	require.NoError(t, cp.Close())

	err := <-result
	te := tron.ErrorOf(err)
	require.NotNil(t, te)
	assert.Equal(t, tron.CodeChainUnconfirmed, te.Code, "%v", err)
	assert.Equal(t, tron.ActionWait, te.Next)
	assert.NotEmpty(t, te.TxID)
}
