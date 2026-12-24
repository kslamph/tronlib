// Package rpc provides the v2 transport core: dialing a TRON node over
// grpc:// or grpcs://, one shared multiplexed connection, and the generic Call
// lifecycle that every 1:1 gRPC wrapper is built on.
//
// # Transport core
//
// Dial validates the endpoint scheme (grpc://host:port for plaintext,
// grpcs://host:port for TLS) and returns a *Client. Dial is lazy:
// it creates the gRPC connection without network I/O,
// so a dead node is discovered on the first call (normally as
// chain.unavailable), not at dial time. The root facade's Dial is equally lazy.
//
// # Connection
//
// The Client holds one *grpc.ClientConn per endpoint, shared by all calls; gRPC multiplexes
// them over it and reconnects after a failure, backing off for a few seconds at
// most. Close is idempotent and aborts calls in flight with chain.closed.
// Received messages are limited to 32 MiB.
//
// WithAPIKey (grpcs:// only), WithTLSConfig and WithGRPCDialOptions configure
// the connection.
//
// # WalletSolidity endpoint
//
// Public endpoints serve WalletSolidity on a different port from Wallet. With
// WithSolidityEndpoint the Client holds a second connection, configured by the
// same options, and the WalletSolidity wrappers use it (through the optional
// SolidityConnProvider interface). Without it they share the main connection,
// and an endpoint that lacks the service answers rpc.method_failed with Next
// fix_call.
//
// # Call lifecycle
//
// Call[T] is the single place wrapper functions meet the wire:
//
//	got, err := rpc.Call(cp, ctx, "rpc.GetNowBlock",
//	    func(cl api.WalletClient, ctx context.Context) (*core.Block, error) {
//	        return cl.GetNowBlock(ctx, &api.EmptyMessage{})
//	    }, validateBlock)
//
// It acquires a connection (chain.connection on failure, chain.closed if the
// client is closed), applies the provider's
// timeout when the context carries no deadline (chain.timeout on expiry,
// with the context error preserved so errors.Is(err, context.DeadlineExceeded)
// also holds), invokes the call, and runs the optional validator. A gRPC
// Unavailable status is chain.unavailable; Unauthenticated and
// PermissionDenied are chain.unauthorized (not retryable: check the API key);
// any other RPC failure is rpc.method_failed. All carry the operation name in
// Op. Validation failures pass through: a *tron.Error from the
// validator is returned unchanged; any other error is wrapped the same way.
//
// # The ConnProvider seam
//
// ConnProvider is the narrow interface (GetConnection /
// GetTimeout) that every free-function wrapper in this package takes, so the
// ~106 gRPC wrappers stay testable against a fake provider: *Client
// implements it, and tests substitute a provider backed by a bufconn server.
// Network identity (Network()/VerifyNetwork genesis fingerprint) lives in
// the root facade, which owns WithNetwork; this package stays a mechanical
// projection of the node's gRPC surface and never infers a network.
package rpc
