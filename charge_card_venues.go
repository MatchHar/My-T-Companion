package main

import (
	"strings"
	"time"
)

// Only classify the same active process. Coordinates stay on Companion.
// Existing clients with no policy retain the legacy category switch.
func (m *chargingNotificationMonitor) cardAllowedLocked(sub pushSubscriber, id int, now time.Time) bool {
	p := sub.ChargeNotices
	if p == nil || p.Cards == nil {
		return true
	}
	s := m.databaseObservations[id]
	state := m.store.Cars[id]
	if !chargingSnapshotFresh(s, now) || s.ProcessID != state.DatabaseProcessID || state.DatabaseStartedAt != s.StartedAt.Format(time.RFC3339Nano) {
		return false
	}
	switch p.cardVenue(s) {
	case "supercharger":
		return p.Cards.Supercharger
	case "home":
		return p.Cards.Home
	case "other":
		return p.Cards.Other
	}
	return false
}

func (p *chargeNoticePreferences) cardVenue(s chargingDatabaseSnapshot) string {
	n := noticeSample{fence: strings.TrimSpace(s.fence), lat: s.lat, lon: s.lon}
	public := s.fast
	for _, kind := range []string{s.kind, s.brand} {
		switch strings.ToLower(strings.TrimSpace(kind)) {
		case "tesla", "teslasupercharger", "supercharger":
			n.charger = "supercharger"
		case "ccs", "combo", "chademo", "chargepoint", "electrify america", "evgo", "ionity":
			public = true
		}
	}
	// Alert-specific fallback and quiet hours must never opt a phone into a card.
	rules := *p
	rules.Unknown = ""
	switch rules.location(n) {
	case "supercharger":
		return "supercharger"
	case "home":
		return "home"
	}
	if public {
		return "other"
	}
	return ""
}

// Private snapshot only; unlike the public device list it includes home rules.
// Stored preferences are replaced as a unit on registration.
func (r *pushSubscriberRegistry) cardPreferencesForInstallation(id string) *chargeNoticePreferences {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := r.indexLocked(id); i >= 0 {
		return r.store.Subscribers[i].ChargeNotices
	}
	return nil
}

// Called with the monitor lock by replayActiveStartsMatching. A change to
// another venue must not repeat a start for an already allowed activity.
func (m *chargingNotificationMonitor) venueBecameAllowedLocked(id int, before, after *chargeNoticePreferences) bool {
	if before == nil || before.Cards == nil || after == nil || after.Cards == nil {
		return false
	}
	now := time.Now().UTC()
	return !m.cardAllowedLocked(pushSubscriber{ChargeNotices: before}, id, now) && m.cardAllowedLocked(pushSubscriber{ChargeNotices: after}, id, now)
}
