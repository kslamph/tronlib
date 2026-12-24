package rpc

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

// --- Dial: endpoint validation ---

func TestDialInvalidEndpoint(t *testing.T) {
	bad := []string{
		"",                   // empty
		"127.0.0.1:50051",    // missing scheme
		"http://127.0.0.1:1", // unsupported scheme
		"grpc://",            // missing host:port
		"://invalid",         // unparseable, no scheme
	}
	for _, ep := range bad {
		_, err := Dial(context.Background(), ep)
		if err == nil {
			t.Fatalf("Dial(%q): expected error", ep)
		}
		if !tron.HasCode(err, tron.CodeChainConnection) {
			t.Fatalf("Dial(%q): err = %v, want code chain.connection", ep, err)
		}
		var te *tron.Error
		if !errors.As(err, &te) || te.Hint == "" || !strings.Contains(te.Hint, "grpc://host:port") {
			t.Fatalf("Dial(%q): err = %v, want *tron.Error with remediation Hint mentioning grpc://host:port", ep, err)
		}
		if te.Op != "rpc.Dial" {
			t.Fatalf("Dial(%q): Op = %q, want rpc.Dial", ep, te.Op)
		}
	}
}

func TestDialAcceptsGrpcSchemes(t *testing.T) {
	// grpc.NewClient is lazy: Dial performs no network I/O, so dialing a
	// non-listening port is fine (v1 test approach — grpcs:// is only scheme-
	// validated; a TLS handshake failure surfaces on first call).
	c, err := Dial(context.Background(), "grpcs://localhost:19999")
	if err != nil {
		t.Fatalf("Dial grpcs://localhost:19999: unexpected error: %v", err)
	}
	defer c.Close()
	if c.GetNodeAddress() != "grpcs://localhost:19999" {
		t.Fatalf("unexpected node address: %q", c.GetNodeAddress())
	}

	c2, err := Dial(context.Background(), "grpc://127.0.0.1:50051")
	if err != nil {
		t.Fatalf("Dial grpc://127.0.0.1:50051: unexpected error: %v", err)
	}
	defer c2.Close()
	if c2.GetTimeout() != 30*time.Second {
		t.Fatalf("expected default timeout 30s, got %v", c2.GetTimeout())
	}
}

func TestDialSchemeCaseInsensitive(t *testing.T) {
	c, err := Dial(context.Background(), "GRPC://127.0.0.1:50051")
	if err != nil {
		t.Fatalf("uppercase scheme rejected: %v", err)
	}
	defer c.Close()
}

func TestDialOptions(t *testing.T) {
	c, err := Dial(context.Background(), "grpc://127.0.0.1:50051",
		WithTimeout(5*time.Second))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	defer c.Close()
	if c.GetTimeout() != 5*time.Second {
		t.Fatalf("expected timeout 5s, got %v", c.GetTimeout())
	}
}

func TestDialNilOptionIgnored(t *testing.T) {
	c, err := Dial(context.Background(), "grpc://127.0.0.1:50051", nil)
	if err != nil {
		t.Fatalf("unexpected error for nil option: %v", err)
	}
	defer c.Close()
}

// --- Call lifecycle through the bufconn fake ---

func TestCallHappyPath(t *testing.T) {
	want := &core.Block{BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{Number: 42}}}
	srv := &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, in *api.EmptyMessage) (*core.Block, error) {
			return want, nil
		},
	}
	c := newBufconnClient(t, srv, time.Second)
	defer c.Close()

	validateRan := false
	got, err := Call(c, context.Background(), "rpc.GetNowBlock",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		},
		func(result *core.Block, op string) error {
			validateRan = true
			if op != "rpc.GetNowBlock" {
				t.Errorf("validator op = %q, want rpc.GetNowBlock", op)
			}
			return nil
		})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.GetBlockHeader().GetRawData().GetNumber() != 42 {
		t.Fatalf("got %+v, want the fake's block (number 42)", got)
	}
	if !validateRan {
		t.Fatal("validator never ran")
	}
}

