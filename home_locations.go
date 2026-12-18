package main

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// Only the authenticated owner API exposes this read-only snapshot. Never send
// addresses, coordinates or geofence names to the notification relay.
const homeLocationQuery = `
WITH recent AS (
 SELECT cp.id, cp.car_id, cp.start_date, cp.duration_min, cp.geofence_id, cp.address_id, cp.position_id
 FROM charging_processes cp
 WHERE cp.start_date >= (now() at time zone 'UTC') - interval '90 days'
 AND cp.end_date IS NOT NULL AND cp.charge_energy_added > 0
 ORDER BY cp.start_date DESC,cp.id DESC LIMIT 5000
)
SELECT json_build_object(
 'fences',coalesce((SELECT json_agg(json_build_object('name',g.name,'latitude',g.latitude,'longitude',g.longitude,'radius',g.radius) ORDER BY g.name)
 FROM geofences g WHERE g.radius>0 AND g.latitude BETWEEN -90 AND 90 AND g.longitude BETWEEN -180 AND 180),'[]'),
 'sessions',coalesce((SELECT json_agg(json_build_object('car',r.car_id,'start',extract(epoch FROM r.start_date),'minutes',coalesce(r.duration_min,0),
 'fence',g.name,'address',concat_ws(' ',a.house_number,a.road,a.city),'latitude',p.latitude,'longitude',p.longitude)
 ORDER BY r.start_date DESC,r.id DESC)
 FROM recent r JOIN positions p ON p.id=r.position_id LEFT JOIN geofences g ON g.id=r.geofence_id LEFT JOIN addresses a ON a.id=r.address_id
 WHERE p.latitude BETWEEN -90 AND 90 AND p.longitude BETWEEN -180 AND 180
 AND NOT EXISTS (SELECT 1 FROM charges c WHERE c.charging_process_id=r.id AND
 (c.fast_charger_present IS TRUE OR c.charger_power>25 OR c.fast_charger_type ILIKE '%supercharg%' OR c.fast_charger_brand ILIKE '%supercharg%'))),'[]'))`

func handleHomeLocations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store, private")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !authorized(r) {
		http.Error(w, "Unauthorized", 401)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var data []byte
	if db == nil || db.QueryRowContext(ctx, homeLocationQuery).Scan(&data) != nil || !json.Valid(data) {
		http.Error(w, "locations unavailable", 503)
		return
	}
	writeJSON(w, 200, json.RawMessage(data))
}
