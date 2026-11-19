package key

import (
	"crypto/ecdsa"
	"strings"
	"unicode"

	"github.com/ethereum/go-ethereum/crypto"
	"github.com/kslamph/bip39-hdwallet/bip39"
	"github.com/kslamph/bip39-hdwallet/hdwallet"

	"github.com/kslamph/tronlib/v2/tron"
)

// hdWalletSigner implements Signer with a key derived from a BIP-39 mnemonic
// along a BIP-32 derivation path. It deliberately keeps ONLY the derived key
// and address: the mnemonic phrase is never retained (a heap/core dump would
// otherwise leak the backup phrase for every derived account).
type hdWalletSigner struct {
	privKey *ecdsa.PrivateKey
	address tron.Address
}

// PrivateKeyFromMnemonic builds a Signer from a BIP-39 mnemonic, passphrase,
// and derivation path (e.g. "m/44'/195'/0'/0/0"). The mnemonic must have a
// single ASCII space between words and no surrounding whitespace. Changing
// whitespace in a previously accepted phrase can change the derived address.
// Invalid input or failed derivation returns key.mnemonic_invalid.
func PrivateKeyFromMnemonic(mnemonic, passphrase, path string) (Signer, error) {
	const op = "PrivateKeyFromMnemonic"
	if mnemonic != strings.TrimSpace(mnemonic) || strings.Contains(mnemonic, "  ") ||
		strings.ContainsFunc(mnemonic, func(r rune) bool { return r != ' ' && unicode.IsSpace(r) }) {
		return nil, &tron.Error{Code: tron.CodeKeyMnemonicInvalid, Op: op, Hint: "use a single ASCII space between mnemonic words and no surrounding whitespace; check the expected wallet address before changing an existing backup"}
	}
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, &tron.Error{Code: tron.CodeKeyMnemonicInvalid, Op: op, Hint: "pass a valid BIP-39 mnemonic with a valid checksum"}
	}

	seed := bip39.NewSeed(mnemonic, passphrase)
	defer zero(seed) // keep the derived key, not the seed it came from
	masterKey, err := hdwallet.NewMasterKey(seed)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeKeyMnemonicInvalid, Op: op, Hint: "check the mnemonic words and passphrase", Cause: err}
	}

	wallet, err := masterKey.DerivePath(path)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeKeyMnemonicInvalid, Op: op, Hint: `use a valid BIP-32 path such as "m/44'/195'/0'/0/0"`, Cause: err}
	}

	scalar, err := wallet.PrivateKey()
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeKeyMnemonicInvalid, Op: op, Hint: "check the mnemonic words and derivation path", Cause: err}
	}
	defer zero(scalar)

	// Use the curve implementation expected by go-ethereum's signing backend.
	privKey, err := crypto.ToECDSA(scalar)
	if err != nil {
		return nil, &tron.Error{Code: tron.CodeKeyMnemonicInvalid, Op: op, Hint: "check the mnemonic words and derivation path", Cause: err}
	}

	ethAddr := crypto.PubkeyToAddress(privKey.PublicKey)

	// Add TRON prefix (0x41).
	tronBytes := append([]byte{0x41}, ethAddr.Bytes()...)

	address, err := tron.AddressFromBytes(tronBytes)
	if err != nil {
		return nil, err
	}

	return &hdWalletSigner{
		privKey: privKey,
		address: address,
	}, nil
}

// Address returns the account's address.
func (s *hdWalletSigner) Address() tron.Address {
	return s.address
}

// PublicKey returns the account's public key.
func (s *hdWalletSigner) PublicKey() *ecdsa.PublicKey {
	return &s.privKey.PublicKey
}

// Sign signs a given hash with the derived private key and returns the raw
// signature bytes: 65-byte [R || S || V] with V in {0, 1}.
func (s *hdWalletSigner) Sign(hash []byte) ([]byte, error) {
	return crypto.Sign(hash, s.privKey)
}
