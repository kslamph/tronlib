//go:build !release

package rpc

import (
	"context"
	"net"

	"google.golang.org/grpc"
)

// NewClientWithDialer is a test-only constructor (stripped from release builds
// via the release build tag, mirroring v1 pkg/client/test_only_dialer.go) that
// builds a *Client whose connection dials using the provided dialer (e.g.,
// bufconn) rather than a real network address. Endpoint validation is bypassed
// so passthrough:///bufnet works. The connection is plaintext, so WithAPIKey
// and WithTLSConfig are refused.
func NewClientWithDialer(endpoint string, dialer func(ctx context.Context, s string) (net.Conn, error), opts ...DialOption) (*Client, error) {
	return newClient("rpc.NewClientWithDialer", endpoint, endpoint, false, opts, grpc.WithContextDialer(dialer))
}
