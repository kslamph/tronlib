package rpc

import (
	"context"
	"crypto/tls"
	"errors"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/tron"
)

// ConnProvider abstracts how to obtain a gRPC connection. The connection stays
// owned by the provider: callers neither close nor return it.
// *Client implements it; the free-function wrappers in this package (and the
// tests that exercise them) accept any ConnProvider, which is the seam that
// keeps the ~1:1 gRPC wrappers testable against a bufconn-backed fake.
type ConnProvider interface {
	GetConnection(ctx context.Context) (*grpc.ClientConn, error)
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
// callError applies it for Call and callSolidity.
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
			Hint: "check the API key: if the endpoint requires one, use WithAPIKey on a grpcs:// endpoint; " +
				`on grpc:// send it unencrypted with metadata.AppendToOutgoingContext(ctx, "tron-pro-api-key", key)`,
		}
	default:
		return &tron.Error{Code: tron.CodeRPCMethodFailed, Op: operation, Cause: err}
	}
}

// callError maps a mid-call failure. Closing the client aborts its in-flight
// RPCs with Canceled or Unavailable; while the caller's context is still live
// that is chain.closed, not a timeout or an unreachable node.
func callError(ctx context.Context, conn *grpc.ClientConn, operation string, err error) error {
	code := status.Code(err)
	if ctx.Err() == nil && (code == codes.Canceled || code == codes.Unavailable) &&
		conn != nil && conn.GetState() == connectivity.Shutdown {
		return &tron.Error{Code: tron.CodeChainClosed, Op: operation, Cause: err, Hint: closedHint}
	}
	return mapCallError(operation, err)
}

const closedHint = "client is closed; create a new one with rpc.Dial"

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

	cl := api.NewWalletClient(conn)

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, cp.GetTimeout())
		defer cancel()
	}

	result, err := call(cl, ctx)
	if err != nil {
		// Shared mapping with callSolidity; see callError.
		return zero, callError(ctx, conn, operation, err)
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
	timeout     time.Duration
	apiKey      *string     // nil when WithAPIKey was not used
	tlsConfig   *tls.Config // meaningful only when tlsSet
	tlsSet      bool
	solidity    *string // nil when WithSolidityEndpoint was not used
	dialOptions []grpc.DialOption
}

// WithTimeout sets the default timeout for client operations when the context
// has no deadline. The default is 30 seconds.
func WithTimeout(d time.Duration) DialOption {
	return func(co *clientOptions) { co.timeout = d }
}

// WithPool does nothing.
//
// Deprecated: the client holds one multiplexed connection and has no pool.
// Remove the option.
func WithPool(_, _ int) DialOption {
	return func(*clientOptions) {}
}

// WithAPIKey sends key as the "tron-pro-api-key" metadata of every RPC. It
// requires a grpcs:// endpoint. The key must be non-empty printable ASCII;
// Dial fails with tx.invalid_argument otherwise.
func WithAPIKey(key string) DialOption {
	return func(co *clientOptions) { co.apiKey = &key }
}

// WithTLSConfig sets the TLS configuration of a grpcs:// endpoint. The config
// is cloned; nil means the defaults (system roots). Dial fails with
// tx.invalid_argument if the endpoint is grpc://.
func WithTLSConfig(cfg *tls.Config) DialOption {
	cfg = cfg.Clone()
	return func(co *clientOptions) {
		co.tlsConfig = cfg
		co.tlsSet = true
	}
}

// WithGRPCDialOptions appends raw gRPC dial options. They are applied after
// the client's own, so they can override its defaults.
func WithGRPCDialOptions(opts ...grpc.DialOption) DialOption {
	opts = append([]grpc.DialOption(nil), opts...)
	return func(co *clientOptions) { co.dialOptions = append(co.dialOptions, opts...) }
}

