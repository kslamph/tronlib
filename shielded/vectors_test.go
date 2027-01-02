package shielded

// Test vectors: a small extract of tron-zksnark's java-tron.json (see
// testdata/vectors.json's origin field). Leaves, spends and the burn fields
// are decoded from the vectors' calldata; positions are assigned here.

import (
	"encoding/hex"
	"encoding/json"
	"math/big"
	"os"
	"testing"

	zk "github.com/kslamph/tron-zksnark/shielded"
	"github.com/stretchr/testify/require"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/tron"
)

type vecLeaf struct {
	Position   uint64 `json:"position"`
	Value      string `json:"value"`
	Cm         string `json:"cm"`
	Cv         string `json:"cv"`
	Epk        string `json:"epk"`
	Ciphertext string `json:"ciphertext"`
}

type vecBurn struct {
	Nullifier string `json:"nullifier"`
	Raw       string `json:"raw"`
	PayTo     string `json:"pay_to"`
	Record    string `json:"record"`
}

type vecTx struct {
	Name   string    `json:"name"`
	Kind   string    `json:"kind"`
	Spends []string  `json:"spends"`
	Leaves []vecLeaf `json:"leaves"`
	Burn   *vecBurn  `json:"burn,omitempty"`
}

type testVectors struct {
	Origin        string `json:"origin"`
	ContractBody  string `json:"contract_body"`
	ScalingFactor string `json:"scaling_factor"`
	RecipientIVK  string `json:"recipient_ivk"`
	Ovk           string `json:"ovk"`
	MintRecipient struct {
		D   string `json:"d"`
		PkD string `json:"pk_d"`
	} `json:"mint_recipient"`
	Transactions []vecTx `json:"transactions"`
}

func loadVectors(t *testing.T) testVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/vectors.json")
	require.NoError(t, err)
	var v testVectors
	require.NoError(t, json.Unmarshal(raw, &v))
	require.Len(t, v.Transactions, 3)
	return v
}

func (v testVectors) tx(name string) vecTx {
	for _, tx := range v.Transactions {
		if tx.Name == name {
			return tx
		}
	}
	panic("no such vector transaction " + name)
}

func (v testVectors) contract(t *testing.T) tron.Address {
	t.Helper()
	a, err := tron.AddressFromHex(v.ContractBody)
	require.NoError(t, err)
	return a
}

func (v testVectors) contractBody(t *testing.T) [20]byte {
	t.Helper()
	b, err := hex.DecodeString(v.ContractBody)
	require.NoError(t, err)
	require.Len(t, b, 20)
	var out [20]byte
	copy(out[:], b)
	return out
}

func (v testVectors) ivk(t *testing.T) zk.IncomingViewingKey {
	t.Helper()
	k, err := zk.NewIncomingViewingKey(hex32(t, v.RecipientIVK))
	require.NoError(t, err)
	return k
}

func (v testVectors) ovk(t *testing.T) zk.OutgoingViewingKey {
	t.Helper()
	return zk.NewOutgoingViewingKey(hex32(t, v.Ovk))
}

func hex32(t *testing.T, s string) [32]byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	require.Len(t, b, 32)
	var out [32]byte
	copy(out[:], b)
	return out
}

func hexDec(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	require.NoError(t, err)
	return b
}

// leafData renders one leaf as a new-leaf event's data:
// position(32) || cm || cv || epk || ciphertext in its 672-byte ABI form.
func leafData(t *testing.T, l vecLeaf) []byte {
	t.Helper()
	out := wordOf(new(big.Int).SetUint64(l.Position))
	out = append(out, hexDec(t, l.Cm)...)
	out = append(out, hexDec(t, l.Cv)...)
	out = append(out, hexDec(t, l.Epk)...)
	ct := hexDec(t, l.Ciphertext)
	require.Len(t, ct, 660)
	out = append(out, ct...)
	out = append(out, make([]byte, 12)...)
	require.Len(t, out, 800)
	return out
}

func logOf(contract tron.Address, topic [32]byte, data []byte) *core.TransactionInfo_Log {
	return &core.TransactionInfo_Log{
		Address: contract.Bytes()[1:],
		Topics:  [][]byte{topic[:]},
		Data:    data,
	}
}

func spentLog(t *testing.T, contract tron.Address, nfHex string) *core.TransactionInfo_Log {
	t.Helper()
	return logOf(contract, zk.NoteSpentTopic(), hexDec(t, nfHex))
}

// burnData renders a TokenBurn log's data from the vector burn fields.
func burnData(t *testing.T, b vecBurn) []byte {
	t.Helper()
	out := make([]byte, 12)
	out = append(out, hexDec(t, b.PayTo)...)
	raw, ok := new(big.Int).SetString(b.Raw, 10)
	require.True(t, ok)
	out = append(out, wordOf(raw)...)
	out = append(out, hexDec(t, b.Record)...)
	require.Len(t, out, 160)
	return out
}

func burnLog(t *testing.T, contract tron.Address, b vecBurn) *core.TransactionInfo_Log {
	t.Helper()
	return logOf(contract, zk.TokenBurnTopic(), burnData(t, b))
}

// solidFake builds the three-transaction solidified block: mint01 (with an
// ignored TokenMint log), transfer22 (2 spends, 2 leaves) and burn11 (spend,
// change leaf, burn). Transaction ids are 1, 2, 3 filled bytes.
func solidFake(t *testing.T, v testVectors) *fakeServer {
	t.Helper()
	c := v.contract(t)
	mint := v.tx("mint01")
	transfer := v.tx("transfer22")
	burn := v.tx("burn11")
	require.NotNil(t, burn.Burn)

	mintLogs := []*core.TransactionInfo_Log{
		logOf(c, zk.MintNewLeafTopic(), leafData(t, mint.Leaves[0])),
		logOf(c, fill32array(0x99), []byte{1, 2, 3}), // TokenMint-shaped noise: ignored
	}
	transferLogs := []*core.TransactionInfo_Log{
		spentLog(t, c, transfer.Spends[0]),
		spentLog(t, c, transfer.Spends[1]),
		logOf(c, zk.TransferNewLeafTopic(), leafData(t, transfer.Leaves[0])),
		logOf(c, zk.TransferNewLeafTopic(), leafData(t, transfer.Leaves[1])),
	}
	burnLogs := []*core.TransactionInfo_Log{
		spentLog(t, c, burn.Spends[0]),
		logOf(c, zk.BurnNewLeafTopic(), leafData(t, burn.Leaves[0])),
		burnLog(t, c, *burn.Burn),
	}
	return &fakeServer{
		block: solidBlock(solidBlockTx(1), solidBlockTx(2), solidBlockTx(3)),
		infos: []*core.TransactionInfo{
			solidInfo(1, mintLogs...),
			solidInfo(2, transferLogs...),
			solidInfo(3, burnLogs...),
		},
	}
}

func fill32array(b byte) [32]byte {
	var out [32]byte
	for i := range out {
		out[i] = b
	}
	return out
}

// newHandle builds a Handle over a fresh client for f, failing on error.
func newHandle(t *testing.T, v testVectors, f *fakeServer) *Handle {
	t.Helper()
	h, err := New(t.Context(), newClient(t, f), v.contract(t))
	require.NoError(t, err)
	return h
}

// receiptLog builds an event.Log as a receipt would carry it.
func receiptLog(contract tron.Address, topic [32]byte, data []byte) event.Log {
	return event.Log{Address: contract, Topics: [][]byte{topic[:]}, Data: data}
}
