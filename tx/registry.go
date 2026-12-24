package tx

import (
	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/tron"
)

// ReceiptOption configures how Broadcast, Wait, WaitForSolid and LogsFor read
// a receipt. The zero value changes nothing.
type ReceiptOption struct{ events *event.Registry }

// WithRegistry decodes receipt logs with r. Without it, or with a nil r, logs
// are decoded with the built-in event definitions only. tronlib.Client passes
// its own registry; a caller using tx directly passes the one its ABIs are
// registered in, such as contract.Instance.EventRegistry().
func WithRegistry(r *event.Registry) ReceiptOption { return ReceiptOption{events: r} }

// logDecoder is the signature of event.DecodeLenientFor.
type logDecoder func(tron.Address, [][]byte, []byte) (*event.Log, error)

// decoderFor picks the log decoder of the last option.
func decoderFor(opts []ReceiptOption) logDecoder {
	var r *event.Registry
	for _, o := range opts {
		if o.events != nil {
			r = o.events
		}
	}
	if r == nil {
		return event.DecodeLenientFor
	}
	return r.DecodeLenientFor
}