// WithSolidityEndpoint sends every WalletSolidity call (the solidified reads,
// tx.WaitForSolid, package scan) to endpoint instead of the main one. Set it
// for nodes that serve WalletSolidity on a separate gRPC port: Mainnet
// grpc.trongrid.io and Shasta grpc.shasta.trongrid.io use 50052 (Wallet
// 50051), Nile grpc.nile.trongrid.io uses 50061 (Wallet 50051).
//
// The endpoint follows the URL rules of Dial, and WithTimeout, WithAPIKey,
// WithTLSConfig and WithGRPCDialOptions apply to it as to the main one, so it
// must be grpcs:// if an API key or TLS config is set. It must serve the same
// network as the main endpoint; nothing verifies that.
func WithSolidityEndpoint(endpoint string) DialOption {
	return func(co *clientOptions) { co.solidity = &endpoint }
}

// apiKeyCredentials attaches the API key to each RPC and refuses plaintext.
type apiKeyCredentials string

func (k apiKeyCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"tron-pro-api-key": string(k)}, nil
}

func (apiKeyCredentials) RequireTransportSecurity() bool { return true }

// String and GoString keep the key out of logs.
func (apiKeyCredentials) String() string   { return "apiKeyCredentials(redacted)" }
func (apiKeyCredentials) GoString() string { return "apiKeyCredentials(redacted)" }

const (
	maxRecvMsgSize    = 32 << 20
	maxReconnectDelay = 3 * time.Second
	minConnectTimeout = 5 * time.Second
)

// SolidityConnProvider is an optional extension of ConnProvider for providers
// that reach the WalletSolidity service over a different connection. The
// WalletSolidity wrappers use it when the provider implements it, and
// GetConnection otherwise. *Client implements it.
type SolidityConnProvider interface {
	ConnProvider
	GetSolidityConnection(ctx context.Context) (*grpc.ClientConn, error)
}

// Client holds one multiplexed gRPC connection to a TRON node, and a second
// one if WithSolidityEndpoint was used.
//
// Use Dial to create one, and always call Close when finished. Close is
// idempotent; after Close, GetConnection and calls in flight fail with
// chain.closed.
type Client struct {
	conn        *grpc.ClientConn
	solidity    *grpc.ClientConn // nil: WalletSolidity shares conn
	timeout     time.Duration
	nodeAddress string
	closed      atomic.Bool
}

// newClient builds the Client shared by Dial and NewClientWithDialer. extra
// holds the constructor's own dial options; the caller's are applied last.
func newClient(op, target, nodeAddress string, secure bool, opts []DialOption, extra ...grpc.DialOption) (*Client, error) {
	co := &clientOptions{timeout: 30 * time.Second}
	for _, opt := range opts {
		if opt != nil {
			opt(co)
		}
	}
	bad := func(hint string) (*Client, error) {
		return nil, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: hint}
	}
	if !secure && (co.apiKey != nil || co.tlsSet) {
		return bad("WithAPIKey and WithTLSConfig require a grpcs:// endpoint")
	}
	if co.apiKey != nil && !validAPIKey(*co.apiKey) {
		return bad("WithAPIKey: the key must be non-empty printable ASCII")
	}

	var solidityTarget string
	var soliditySecure bool
	if co.solidity != nil {
		var err error
		if solidityTarget, soliditySecure, err = co.parseSolidityEndpoint(op); err != nil {
			return nil, err
		}
	}

	conn, err := co.newConn(op, target, secure, extra)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, timeout: co.timeout, nodeAddress: nodeAddress}
	if co.solidity != nil {
		if c.solidity, err = co.newConn(op, solidityTarget, soliditySecure, extra); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return c, nil
}

// parseSolidityEndpoint applies the main endpoint's URL and transport-security
// rules to the WithSolidityEndpoint value.
func (co *clientOptions) parseSolidityEndpoint(op string) (hostPort string, secure bool, err error) {
	hostPort, scheme, err := parseEndpoint(*co.solidity)
	if err != nil {
		te := tron.ErrorOf(err)
		te.Op, te.Hint = op, "WithSolidityEndpoint: "+te.Hint
		return "", false, te
	}
	secure = scheme == "grpcs"
	if !secure && (co.apiKey != nil || co.tlsSet) {
		return "", false, &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op,
			Hint: "WithAPIKey and WithTLSConfig require a grpcs:// WithSolidityEndpoint too"}
	}
	return hostPort, secure, nil
}

