package main

import (
	"context"
	"database/sql"
	"time"
)

// Available only on the authenticated, explicitly requested diagnostics read.
// No relay traffic, secret-bearing errors, device identifiers or vehicle commands.
type serviceHealth struct {
	Database     string `json:"database"`
	MQTT         string `json:"mqtt"`
	ChargingPush string `json:"charging_push"`
	StaleOpen    *int   `json:"superseded_charges,omitempty"`
}

func readServiceHealth(ctx context.Context, database *sql.DB, carID int, monitor *chargingNotificationMonitor) serviceHealth {
	h := serviceHealth{Database: "unavailable", MQTT: "unknown", ChargingPush: "disabled"}
	if monitor != nil {
		monitor.mu.Lock()
		if monitor.enabled {
			h.MQTT = "disconnected"
			if monitor.connected {
				h.MQTT = "connected"
			}
			h.ChargingPush = "unverified"
			switch {
			case monitor.lastError != "":
				h.ChargingPush = "error"
			case monitor.lastEventAt != nil && time.Since(*monitor.lastEventAt) >= 0 && time.Since(*monitor.lastEventAt) < 24*time.Hour:
				h.ChargingPush = "recent_acceptance"
			}
		}
		monitor.mu.Unlock()
	}
	if database == nil || carID <= 0 {
		return h
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var count int
	err := database.QueryRowContext(ctx, `SELECT count(cp.id) FROM cars c JOIN car_settings cs ON cs.id=c.settings_id
 LEFT JOIN charging_processes cp ON cp.car_id=c.id AND cp.end_date IS NULL
 AND EXISTS (SELECT 1 FROM charging_processes newer WHERE newer.car_id=c.id AND newer.start_date>cp.start_date AND newer.start_date<=now() AT TIME ZONE 'UTC')
 WHERE c.id=$1 AND cs.enabled IS TRUE GROUP BY c.id`, carID).Scan(&count)
	if err == nil {
		h.Database = "ready"
		h.StaleOpen = &count
	}
	return h
}
