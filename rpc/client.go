package rpc

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/tron"
)

// ConnProvider abstracts how to obtain and release gRPC connections.
// *Client implements it; the free-function wrappers in this package (and the
// tests that exercise them) accept any ConnProvider, which is the seam that
// keeps the ~1:1 gRPC wrappers testable against a bufconn-backed fake.
type ConnProvider interface {
	GetConnection(ctx context.Context) (*grpc.ClientConn, error)
	ReturnConnection(conn *grpc.ClientConn)
	GetTimeout() time.Duration
}

// ValidationFunc allows optional validation of RPC results.
type ValidationFunc[T any] func(result T, operation string) error

// classifyConnError maps a raw transport error onto the v2 code vocabulary.
// An error that is already a *tron.Error (e.g. chain.closed from GetConnection)
// passes through unchanged; context cancellation/deadline expiry becomes
// chain.timeout with the context error preserved as Cause (so
// errors.Is(err, context.DeadlineExceeded) still holds); everything else is a
// connection failure.
func classifyConnError(op string, err error) error {
	var te *tron.Error
	if errors.As(err, &te) {
		return te
	}
	if errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) ||
		status.Code(err) == codes.DeadlineExceeded ||
		status.Code(err) == codes.Canceled {
		return &tron.Error{Code: tron.CodeChainTimeout, Op: op, Cause: err}
	}
	return &tron.Error{Code: tron.CodeChainConnection, Op: op, Cause: err}
}

// mapCallError applies the same error-code mapping as Call: an existing
// *tron.Error passes through, a mid-call deadline/cancel is chain.timeout,
// gRPC Unavailable is chain.unavailable, gRPC Unauthenticated and
// PermissionDenied are chain.unauthorized, and every other node/RPC failure is
// rpc.method_failed, with the operation string in Op (the v2 boundary every free-function wrapper inherits).
// Call's mid-call path and callSolidity share this one implementation.
func mapCallError(operation string, err error) error {
	var te *tron.Error
	switch {
	case errors.As(err, &te):
		return err
	case errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, context.Canceled),
		status.Code(err) == codes.DeadlineExceeded,
		status.Code(err) == codes.Canceled:
		return &tron.Error{Code: tron.CodeChainTimeout, Op: operation, Cause: err}
	case status.Code(err) == codes.Unavailable:
		return &tron.Error{Code: tron.CodeChainUnavailable, Op: operation, Cause: err}
	case status.Code(err) == codes.Unauthenticated,
		status.Code(err) == codes.PermissionDenied:
		return &tron.Error{
			Code:  tron.CodeChainUnauthorized,
			Op:    operation,
			Cause: err,
			Hint: "check the API key: if the endpoint requires one, send it as outgoing gRPC metadata on the context, " +
				`e.g. metadata.AppendToOutgoingContext(ctx, "TRON-PRO-API-KEY", key)`,
		}
	default:
		return &tron.Error{Code: tron.CodeRPCMethodFailed, Op: operation, Cause: err}
	}
}

// Call wraps the lifecycle for a WalletClient RPC: acquire a connection from
// the provider, apply the provider's timeout when the context has no deadline,
// invoke the call, and run the optional validator. See the package comment for
// the error-code mapping.
func Call[T any](cp ConnProvider, ctx context.Context, operation string, call func(client api.WalletClient, ctx context.Context) (T, error), validateFunc ...ValidationFunc[T]) (T, error) {
	var zero T
	if cp == nil {
		return zero, &tron.Error{Code: tron.CodeChainConnection, Op: operation, Hint: "connection provider is nil; dial a node with rpc.Dial"}
	}

	conn, err := cp.GetConnection(ctx)
	if err != nil {
		return zero, classifyConnError(operation, err)
	}
	defer func() {
		if conn != nil {
			cp.ReturnConnection(conn)
		}
	}()

	cl := api.NewWalletClient(conn)

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cp.GetTimeout())
		defer cancel()
	}

	result, err := call(cl, ctx)
	if err != nil {
		// Shared mapping with callSolidity; see mapCallError.
		return zero, mapCallError(operation, err)
	}
	if len(validateFunc) > 0 && validateFunc[0] != nil {
		if err := validateFunc[0](result, operation); err != nil {
			var te *tron.Error
			if errors.As(err, &te) {
				return zero, err
			}
			return zero, &tron.Error{Code: tron.CodeRPCMethodFailed, Op: operation, Cause: err}
		}
	}
	return result, nil
}

// --- Dial options ---

// DialOption configures a Client at Dial time.
type DialOption func(*clientOptions)

type clientOptions struct {
	timeout         time.Duration
	initConnections int
	maxConnections  int
}

// WithTimeout sets the default timeout for client operations when the context
// has no deadline. The default is 30 seconds.
func WithTimeout(d time.Duration) DialOption {
	return func(co *clientOptions) { co.timeout = d }
}

