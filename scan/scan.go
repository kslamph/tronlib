package scan

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
	"github.com/kslamph/tronlib/v2/rpc"
	"github.com/kslamph/tronlib/v2/tron"
)

// BlockRef identifies one solidified block.
type BlockRef struct {
	Number   uint64
	ID       string // 64 hex characters
	ParentID string // 64 hex characters
	Time     time.Time
}

// Log is one raw log emitted by an allowlisted contract in a successful
// transaction of a solidified block. TxID and LogIndex together identify
// it. Topics and Data are copies of the node's bytes.
type Log struct {
	TxID     string // 64 hex characters
	LogIndex uint32 // position in the transaction's log list, matched or not
	Contract tron.Address
	Topics   [][]byte
	Data     []byte
}

// Transfer is one Transfer(address,address,uint256) log of a successful
// transaction. TxID and LogIndex together identify it.
type Transfer struct {
	TxID     string // 64 hex characters
	LogIndex uint32 // position in the transaction's log list, matched or not
	Contract tron.Address
	From     tron.Address
	To       tron.Address
	Amount   *big.Int // raw token units; may be zero
}

var transferTopic = crypto.Keccak256([]byte("Transfer(address,address,uint256)"))

// SolidHead returns the number of the latest solidified block. It queries the
// network. A node answer without a usable block is chain.unavailable.
func SolidHead(ctx context.Context, cp rpc.ConnProvider) (uint64, error) {
	const op = "scan.SolidHead"
	if cp == nil {
		return 0, nilProvider(op)
	}
	b, err := rpc.GetNowBlock2Solidity(cp, ctx, &api.EmptyMessage{})
	if err != nil {
		return 0, err
	}
	ref, err := blockRef(op, b)
	if err != nil {
		return 0, err
	}
	return ref.Number, nil
}

// Transfers returns the solidified block with the given number and the
// transfers its successful transactions emitted from the allowlisted token
// contracts, in block order and then log order. It queries the network.
//
// A block without matching transfers is a valid empty result. On any error
// the BlockRef is zero and the slice nil: an empty allowlist, an unset
// address or a number above math.MaxInt64 is tx.invalid_argument; a block
// that is not solidified yet, or node data that is incomplete or
// contradicts itself, is chain.unavailable.
func Transfers(ctx context.Context, cp rpc.ConnProvider, number uint64, contracts []tron.Address) (BlockRef, []Transfer, error) {
	const op = "scan.Transfers"
	ref, logs, err := fetchLogs(ctx, op, cp, number, contracts)
	if err != nil {
		return BlockRef{}, nil, err
	}
	var out []Transfer
	for _, lg := range logs {
		if !isTransfer(lg) {
			continue
		}
		from, err := topicAddress(op, lg.Topics[1])
		if err != nil {
			return BlockRef{}, nil, err
		}
		to, err := topicAddress(op, lg.Topics[2])
		if err != nil {
			return BlockRef{}, nil, err
		}
		out = append(out, Transfer{
			TxID:     lg.TxID,
			LogIndex: lg.LogIndex,
			Contract: lg.Contract,
			From:     from,
			To:       to,
			Amount:   new(big.Int).SetBytes(lg.Data),
		})
	}
	return ref, out, nil
}

// Logs returns the solidified block with the given number and the raw logs
// its successful transactions emitted from the allowlisted contracts, in
// block order and then log order. It queries the network.
//
// The guarantees and error codes are those of Transfers: a block without
// matching logs is a valid empty result; on any error the BlockRef is zero
// and the slice nil, an empty allowlist, an unset address or a number above
// math.MaxInt64 is tx.invalid_argument, and a block that is not solidified
// yet, or node data that is incomplete or contradicts itself, is
// chain.unavailable. Callers classify the logs themselves, by topic and
// contract.
func Logs(ctx context.Context, cp rpc.ConnProvider, number uint64, contracts []tron.Address) (BlockRef, []Log, error) {
	return fetchLogs(ctx, "scan.Logs", cp, number, contracts)
}

