package key

import "github.com/ethereum/go-ethereum/crypto"

// keccak256 hashes b with Keccak-256.
func keccak256(b []byte) []byte {
	return crypto.Keccak256Hash(b).Bytes()
}
