package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestChargingTargetProvenance(t *testing.T) {
	m := &chargingNotificationMonitor{}
	for _, limit := range []int{-1, 0, 75, 100, 101} {
		state := carChargingState{StartBatteryLevel: 22}
		if limit != -1 {
			state.ChargeLimitSOC = &limit
		}
		event := m.makeEventLocked(1, &state, "charging_updated", time.Now())
		raw, err := json.Marshal(event)
		var decoded struct {
			Known *bool `json:"target_level_known"`
		}
		if err != nil || json.Unmarshal(raw, &decoded) != nil || decoded.Known == nil || *decoded.Known != (limit > 0 && limit <= 100) || (*decoded.Known && event.TargetLevel != limit) {
			t.Fatalf("wrong limit provenance for %d", limit)
		}
	}
}
