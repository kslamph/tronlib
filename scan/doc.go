// Package scan reads solidified blocks and extracts TRC-20 transfers from
// them, for deposit crediting. Logs returns the same blocks' raw logs from
// allowlisted contracts, unclassified, for callers that decode their own
// events.
//
// Every read goes to the node's WalletSolidity service, so a returned block
// is final. The package fails closed: a missing, partial or inconsistent
// answer is an error with no transfers, never a shorter list. A scanner must
// therefore advance past a block only after Transfers (or Logs) returned no
// error, and retry the same number otherwise.
//
// The node must serve WalletSolidity. Public endpoints expose it on a
// different port from the Wallet service, so dial with
// rpc.WithSolidityEndpoint (Mainnet and Shasta 50052, Nile 50061); on the
// Wallet port every read here fails with rpc.method_failed.
//
// A transfer is what an allowlisted contract logged, so allowlist only tokens
// whose Transfer events you trust to mean a balance change.
package scan