func TestCallAppliesClientTimeoutWhenNoDeadline(t *testing.T) {
	// Fake sleeps longer than the client timeout; the deadline applied by
	// Call must abort the RPC.
	srv := &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, in *api.EmptyMessage) (*core.Block, error) {
			select {
			case <-time.After(200 * time.Millisecond):
				return &core.Block{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	c := newBufconnClient(t, srv, 30*time.Millisecond)
	defer c.Close()

	start := time.Now()
	_, err := Call(c, context.Background(), "rpc.GetNowBlock",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		})
	// Documented port behavior: a deadline hit mid-call surfaces as
	// chain.timeout whose Cause is the gRPC status error (code
	// DeadlineExceeded) — grpc status errors do not unwrap to
	// context.DeadlineExceeded, so HasCode (not errors.Is) is the assertable
	// verb here. (A context that is ALREADY expired before Call reaches
	// GetConnection DOES errors.Is-hold; see TestCallAlreadyExpiredContext.)
	if err == nil {
		t.Fatal("expected timeout error")
	}
	if !tron.HasCode(err, tron.CodeChainTimeout) {
		t.Fatalf("err = %v, want chain.timeout", err)
	}
	var te *tron.Error
	if !errors.As(err, &te) || status.Code(te.Cause) != codes.DeadlineExceeded {
		t.Fatalf("err = %v, want Cause with grpc code DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("call took %v; client timeout was not applied", elapsed)
	}
}

func TestCallHonorsExistingDeadline(t *testing.T) {
	srv := &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, in *api.EmptyMessage) (*core.Block, error) {
			select {
			case <-time.After(time.Second):
				return &core.Block{}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	c := newBufconnClient(t, srv, 10*time.Second)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err := Call(c, ctx, "rpc.GetNowBlock",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		})
	// Documented port behavior (same as TestCallAppliesClientTimeoutWhenNoDeadline):
	// HasCode(chain.timeout); the Cause is the gRPC DeadlineExceeded status.
	if err == nil {
		t.Fatal("expected error")
	}
	if !tron.HasCode(err, tron.CodeChainTimeout) {
		t.Fatalf("err = %v, want chain.timeout", err)
	}
	var te *tron.Error
	if !errors.As(err, &te) || status.Code(te.Cause) != codes.DeadlineExceeded {
		t.Fatalf("err = %v, want Cause with grpc code DeadlineExceeded", err)
	}
}

func TestCallAlreadyExpiredContext(t *testing.T) {
	srv := &testWalletServer{}
	c := newBufconnClient(t, srv, time.Second)
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(2 * time.Millisecond) // ensure expiry

	_, err := Call(c, ctx, "rpc.GetNowBlock",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		})
	// Pre-expired context: GetConnection sees ctx.Done() before any wire
	// traffic, so Cause IS the raw context error and BOTH assertions hold
	// (documented port behavior).
	if !tron.HasCode(err, tron.CodeChainTimeout) {
		t.Fatalf("err = %v, want chain.timeout", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want errors.Is(err, context.DeadlineExceeded)", err)
	}
}

func TestCallClosedClient(t *testing.T) {
	srv := &testWalletServer{}
	c := newBufconnClient(t, srv, time.Second)
	c.Close()

	_, err := Call(c, context.Background(), "rpc.GetNowBlock",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		})
	if !tron.HasCode(err, tron.CodeChainClosed) {
		t.Fatalf("err = %v, want chain.closed", err)
	}
}

func TestCallServerFailureMapsToRPCMethodFailed(t *testing.T) {
	srv := &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, in *api.EmptyMessage) (*core.Block, error) {
			return nil, errors.New("node exploded")
		},
	}
	c := newBufconnClient(t, srv, time.Second)
	defer c.Close()

	_, err := Call[*core.Block](c, context.Background(), "GetNowBlock2",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		})
	var te *tron.Error
	if !errors.As(err, &te) {
		t.Fatalf("err = %v, want *tron.Error", err)
	}
	if te.Code != tron.CodeRPCMethodFailed {
		t.Fatalf("code = %v, want rpc.method_failed", te.Code)
	}
	if te.Op != "GetNowBlock2" {
		t.Fatalf("Op = %q, want the operation name", te.Op)
	}
}

