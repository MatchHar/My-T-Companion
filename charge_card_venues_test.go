package main

import (
	"testing"
	"time"
)

func TestCardVenueIsolation(t *testing.T) {
	now := time.Now().UTC()
	lat, lon := 43.1, -79.2
	s := chargingDatabaseSnapshot{CarID: 1, ProcessID: 7, StartedAt: now, LastSampleAt: &now, CheckedAt: now, lat: &lat, lon: &lon}
	m := chargingNotificationMonitor{databaseObservations: map[int]chargingDatabaseSnapshot{}, store: chargingNotificationStore{Cars: map[int]carChargingState{1: {DatabaseProcessID: 7, DatabaseStartedAt: now.Format(time.RFC3339Nano)}}}}
	a := pushSubscriber{ChargeNotices: &chargeNoticePreferences{Cards: &chargeCardRules{Supercharger: true, Other: true}, Places: []chargePoint{{Latitude: lat, Longitude: lon}}, Unknown: "other"}}
	b := pushSubscriber{ChargeNotices: &chargeNoticePreferences{Cards: &chargeCardRules{Home: true}, Fences: []string{"Home"}}}
	check := func(x, y bool) {
		t.Helper()
		m.databaseObservations[1] = s
		if m.cardAllowedLocked(a, 1, now) != x || m.cardAllowedLocked(b, 1, now) != y {
			t.Fatalf("wanted %v %v", x, y)
		}
	}
	s.fence = "Home"
	check(false, true)
	if !m.venueBecameAllowedLocked(1, a.ChargeNotices, b.ChargeNotices) || m.venueBecameAllowedLocked(1, b.ChargeNotices, b.ChargeNotices) {
		t.Fatal("unexpected replay")
	}
	s.kind = "Tesla"
	check(true, false)
	s.kind = ""
	s.fence = ""
	s.lat = nil
	s.lon = nil
	check(false, false)
	s.fast = true
	check(true, false)
	s.ProcessID = 8
	check(false, false)
	s.ProcessID = 7
	s.CheckedAt = now.Add(-time.Hour)
	check(false, false)
	if !m.cardAllowedLocked(pushSubscriber{}, 1, now) {
		t.Fatal("legacy")
	}
}
