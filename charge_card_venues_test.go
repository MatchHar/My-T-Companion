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

func TestVenueAgreementAcrossEvidenceAndStaleSession(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		kind, brand, want string
		fast              bool
	}{
		{"Combo", "Tesla", "supercharger", true}, {"Combo", " TESLA ", "supercharger", false},
		{"<invalid>", "<invalid>", "", false}, {"MCSingleWireCAN", "", "", false},
		{"", "Ionity", "other", true}, {"Combo", "", "other", true},
	} {
		s := chargingDatabaseSnapshot{ProcessID: 1, StartedAt: now.Add(-time.Minute), CheckedAt: now, LastSampleAt: &now, kind: tc.kind, brand: tc.brand, fast: tc.fast}
		p := chargeNoticePreferences{Unknown: "off"}
		if got, _ := noticeCharger(s, s.StartedAt, now); got != tc.want || p.cardVenue(s) != tc.want {
			t.Errorf("%+v: %q %q", tc, got, p.cardVenue(s))
		}
		s.EndedAt = &now
		if got, _ := noticeCharger(s, s.StartedAt, now); got != "" {
			t.Fatal("ended session")
		}
		s.EndedAt = nil
		stale := now.Add(-24 * time.Hour)
		s.LastSampleAt = &stale
		if got, _ := noticeCharger(s, s.StartedAt, now); got != "" {
			t.Fatal("stale session")
		}
	}
}

func TestServiceHealthNoCredentialsOrFalseAcceptance(t *testing.T) {
	m := &chargingNotificationMonitor{enabled: true, connected: true}
	h := readServiceHealth(t.Context(), nil, 1, m)
	if h.Database != "unavailable" || h.StaleOpen != nil || h.MQTT != "connected" || h.ChargingPush != "unverified" {
		t.Fatal(h)
	}
	now := time.Now().Add(-time.Minute)
	m.lastEventAt = &now
	if readServiceHealth(t.Context(), nil, 1, m).ChargingPush != "recent_acceptance" {
		t.Fatal("missing acceptance")
	}
	m.lastError = "private transport detail"
	m.connected = false
	h = readServiceHealth(t.Context(), nil, 1, m)
	if h.MQTT != "disconnected" || h.ChargingPush != "error" {
		t.Fatal(h)
	}
}

func TestTwoPhoneDeferredChargeCardStart(t *testing.T) {
	t0 := time.Now().UTC()
	s := chargingDatabaseSnapshot{CarID: 1, ProcessID: 7, StartedAt: t0, LastSampleAt: &t0, CheckedAt: t0, kind: "Combo", fast: true}
	m := chargingNotificationMonitor{databaseObservations: map[int]chargingDatabaseSnapshot{1: s}, store: chargingNotificationStore{Cars: map[int]carChargingState{1: {DatabaseProcessID: 7, DatabaseStartedAt: t0.Format(time.RFC3339Nano)}}}}
	phone := func(id string, super, other bool) pushSubscriber {
		return pushSubscriber{InstallationID: id, SourceID: "server", ChargeNotices: &chargeNoticePreferences{Cards: &chargeCardRules{Supercharger: super, Other: other}}}
	}
	a, b, c := phone("both", true, true), phone("tesla", true, false), phone("public", false, true)
	e := chargingLiveActivityEvent{CarID: 1, Type: "charging_started", SessionID: "session"}
	check := func(sub pushSubscriber, want string) chargingLiveActivityEvent {
		t.Helper()
		x, ok := m.cardEventLocked(sub, e, t0.Add(32*time.Second))
		if ok != (want != "") || ok && x.Type != want {
			t.Fatalf("%s: got %v/%s want %s", sub.InstallationID, ok, x.Type, want)
		}
		return x
	}
	check(a, "charging_started")
	check(b, "")
	check(c, "")
	e.Type = "charging_updated"
	s.brand = "Tesla"
	m.databaseObservations[1] = s
	check(a, "charging_updated")
	check(c, "")
	x := check(b, "charging_started")
	m.acknowledgeCardStartLocked(b, x, pushDeliveryFailed)
	x = check(b, "charging_started")
	m.acknowledgeCardStartLocked(b, x, pushDeliveryQueued)
	check(b, "charging_updated")
	e.Type = "charging_ended"
	check(c, "charging_ended")
	e.Type = "charging_updated"
	s.brand = "Ionity"
	m.databaseObservations[1] = s
	changed := c
	changed.SourceID = "elsewhere"
	check(changed, "charging_updated")
	e.SessionID = "next"
	check(c, "charging_updated")
}