func TestCallValidationFailureWrapped(t *testing.T) {
	srv := &testWalletServer{
		GetNowBlockHandler: func(ctx context.Context, in *api.EmptyMessage) (*core.Block, error) {
			return &core.Block{}, nil
		},
	}
	c := newBufconnClient(t, srv, time.Second)
	defer c.Close()

	// Plain error from the validator → wrapped as *tron.Error preserving Op.
	_, err := Call[*core.Block](c, context.Background(), "GetNowBlock2",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		},
		func(result *core.Block, op string) error { return errors.New("bad block") })
	if !tron.HasCode(err, tron.CodeRPCMethodFailed) {
		t.Fatalf("err = %v, want rpc.method_failed wrap", err)
	}

	// A *tron.Error from the validator passes through unchanged.
	want := &tron.Error{Code: tron.CodeChainUnconfirmed, Op: "validator"}
	_, err = Call[*core.Block](c, context.Background(), "GetNowBlock2",
		func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
			return cl.GetNowBlock(ctx, &api.EmptyMessage{})
		},
		func(result *core.Block, op string) error { return want })
	if err != want {
		t.Fatalf("tron.Error from validator must pass through unchanged, got %v", err)
	}
}

func TestCallConnProviderError(t *testing.T) {
	// A ConnProvider whose GetConnection fails with a plain error → Call wraps
	// as chain.connection preserving the operation in Op.
	cp := &failingProvider{err: errors.New("no conns")}
	_, err := Call(cp, context.Background(), "some-op",
		func(cl api.WalletClient, ctx context.Context) (int, error) { return 0, nil })
	if !tron.HasCode(err, tron.CodeChainConnection) {
		t.Fatalf("err = %v, want chain.connection", err)
	}
	var te *tron.Error
	if !errors.As(err, &te) || te.Op != "some-op" {
		t.Fatalf("err = %v, want Op=some-op", err)
	}
}

type failingProvider struct{ err error }

func (f *failingProvider) GetConnection(context.Context) (*grpc.ClientConn, error) {
	return nil, f.err
}
func (f *failingProvider) GetTimeout() time.Duration { return time.Second }

func TestGetConnectionCancelledContext(t *testing.T) {
	srv := &testWalletServer{}
	c := newBufconnClient(t, srv, time.Second)
	defer c.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.GetConnection(ctx)
	if err == nil {
		t.Fatal("expected error for cancelled context")
	}
	if !tron.HasCode(err, tron.CodeChainTimeout) {
		t.Fatalf("err = %v, want chain.timeout", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want errors.Is(err, context.Canceled)", err)
	}
}

// --- Close ---

func TestCloseIdempotent(t *testing.T) {
	srv := &testWalletServer{}
	c := newBufconnClient(t, srv, time.Second)

	if err := c.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := c.Close(); err != nil { // second Close must be a no-op, not a panic
		t.Fatalf("second Close: %v", err)
	}
	if c.IsConnected() {
		t.Fatal("IsConnected must be false after Close")
	}
	if _, err := c.GetConnection(context.Background()); !tron.HasCode(err, tron.CodeChainClosed) {
		t.Fatalf("GetConnection after Close: err = %v, want chain.closed", err)
	}
}

func TestGetConnectionZeroClient(t *testing.T) {
	c := &Client{timeout: time.Second}
	_, err := c.GetConnection(context.Background())
	if !tron.HasCode(err, tron.CodeChainConnection) {
		t.Fatalf("err = %v, want chain.connection", err)
	}
}

// TestBufconnServesSolidity: the fake registers WalletSolidityServer alongside
// WalletServer; a Solidity client reaches the same canned handlers.
func TestBufconnServesSolidity(t *testing.T) {
	want := &core.TransactionInfo{BlockNumber: 4242}
	srv := &testWalletServer{
		GetTxInfoByIdHandler: func(ctx context.Context, in *api.BytesMessage) (*core.TransactionInfo, error) {
			return want, nil
		},
	}
	c := newBufconnClient(t, srv, time.Second)
	defer c.Close()

	conn, err := c.GetConnection(context.Background())
	if err != nil {
		t.Fatalf("GetConnection: %v", err)
	}
	cl := api.NewWalletSolidityClient(conn)
	got, err := cl.GetTransactionInfoById(context.Background(), &api.BytesMessage{Value: []byte("txid")})
	if err != nil {
		t.Fatalf("solidity GetTransactionInfoById: %v", err)
	}
	if got.GetBlockNumber() != want.GetBlockNumber() {
		t.Fatalf("got block %d, want %d", got.GetBlockNumber(), want.GetBlockNumber())
	}
}