// WithPool configures the initial and maximum connections for the pool:
//   - initConnections: initial size setting validated against the maximum (default: 1).
//     It does not pre-warm the pool: connections are created on demand.
//   - maxConnections: total limit across idle, checked-out, and in-progress connections (default: 5)
//
// Sizes <= 0 fall back to the defaults. An initial size above the maximum makes
// Dial fail with tx.invalid_argument.
func WithPool(initConnections, maxConnections int) DialOption {
	return func(co *clientOptions) {
		co.initConnections = initConnections
		co.maxConnections = maxConnections
	}
}

// Client manages the connection pool to a single TRON node.
//
// Use Dial to create one, and always call Close when finished. Close is
// idempotent; after Close, GetConnection fails with chain.closed.
type Client struct {
	pool        *connPool
	timeout     time.Duration
	nodeAddress string
	closed      int32
}

// parseEndpoint splits a grpc://host:port or grpcs://host:port endpoint into
// its host:port and lower-cased scheme.
func parseEndpoint(endpoint string) (hostPort, scheme string, err error) {
	bad := func(hint string) (string, string, error) {
		return "", "", &tron.Error{Code: tron.CodeChainConnection, Op: "rpc.Dial", Hint: hint}
	}
	const hint = "endpoint must be grpc://host:port or grpcs://host:port"

	parsed, perr := url.Parse(endpoint)
	if perr != nil {
		return bad(hint)
	}
	scheme = strings.ToLower(parsed.Scheme)
	if (scheme != "grpc" && scheme != "grpcs") || parsed.Host == "" {
		return bad(hint)
	}
	// Reject parts the dialer would silently drop. The Hint is static so that
	// credentials in the endpoint are never echoed.
	if parsed.User != nil || (parsed.Path != "" && parsed.Path != "/") ||
		parsed.RawQuery != "" || parsed.Fragment != "" {
		return bad(hint + ", without userinfo, path, query or fragment")
	}
	return parsed.Host, scheme, nil
}

// Dial creates a new Client to a TRON node at endpoint, which must be
// grpc://host:port (plaintext) or grpcs://host:port (TLS). Anything else,
// including a path other than "/", a query, a fragment or userinfo, fails with
// chain.connection and a remediation Hint.
//
// Dial is lazy: it builds the connection factory without
// network I/O, so reachability is proven by the first call, not by Dial.
// Options: WithTimeout (default 30s), WithPool (default 1..5; sizes <= 0
// fall back to the defaults).
func Dial(ctx context.Context, endpoint string, opts ...DialOption) (*Client, error) {
	hostPort, scheme, err := parseEndpoint(endpoint)
	if err != nil {
		return nil, err
	}

	// Apply options with defaults (sizes <= 0 fall back).
	co := &clientOptions{
		timeout:         30 * time.Second,
		initConnections: 1,
		maxConnections:  5,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(co)
		}
	}
	if co.maxConnections <= 0 {
		co.maxConnections = 5
	}
	if co.initConnections <= 0 {
		co.initConnections = 1
	}

	factory := func(ctx context.Context) (*grpc.ClientConn, error) {
		// Dial using credentials based on scheme
		if scheme == "grpcs" {
			return grpc.NewClient(hostPort, grpc.WithTransportCredentials(credentials.NewClientTLSFromCert(nil, "")))
		}
		return grpc.NewClient(hostPort, grpc.WithTransportCredentials(insecure.NewCredentials()))
	}

	pool, err := newConnPool(factory, co.initConnections, co.maxConnections)
	if err != nil {
		return nil, poolConfigError("rpc.Dial", err)
	}

	// A caller that hands Dial an already-expired context almost certainly
	// made a mistake upstream; fail fast instead of returning a doomed client.
	select {
	case <-ctx.Done():
		return nil, &tron.Error{Code: tron.CodeChainTimeout, Op: "rpc.Dial", Cause: ctx.Err()}
	default:
	}

	return &Client{
		pool:        pool,
		timeout:     co.timeout,
		nodeAddress: endpoint,
	}, nil
}

// GetConnection safely gets a connection from the pool. Use ReturnConnection
// to give it back — or Call, which does both. At capacity it waits for a
// connection, context cancellation, or pool shutdown.
func (c *Client) GetConnection(ctx context.Context) (*grpc.ClientConn, error) {
	if c == nil {
		return nil, &tron.Error{
			Code: tron.CodeChainConnection,
			Op:   "rpc.GetConnection",
			Hint: "client is nil; create one with rpc.Dial",
		}
	}
	if atomic.LoadInt32(&c.closed) == 1 {
		return nil, &tron.Error{
			Code: tron.CodeChainClosed,
			Op:   "rpc.GetConnection",
			Hint: "client is closed; create a new one with rpc.Dial",
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, &tron.Error{Code: tron.CodeChainTimeout, Op: "rpc.GetConnection", Cause: err}
	}

	// Apply client timeout if context doesn't have a deadline.
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}

	if c.pool == nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: "rpc.GetConnection", Cause: errors.New("connection pool not initialized")}
	}

	conn, err := c.pool.get(ctx)
	if err != nil {
		if errors.Is(err, errPoolClosed) {
			return nil, &tron.Error{
				Code: tron.CodeChainClosed,
				Op:   "rpc.GetConnection",
				Hint: "client is closed; create a new one with rpc.Dial",
			}
		}
		return nil, classifyConnError("rpc.GetConnection", err)
	}
	return conn, nil
}

