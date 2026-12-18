package main

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRoadCacheIsolationAndFailure(t *testing.T) {
	var slot roadProbeSlot
	var calls atomic.Int32
	ctx := context.Background()
	a, b := new(sql.DB), new(sql.DB)
	probe := func(context.Context) string { calls.Add(1); time.Sleep(time.Millisecond); return "ready" }
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if slot.check(ctx, a, probe) != "ready" {
				t.Error("bad shared status")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("coalescing: %d", calls.Load())
	}
	if slot.check(ctx, b, func(context.Context) string { return "schema_mismatch" }) != "schema_mismatch" {
		t.Fatal("pool contamination")
	}
	if time.Until(slot.until) > 5*time.Second {
		t.Fatal("negative cache")
	}
	slot.until = time.Time{}
	if slot.check(ctx, b, probe) != "ready" || calls.Load() != 2 {
		t.Fatal("stale failure")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if slot.check(canceled, b, probe) != "timeout" {
		t.Fatal("cancellation")
	}
	t.Setenv("MYT_ROAD_HISTORY", "off")
	if roadStatus(ctx, b, false) != "disabled" || roadStatus(ctx, b, true) != "disabled" {
		t.Fatal("override")
	}
}
