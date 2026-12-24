package tx

import (
	"context"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/rpc"
)

// LogsFor fetches the transaction's logs, decoded against the definitions
// registered for each log's emitting contract in the WithRegistry registry
// (its global scope as the fallback; built-ins only without the option) —
// unknown, ambiguous or mismatching logs materialize with EventName empty
// and raw bytes preserved; never dropped. It performs ONE non-polling
// GetTransactionInfoById fetch on the FullNode endpoint for a 64-character
// hex TxID. An absent receipt yields no logs. A mismatched receipt or an RPC
// failure is returned as an error.
func LogsFor(ctx context.Context, cp rpc.ConnProvider, txid string, opts ...ReceiptOption) ([]event.Log, error) {
	const op = "tx.LogsFor"
	id, err := decodeTxID(txid, op)
	if err != nil {
		return nil, err
	}
	info, err := getTxInfo(ctx, cp, op, id, false)
	if err != nil {
		return nil, err
	}
	var logs []event.Log
	decode := decoderFor(opts)
	for _, l := range info.GetLog() {
		logs = append(logs, decodeReceiptLog(l, decode))
	}
	return logs, nil
}
