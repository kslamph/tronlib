package tx

import (
	"testing"

	"github.com/kslamph/tronlib/v2/event"
	"github.com/kslamph/tronlib/v2/pb/core"
)

// TransactionInfo log addresses arrive as the 20-byte EVM form, without the
// 0x41 prefix that the rest of the protocol uses.
func TestDecodeReceiptLogTwentyByteAddress(t *testing.T) {
	full := testFrom.Bytes()
	for name, wire := range map[string][]byte{"20-byte": full[1:], "21-byte": full} {
		if got := decodeReceiptLog(&core.TransactionInfo_Log{Address: wire}, event.DecodeLenientFor).Address; got != testFrom {
			t.Errorf("%s: Address = %v, want %v", name, got, testFrom)
		}
	}
}
