package tronlib

import (
	"context"
	"encoding/binary"
	"testing"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/pb/core"
)

func solidFacadeBlock(n uint64) *api.BlockExtention {
	id := make([]byte, 32)
	binary.BigEndian.PutUint64(id, n)
	return &api.BlockExtention{
		Blockid: id,
		BlockHeader: &core.BlockHeader{RawData: &core.BlockHeaderRaw{
			Number: int64(n), ParentHash: make([]byte, 32),
		}},
	}
}

// The head-state handlers would answer 4242; the solidified ones answer 4000.
func TestSolidHeadAndScanTransfersUseTheSolidityService(t *testing.T) {
	f := &fakeFacadeServer{
		SolidNowBlock: func(context.Context, *api.EmptyMessage) (*api.BlockExtention, error) {
			return solidFacadeBlock(4000), nil
		},
		SolidBlockByNum: func(_ context.Context, in *api.NumberMessage) (*api.BlockExtention, error) {
			return solidFacadeBlock(uint64(in.GetNum())), nil
		},
	}
	cli := newFacadeTestClient(t, f)
	head, err := cli.SolidHead(t.Context())
	if err != nil || head != 4000 {
		t.Fatalf("SolidHead = %d, %v; want 4000", head, err)
	}
	var ref BlockRef
	var transfers []Transfer
	ref, transfers, err = cli.ScanTransfers(t.Context(), head, []Address{facadeTo})
	if err != nil || ref.Number != 4000 || len(transfers) != 0 {
		t.Fatalf("ScanTransfers = %+v, %v, %v", ref, transfers, err)
	}
}