// fetchLogs is the shared fail-closed block read behind Transfers and Logs.
func fetchLogs(ctx context.Context, op string, cp rpc.ConnProvider, number uint64, contracts []tron.Address) (BlockRef, []Log, error) {
	allow, err := allowlist(op, number, contracts)
	if err != nil {
		return BlockRef{}, nil, err
	}
	if cp == nil {
		return BlockRef{}, nil, nilProvider(op)
	}
	req := &api.NumberMessage{Num: int64(number)} //nolint:gosec // G115: bounded to MaxInt64 by allowlist
	b, err := rpc.GetBlockByNum2Solidity(cp, ctx, req)
	if err != nil {
		return BlockRef{}, nil, err
	}
	ref, err := blockRef(op, b)
	if err != nil {
		return BlockRef{}, nil, err
	}
	if ref.Number != number {
		return BlockRef{}, nil, unavailable(op, "asked for block %d, the node returned %d", number, ref.Number)
	}
	list, err := rpc.GetTransactionInfoByBlockNumSolidity(cp, ctx, req)
	if err != nil {
		return BlockRef{}, nil, err
	}
	infos, err := matchInfos(op, b, list.GetTransactionInfo())
	if err != nil {
		return BlockRef{}, nil, err
	}
	var out []Log
	for i, t := range b.GetTransactions() {
		if !succeeded(t, infos[i]) {
			continue
		}
		for j, lg := range infos[i].GetLog() {
			contract, ok := allow[string(logBody(lg.GetAddress()))]
			if !ok {
				continue
			}
			out = append(out, Log{
				TxID:     hex.EncodeToString(infos[i].GetId()),
				LogIndex: uint32(j), //nolint:gosec // G115: a tx's log count is far below MaxUint32
				Contract: contract,
				Topics:   copyTopics(lg.GetTopics()),
				Data:     append([]byte(nil), lg.GetData()...),
			})
		}
	}
	return ref, out, nil
}

// copyTopics copies a log's topics so a returned Log never aliases the
// node's protobuf buffers.
func copyTopics(topics [][]byte) [][]byte {
	if topics == nil {
		return nil
	}
	out := make([][]byte, len(topics))
	for i, topic := range topics {
		out[i] = append([]byte(nil), topic...)
	}
	return out
}

// allowlist validates the arguments and keys the contracts by their 20-byte
// body, the form log addresses take.
func allowlist(op string, number uint64, contracts []tron.Address) (map[string]tron.Address, error) {
	invalid := func(hint string) error {
		return &tron.Error{Code: tron.CodeTxInvalidArgument, Op: op, Hint: hint}
	}
	if number > math.MaxInt64 {
		return nil, invalid("block number exceeds math.MaxInt64")
	}
	if len(contracts) == 0 {
		return nil, invalid("contract allowlist is empty; pass the token contracts to watch")
	}
	allow := make(map[string]tron.Address, len(contracts))
	for _, c := range contracts {
		if c.IsZero() {
			return nil, invalid("contract allowlist holds an unset address; parse it with tron.ParseAddress")
		}
		allow[string(c.Bytes()[1:])] = c
	}
	return allow, nil
}

// blockRef validates a block's identity: header, ids, and an id that encodes
// the header's number (its first 8 bytes).
func blockRef(op string, b *api.BlockExtention) (BlockRef, error) {
	h := b.GetBlockHeader().GetRawData()
	id := b.GetBlockid()
	if h == nil || len(id) != 32 || len(h.GetParentHash()) != 32 {
		return BlockRef{}, unavailable(op, "block header or id is missing; the block may not be solidified yet")
	}
	n := h.GetNumber()
	if n < 0 || binary.BigEndian.Uint64(id) != uint64(n) {
		return BlockRef{}, unavailable(op, "block id does not match block number %d", n)
	}
	return BlockRef{
		Number:   uint64(n),
		ID:       hex.EncodeToString(id),
		ParentID: hex.EncodeToString(h.GetParentHash()),
		Time:     time.UnixMilli(h.GetTimestamp()),
	}, nil
}

