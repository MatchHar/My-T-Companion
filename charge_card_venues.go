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

// The plug (for example Combo) and network (Tesla) are separate signals.
// Resolve all fields before considering generic fast charging.
func (s chargingDatabaseSnapshot) chargerClass() string {
	class, _ := s.chargerEvidence()
	return class
}

// A fast plug establishes public charging, but not the operator.
func (s chargingDatabaseSnapshot) chargerEvidence() (class string, namedNetwork bool) {
	public := s.fast
	for _, value := range []string{s.kind, s.brand} {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "tesla", "teslasupercharger", "supercharger":
			return "supercharger", true
		case "chargepoint", "electrify america", "evgo", "ionity":
			public, namedNetwork = true, true
		case "ccs", "combo", "chademo":
			public = true
		}
	}
	if public {
		return "other", namedNetwork
	}
	return "", false
}

func (p *chargeNoticePreferences) cardVenue(s chargingDatabaseSnapshot) string {
	n := noticeSample{fence: strings.TrimSpace(s.fence), lat: s.lat, lon: s.lon, charger: s.chargerClass()}
	// Unknown-location preferences for alerts cannot opt in to a lock-screen card.
	rules := *p
	rules.Unknown = ""
	switch rules.location(n) {
	case "supercharger":
		return "supercharger"
	case "home":
		return "home"
	}
	return n.charger
}

func noticeCharger(s chargingDatabaseSnapshot, start, now time.Time) (class string, provisional bool) {
	if start.IsZero() || start.After(now) || !chargingSnapshotFresh(s, now) ||
		s.LastSampleAt.Before(start.Add(-time.Minute)) || s.StartedAt.After(now) ||
		s.LastSampleAt.Before(s.StartedAt.Add(-2*time.Minute)) {
		return "", false
	}
	class, named := s.chargerEvidence()
	return class, class == "other" && !named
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

// Track only starts skipped by a venue decision. A different installation
// may already have started its card, making subsequent car events updates.
type deferredCardKey struct {
	car                  int
	installation, source string
}

func (m *chargingNotificationMonitor) cardEventLocked(sub pushSubscriber, event chargingLiveActivityEvent, now time.Time) (chargingLiveActivityEvent, bool) {
	if event.Type == "charging_ended" {
		return event, true
	}
	key := deferredCardKey{event.CarID, sub.InstallationID, sub.SourceID}
	eligible := m.cardAllowedLocked(sub, event.CarID, now)
	if sub.ChargeNotices != nil && sub.ChargeNotices.Cards != nil {
		s := m.databaseObservations[event.CarID]
		event.CardVenue = sub.ChargeNotices.cardVenue(s)
		cards := sub.ChargeNotices.Cards
		// A generic fast plug alone may still turn out to be a Tesla site.
		// Avoid starting a public-only card until the initial grace period ends.
		if event.CardVenue == "other" && !cards.Supercharger && now.Sub(s.StartedAt) < chargeNetworkGrace {
			if _, named := s.chargerEvidence(); !named {
				eligible = false
			}
		}
		if !eligible && event.Type == "charging_started" && event.SessionID != "" {
			if m.deferredCards == nil {
				m.deferredCards = make(map[deferredCardKey]string)
			}
			m.deferredCards[key] = event.SessionID
		}
	}
	if eligible && event.Type == "charging_updated" && event.SessionID != "" && m.deferredCards[key] == event.SessionID {
		event.Type = "charging_started"
	}
	return event, eligible
}

func (m *chargingNotificationMonitor) acknowledgeCardStartLocked(sub pushSubscriber, event chargingLiveActivityEvent, outcome pushDeliveryOutcome) {
	if event.Type != "charging_started" || (outcome != pushDeliveryAPNsAccepted && outcome != pushDeliveryQueued && outcome != pushDeliveryAwaitingToken) {
		return
	}
	key := deferredCardKey{event.CarID, sub.InstallationID, sub.SourceID}
	if m.deferredCards[key] == event.SessionID {
		delete(m.deferredCards, key)
	}
}
