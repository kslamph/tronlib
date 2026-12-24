package contract

import (
	"math"
	"math/big"
	"testing"

	"github.com/kslamph/tronlib/v2/tron"
)

func TestBigIntReadsEveryNativeInteger(t *testing.T) {
	cases := []struct {
		abiType string
		in      any
		want    string
	}{
		{"uint8", uint8(math.MaxUint8), "255"},
		{"uint16", uint16(math.MaxUint16), "65535"},
		{"uint32", uint32(math.MaxUint32), "4294967295"},
		{"uint64", uint64(math.MaxUint64), "18446744073709551615"},
		{"int8", int8(math.MinInt8), "-128"},
		{"int16", int16(math.MinInt16), "-32768"},
		{"int32", int32(math.MinInt32), "-2147483648"},
		{"int64", int64(math.MinInt64), "-9223372036854775808"},
		{"uint256", big.NewInt(7), "7"},
	}
	for _, tc := range cases {
		t.Run(tc.abiType, func(t *testing.T) {
			i := newInstanceWithABI(t, `[{"type":"function","name":"f","stateMutability":"view","inputs":[],"outputs":[{"name":"","type":"`+tc.abiType+`"}]}]`)
			res, err := i.Decode("f", packOutput(t, tc.abiType, tc.in))
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			v, err := res.BigInt()
			if err != nil || v.String() != tc.want {
				t.Errorf("BigInt() = (%v, %v), want %s", v, err, tc.want)
			}
			if tc.abiType != "uint8" {
				if _, err := res.Byte(); !tron.HasCode(err, tron.CodeContractResultTypeMismatch) {
					t.Errorf("Byte() must stay strict, err = %v", err)
				}
			}
			if tc.abiType != "uint64" {
				if _, err := res.Uint64(); !tron.HasCode(err, tron.CodeContractResultTypeMismatch) {
					t.Errorf("Uint64() must stay strict, err = %v", err)
				}
			}
		})
	}
}