// matchInfos pairs the block's transactions with their infos one to one and
// returns the infos in block order.
func matchInfos(op string, b *api.BlockExtention, infos []*core.TransactionInfo) ([]*core.TransactionInfo, error) {
	h := b.GetBlockHeader().GetRawData()
	txs := b.GetTransactions()
	if len(infos) != len(txs) {
		return nil, unavailable(op, "block %d has %d transactions but %d infos", h.GetNumber(), len(txs), len(infos))
	}
	byID := make(map[string]*core.TransactionInfo, len(infos))
	for _, info := range infos {
		if info.GetBlockNumber() != h.GetNumber() || info.GetBlockTimeStamp() != h.GetTimestamp() {
			return nil, unavailable(op, "info %x belongs to another block than %d", info.GetId(), h.GetNumber())
		}
		byID[string(info.GetId())] = info
	}
	out := make([]*core.TransactionInfo, len(txs))
	for i, t := range txs {
		id := string(t.GetTxid())
		info, ok := byID[id]
		if len(id) != 32 || !ok {
			return nil, unavailable(op, "no unique info for transaction %x of block %d", id, h.GetNumber())
		}
		// Consumed: a duplicate transaction id finds nothing. With equal
		// counts, duplicate info ids leave some transaction unmatched.
		delete(byID, id)
		out[i] = info
	}
	return out, nil
}

// succeeded requires both the block's own result (when present) and the info
// to report success.
func succeeded(t *api.TransactionExtention, info *core.TransactionInfo) bool {
	for _, r := range t.GetTransaction().GetRet() {
		if r.GetRet() != core.Transaction_Result_SUCESS || !okResult(r.GetContractRet()) {
			return false
		}
	}
	return info.GetResult() == core.TransactionInfo_SUCESS && okResult(info.GetReceipt().GetResult())
}

// okResult reports a non-failing VM result; DEFAULT is what non-contract
// transactions carry.
func okResult(r core.Transaction_ResultContractResult) bool {
	return r == core.Transaction_Result_DEFAULT || r == core.Transaction_Result_SUCCESS
}

// logBody reduces a log address to its 20-byte body; the 21-byte form is
// accepted with the 0x41 prefix.
func logBody(a []byte) []byte {
	if len(a) == 21 && a[0] == 0x41 {
		return a[1:]
	}
	return a
}

// isTransfer matches the TRC-20 shape: three topics (TRC-721 has four), a
// 32-byte amount and canonical address topics.
func isTransfer(lg Log) bool {
	tp := lg.Topics
	return len(tp) == 3 && bytes.Equal(tp[0], transferTopic) && len(lg.Data) == 32 &&
		canonicalAddress(tp[1]) && canonicalAddress(tp[2])
}

// canonicalAddress: 32 bytes, zero above the 20-byte body except that byte 11
// may carry the 0x41 prefix.
func canonicalAddress(topic []byte) bool {
	var zero [11]byte
	return len(topic) == 32 && bytes.Equal(topic[:11], zero[:]) && (topic[11] == 0 || topic[11] == 0x41)
}

func topicAddress(op string, topic []byte) (tron.Address, error) {
	a, err := tron.AddressFromBytes(append([]byte{0x41}, topic[12:]...))
	if err != nil {
		return tron.Address{}, &tron.Error{Code: tron.CodeChainUnavailable, Op: op, Hint: "a log topic does not form an address", Cause: err}
	}
	return a, nil
}

func unavailable(op, format string, args ...any) error {
	return &tron.Error{Code: tron.CodeChainUnavailable, Op: op, Hint: fmt.Sprintf(format, args...)}
}

func nilProvider(op string) error {
	return &tron.Error{Code: tron.CodeChainConnection, Op: op, Hint: "connection provider is nil; dial a node with rpc.Dial"}
}