// ReturnConnection returns a connection checked out from this client.
// After shutdown it closes the connection. Passing nil is safe.
func (c *Client) ReturnConnection(conn *grpc.ClientConn) {
	if c != nil && c.pool != nil {
		c.pool.put(conn)
	}
}

// Close closes the client and all pooled connections. Idempotent.
func (c *Client) Close() error {
	// Mark closed first, so IsConnected never reports a shut-down pool as open.
	atomic.StoreInt32(&c.closed, 1)
	if c.pool != nil {
		c.pool.close()
	}
	return nil
}

// GetTimeout returns the client's configured timeout, applied to operations
// whose context has no deadline.
func (c *Client) GetTimeout() time.Duration {
	if c == nil {
		return 30 * time.Second
	}
	return c.timeout
}

// GetNodeAddress returns the configured endpoint (scheme://host:port).
func (c *Client) GetNodeAddress() string {
	return c.nodeAddress
}

// IsConnected reports whether the client is still open.
func (c *Client) IsConnected() bool {
	return atomic.LoadInt32(&c.closed) == 0
}

// errPoolClosed is mapped to chain.closed by GetConnection.
var errPoolClosed = errors.New("connection pool closed")

// connPool bounds the sum of idle connections, leases and factory reservations.
type connPool struct {
	mu      sync.Mutex
	closed  bool
	changed chan struct{}
	idle    []*grpc.ClientConn
	leased  map[*grpc.ClientConn]struct{}
	dialing int

	max     int
	factory func(ctx context.Context) (*grpc.ClientConn, error)
}

// poolConfigError reports pool sizes that newConnPool refused: a bad argument,
// which no retry or endpoint switch can fix.
func poolConfigError(op string, err error) error {
	return &tron.Error{
		Code:  tron.CodeTxInvalidArgument,
		Op:    op,
		Cause: err,
		Hint:  "WithPool: initConnections must not exceed maxConnections (sizes <= 0 take the defaults)",
	}
}

func newConnPool(factory func(ctx context.Context) (*grpc.ClientConn, error), initialSize, capacity int) (*connPool, error) {
	if initialSize < 0 || capacity <= 0 || initialSize > capacity {
		return nil, errors.New("invalid pool configuration")
	}

	// Connections are created on demand.
	return &connPool{
		changed: make(chan struct{}),
		leased:  make(map[*grpc.ClientConn]struct{}),
		max:     capacity,
		factory: factory,
	}, nil
}

func (p *connPool) capacity() int {
	return p.max
}

// notify wakes waiters to recheck pool state. Call with mu held.
func (p *connPool) notify() {
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *connPool) get(ctx context.Context) (*grpc.ClientConn, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, errPoolClosed
		}
		if err := ctx.Err(); err != nil {
			p.mu.Unlock()
			return nil, err
		}
		if n := len(p.idle); n > 0 {
			conn := p.idle[n-1]
			p.idle[n-1] = nil
			p.idle = p.idle[:n-1]
			if conn.GetState() == connectivity.Ready {
				p.leased[conn] = struct{}{}
				p.mu.Unlock()
				return conn, nil
			}
			// Keep the old connection's slot reserved through replacement.
			p.dialing++
			p.mu.Unlock()
			_ = conn.Close()
			return p.dial(ctx)
		}
		if len(p.leased)+p.dialing < p.max {
			p.dialing++
			p.mu.Unlock()
			return p.dial(ctx)
		}
		changed := p.changed
		p.mu.Unlock()

		select {
		case <-changed:
		case <-ctx.Done():
		}
	}
}

func (p *connPool) dial(ctx context.Context) (*grpc.ClientConn, error) {
	conn, err := p.factory(ctx)

	p.mu.Lock()
	defer p.mu.Unlock()
	p.dialing--
	switch {
	case p.closed:
		err = errPoolClosed
	case ctx.Err() != nil:
		err = ctx.Err()
	case err != nil:
		err = fmt.Errorf("connection failed: %w", err)
	case conn == nil:
		err = errors.New("connection factory returned no connection")
	}
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		if !p.closed {
			p.notify()
		}
		return nil, err
	}
	p.leased[conn] = struct{}{}
	return conn, nil
}

func (p *connPool) put(conn *grpc.ClientConn) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, ok := p.leased[conn]; !ok {
		return
	}
	delete(p.leased, conn)
	if p.closed {
		_ = conn.Close()
		return
	}
	p.idle = append(p.idle, conn)
	p.notify()
}

func (p *connPool) close() {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return
	}
	p.closed = true
	close(p.changed)
	for _, conn := range p.idle {
		_ = conn.Close()
	}
	p.idle = nil
}