// newConn creates one lazy connection to target. extra holds the constructor's
// own dial options; the caller's are applied last.
func (co *clientOptions) newConn(op, target string, secure bool, extra []grpc.DialOption) (*grpc.ClientConn, error) {
	creds := insecure.NewCredentials()
	if secure {
		cfg := co.tlsConfig.Clone()
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		creds = credentials.NewTLS(cfg)
	}
	retry := backoff.DefaultConfig
	retry.MaxDelay = maxReconnectDelay
	dialOptions := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithConnectParams(grpc.ConnectParams{Backoff: retry, MinConnectTimeout: minConnectTimeout}),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxRecvMsgSize)),
	}
	if co.apiKey != nil {
		dialOptions = append(dialOptions, grpc.WithPerRPCCredentials(apiKeyCredentials(*co.apiKey)))
	}
	dialOptions = append(dialOptions, extra...)
	dialOptions = append(dialOptions, co.dialOptions...)

	conn, err := grpc.NewClient(target, dialOptions...)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: op, Cause: err}
	}
	return conn, nil
}

// validAPIKey reports whether key can travel as a gRPC metadata value.
func validAPIKey(key string) bool {
	for i := 0; i < len(key); i++ {
		if key[i] < 0x20 || key[i] > 0x7e {
			return false
		}
	}
	return key != ""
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
// Dial is lazy: it creates the connection without network I/O, so reachability
// is proven by the first call, not by Dial. A lost connection is re-established
// automatically. Received messages are limited to 32 MiB.
//
// Options: WithTimeout (default 30s), WithAPIKey, WithTLSConfig,
// WithGRPCDialOptions, WithSolidityEndpoint.
func Dial(ctx context.Context, endpoint string, opts ...DialOption) (*Client, error) {
	hostPort, scheme, err := parseEndpoint(endpoint)
	if err != nil {
		return nil, err
	}

	// A caller that hands Dial an already-expired context almost certainly
	// made a mistake upstream; fail fast instead of returning a doomed client.
	if err := ctx.Err(); err != nil {
		return nil, &tron.Error{Code: tron.CodeChainTimeout, Op: "rpc.Dial", Cause: err}
	}

	return newClient("rpc.Dial", hostPort, endpoint, scheme == "grpcs", opts)
}

// GetConnection returns the client's shared connection. The client owns it: do
// not close it. It fails with chain.connection on a nil client, chain.closed
// after Close, and chain.timeout if ctx has ended.
func (c *Client) GetConnection(ctx context.Context) (*grpc.ClientConn, error) {
	const op = "rpc.GetConnection"
	if c == nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "client is nil; create one with rpc.Dial"}
	}
	if c.closed.Load() {
		return nil, &tron.Error{Code: tron.CodeChainClosed, Op: op, Hint: closedHint}
	}
	if err := ctx.Err(); err != nil {
		return nil, &tron.Error{Code: tron.CodeChainTimeout, Op: op, Cause: err}
	}
	if c.conn == nil {
		return nil, &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "client is not initialized; create one with rpc.Dial"}
	}
	return c.conn, nil
}

// GetSolidityConnection returns the connection for WalletSolidity calls: the
// one to the WithSolidityEndpoint endpoint, or else the one GetConnection
// returns. Ownership and errors are those of GetConnection.
func (c *Client) GetSolidityConnection(ctx context.Context) (*grpc.ClientConn, error) {
	conn, err := c.GetConnection(ctx)
	if err != nil || c.solidity == nil {
		return conn, err
	}
	return c.solidity, nil
}

// HasSolidityEndpoint reports whether WithSolidityEndpoint was given.
func (c *Client) HasSolidityEndpoint() bool { return c != nil && c.solidity != nil }

// Close closes the client's connections, aborting calls in flight. Idempotent.
func (c *Client) Close() error {
	if c.closed.Swap(true) || c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	if c.solidity != nil {
		err = errors.Join(err, c.solidity.Close())
	}
	return err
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
	return !c.closed.Load()
}
