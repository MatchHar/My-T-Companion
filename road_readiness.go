package main

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/lib/pq"
)

// Cache schema metadata only, never vehicle rows, permissions or HTTP responses.
// Separate slots keep a missing parking dependency from hiding road coverage.
type roadProbeSlot struct {
	mu      sync.Mutex
	pool    *sql.DB
	until   time.Time
	status  string
	pending chan struct{}
}

var roadChecks [2]roadProbeSlot

func (slot *roadProbeSlot) check(ctx context.Context, pool *sql.DB, probe func(context.Context) string) string {
	for {
		if ctx.Err() != nil {
			return "timeout"
		}
		slot.mu.Lock()
		if slot.pool == pool && time.Now().Before(slot.until) {
			result := slot.status
			slot.mu.Unlock()
			return result
		}
		if wait := slot.pending; wait != nil {
			slot.mu.Unlock()
			select {
			case <-ctx.Done():
				return "timeout"
			case <-wait:
				continue
			}
		}
		slot.pending = make(chan struct{})
		slot.mu.Unlock()
		result := probe(ctx)
		slot.mu.Lock()
		if ctx.Err() == nil {
			ttl := 5 * time.Second
			if result == "ready" {
				ttl = 45 * time.Second
			}
			slot.pool, slot.status, slot.until = pool, result, time.Now().Add(ttl)
		}
		close(slot.pending)
		slot.pending = nil
		slot.mu.Unlock()
		return result
	}
}

func roadStatus(ctx context.Context, pool *sql.DB, parking bool) string {
	if !roadHistoryEnabled() {
		return "disabled"
	}
	if pool == nil {
		return "unavailable"
	}
	i := 0
	if parking {
		i = 1
	}
	return roadChecks[i].check(ctx, pool, func(parent context.Context) string { return probeRoadSource(parent, pool, parking) })
}

func probeRoadSource(parent context.Context, database *sql.DB, parking bool) string {
	ctx, cancel := context.WithTimeout(parent, 1200*time.Millisecond)
	defer cancel()
	query := `SELECT current_setting('transaction_read_only') = 'on'
 AND NOT EXISTS (SELECT c.id, d.id, d.car_id, d.start_date, d.distance, p.car_id,
 p.drive_id, p.date, p.id, p.latitude, p.longitude FROM cars c, drives d, positions p LIMIT 0)`
	var args []any
	if parking {
		query = `SELECT current_setting('transaction_read_only') = 'on'
  AND NOT EXISTS (SELECT id FROM cars LIMIT 0)
  AND NOT EXISTS (SELECT * FROM (` + roadParkingSQL + `) AS parking_check LIMIT 0)`
		args = []any{1, nil, nil}
	}
	var ready bool
	err := database.QueryRowContext(ctx, query, args...).Scan(&ready)
	if ctx.Err() != nil {
		return "timeout"
	}
	if err != nil {
		var pg *pq.Error
		if errors.As(err, &pg) {
			switch pg.Code {
			case "42501":
				return "permission_denied"
			case "42P01", "42703", "42804", "42883":
				return "schema_mismatch"
			case "57014":
				return "timeout"
			}
		}
		return "unavailable"
	}
	if !ready {
		return "read_only_required"
	}
	return "ready"
}

func addRoadCapabilities(ctx context.Context, payload map[string]any) {
	if payload == nil {
		return
	}
	// Bound both checks together even if the connection pool is busy.
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	parking := make(chan string, 1)
	go func() { parking <- roadStatus(ctx, db, true) }()
	coverage := roadStatus(ctx, db, false)
	park := <-parking
	payload["road_history_status"] = map[string]string{"coverage": coverage, "parking": park}
	caps, _ := payload["capabilities"].([]string)
	if coverage == "ready" {
		caps = append(caps, roadCoverageCapability)
		payload["road_coverage"] = map[string]any{"supported": true, "cell_m": roadCoverageCellM, "trail_spacing_m": roadCoverageSpacingM, "modes": []string{"unknown"}}
	}
	if park == "ready" {
		caps = append(caps, roadParkingCapability)
	}
	payload["capabilities"] = caps
}
