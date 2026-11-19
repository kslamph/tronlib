package tronlib

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/status"

	"github.com/kslamph/tronlib/v2/pb/api"
	"github.com/kslamph/tronlib/v2/tron"
	"github.com/kslamph/tronlib/v2/tx"
)

func TestEnergyPriceCachesWithinTTL(t *testing.T) {
	f := &fakeFacadeServer{}
	c := newFacadeTestClient(t, f)
	for i := 0; i < 2; i++ {
		if _, err := c.EnergyPrice(context.Background()); err != nil {
			t.Fatalf("EnergyPrice: %v", err)
		}
	}
	if n := f.energyPricesCalls.Load(); n != 1 {
		t.Errorf("GetEnergyPrices called %d times within the TTL, want 1", n)
	}
}

func TestEnergyPriceRefetchesAfterTTL(t *testing.T) {
	f := &fakeFacadeServer{}
	c := newFacadeTestClient(t, f)
	if _, err := c.EnergyPrice(context.Background()); err != nil {
		t.Fatalf("EnergyPrice: %v", err)
	}
	c.priceMu.Lock()
	c.priceAt = c.priceAt.Add(-(tx.MaintenancePeriod + time.Second))
	c.priceMu.Unlock()
	if _, err := c.EnergyPrice(context.Background()); err != nil {
		t.Fatalf("EnergyPrice after TTL: %v", err)
	}
	if n := f.energyPricesCalls.Load(); n != 2 {
		t.Errorf("GetEnergyPrices called %d times, want 2 (one refetch past the TTL)", n)
	}
}

func TestEnergyPriceFailedRefetchDoesNotPoisonCache(t *testing.T) {
	f := &fakeFacadeServer{}
	var failing atomic.Bool
	failing.Store(true)
	f.EnergyPrices = func(ctx context.Context, in *api.EmptyMessage) (*api.PricesResponseMessage, error) {
		if failing.Load() {
			return nil, &tron.Error{Code: tron.CodeRPCMethodFailed, Op: "fake.GetEnergyPrices"}
		}
		return &api.PricesResponseMessage{Prices: "1691500000000:420"}, nil
	}
	c := newFacadeTestClient(t, f)

	if _, err := c.EnergyPrice(context.Background()); err == nil {
		t.Fatal("EnergyPrice with a failing node = nil, want the error")
	}
	if c.price != nil {
		t.Fatal("a failed fetch stored a price; the next call would serve a zero read")
	}

	failing.Store(false)
	p, err := c.EnergyPrice(context.Background())
	if err != nil {
		t.Fatalf("EnergyPrice after the node recovers: %v", err)
	}
	if p == nil || p.SunPerEnergy != 420 {
		t.Fatalf("EnergyPrice = %+v, want SunPerEnergy 420", p)
	}
}

func TestEnergyPriceConcurrentSingleFetch(t *testing.T) {
	f := &fakeFacadeServer{}
	c := newFacadeTestClient(t, f)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.EnergyPrice(context.Background())
		}()
	}
	wg.Wait()
	if n := f.energyPricesCalls.Load(); n != 1 {
		t.Errorf("GetEnergyPrices called %d times under 16 concurrent callers, want 1", n)
	}
}

// TestEnergyPriceReturnsDefensiveCopy proves the memoised price cannot be
// mutated through the returned handle: a caller editing it must not corrupt
// the cache for every later caller inside the TTL.
func TestEnergyPriceReturnsDefensiveCopy(t *testing.T) {
	f := &fakeFacadeServer{}
	c := newFacadeTestClient(t, f)
	p1, err := c.EnergyPrice(context.Background())
	if err != nil {
		t.Fatalf("EnergyPrice: %v", err)
	}
	if p1.SunPerEnergy != 420 {
		t.Fatalf("SunPerEnergy = %d, want 420", p1.SunPerEnergy)
	}
	p1.SunPerEnergy = 0 // a caller scribbling on its result

	p2, err := c.EnergyPrice(context.Background())
	if err != nil {
		t.Fatalf("EnergyPrice: %v", err)
	}
	if p2.SunPerEnergy != 420 {
		t.Errorf("cached SunPerEnergy = %d after a caller mutated its handle, want 420 (defensive copy)", p2.SunPerEnergy)
	}
	if p1 == p2 {
		t.Error("EnergyPrice returned the same pointer twice; the cached value is exposed for mutation")
	}
}

// priceWaitContext signals that EnergyPrice has reached its refresh wait.
type priceWaitContext struct {
	context.Context
	waiting chan struct{}
}

func (ctx priceWaitContext) Done() <-chan struct{} {
	select {
	case ctx.waiting <- struct{}{}:
	default:
	}
	return ctx.Context.Done()
}

func TestEnergyPriceWaiterCanCancelDuringRefresh(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	entered := make(chan struct{})
	release := make(chan struct{})
	f := &fakeFacadeServer{
		EnergyPrices: func(callCtx context.Context, _ *api.EmptyMessage) (*api.PricesResponseMessage, error) {
			close(entered)
			select {
			case <-release:
				return &api.PricesResponseMessage{Prices: "1691500000000:420"}, nil
			case <-callCtx.Done():
				return nil, status.FromContextError(callCtx.Err()).Err()
			}
		},
	}
	c := newFacadeTestClient(t, f)
	refresh := make(chan error, 1)
	go func() {
		_, err := c.EnergyPrice(ctx)
		refresh <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("price refresh did not reach the fake server")
	}

	waiting := make(chan struct{}, 1)
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	waiter := make(chan error, 1)
	go func() {
		_, err := c.EnergyPrice(priceWaitContext{waitCtx, waiting})
		waiter <- err
	}()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("second caller did not wait for the outstanding refresh")
	}
	cancel()
	select {
	case err := <-waiter:
		if !tron.HasCode(err, tron.CodeChainTimeout) || !errors.Is(err, context.Canceled) {
			t.Fatalf("waiting EnergyPrice returned %v, want chain.timeout wrapping context.Canceled", err)
		}
	case <-ctx.Done():
		t.Fatal("canceled waiter did not return during the outstanding refresh")
	}

	close(release)
	select {
	case err := <-refresh:
		if err != nil {
			t.Fatalf("original refresh failed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("original refresh did not complete")
	}
	p, err := c.EnergyPrice(ctx)
	if err != nil || p.SunPerEnergy != 420 {
		t.Fatalf("cached EnergyPrice = %+v, %v; want 420 SUN per energy", p, err)
	}
	if n := f.energyPricesCalls.Load(); n != 1 {
		t.Errorf("GetEnergyPrices called %d times, want 1", n)
	}
}
