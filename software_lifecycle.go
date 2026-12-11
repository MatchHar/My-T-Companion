package main

import (
	"math"
	"sort"
	"strconv"
	"time"
)

// All clocks here are Companion's first/live MQTT receipt, never invented car
// timestamps. The installation log in TeslaMate remains independent evidence.
type softwareUpdateEpisode struct {
	Version              string     `json:"version"`
	FromVersion          string     `json:"from_version,omitempty"`
	FirstObservedAt      *time.Time `json:"first_observed_at,omitempty"`
	DownloadStartedAt    *time.Time `json:"download_started_at,omitempty"`
	DownloadReached100At *time.Time `json:"download_reached_100_at,omitempty"`
	InstallStartedAt     *time.Time `json:"install_started_at,omitempty"`
	InstalledObservedAt  *time.Time `json:"installed_observed_at,omitempty"`
	DownloadPercent      *float64   `json:"download_percent,omitempty"`
	DownloadReceivedAt   *time.Time `json:"download_received_at,omitempty"`
	InstallPercent       *float64   `json:"install_percent,omitempty"`
	InstallReceivedAt    *time.Time `json:"install_received_at,omitempty"`
	Phase                string     `json:"phase,omitempty"`
}

func softwarePercent(raw string) (float64, bool) {
	n, err := strconv.ParseFloat(raw, 64)
	return n, err == nil && !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 0 && n <= 100
}

func (s *carSoftwareState) observeLifecycle(field, value string, at time.Time, retained bool) {
	if retained || at.IsZero() {
		return
	}
	// A reconnect/baseline alone never invents a historical installation time.
	for i := range s.Episodes {
		if field != "version" && field != "software_update" {
			break
		}
		e := &s.Episodes[i]
		if softwareVersionIdentity(s.Version) == e.Version && e.InstalledObservedAt == nil &&
			e.FirstObservedAt != nil && at.After(*e.FirstObservedAt) {
			date := at.UTC()
			e.InstalledObservedAt = &date
			e.Phase = "completed"
		}
	}
	newer, known := softwareVersionIsNewer(s.UpdateVersion, s.Version)
	if !s.UpdateAvailable || !known || !newer || s.UpdateAvailabilityStatus != "available" {
		return
	}
	// Unrelated display-name/presence traffic cannot create an update episode.
	switch field {
	case "version", "software_update", "update_available", "update_version", "download_perc", "install_perc", "state":
	default:
		return
	}
	target := softwareVersionIdentity(s.UpdateVersion)
	index := -1
	for i := range s.Episodes {
		if s.Episodes[i].Version == target {
			index = i
			break
		}
	}
	if index < 0 {
		date := at.UTC()
		s.Episodes = append(s.Episodes, softwareUpdateEpisode{Version: target, FromVersion: softwareVersionIdentity(s.Version), FirstObservedAt: &date})
		index = len(s.Episodes) - 1
	}
	e := &s.Episodes[index]
	if e.InstalledObservedAt != nil {
		return
	}
	date := at.UTC()
	switch field {
	case "download_perc":
		n, valid := softwarePercent(value)
		if !valid || (e.DownloadReceivedAt != nil && at.Before(*e.DownloadReceivedAt)) {
			return
		}
		e.DownloadPercent, e.DownloadReceivedAt = &n, &date
		if n < 100 {
			// Multiple packages may each run 0→100. A new round invalidates the old
			// 100% milestone; do not impose an artificial monotonic maximum.
			e.DownloadReached100At = nil
			if n > 0 && e.Phase != "installing" {
				e.Phase = "downloading"
			}
			if n > 0 && e.DownloadStartedAt == nil {
				e.DownloadStartedAt = &date
			}
		} else {
			e.DownloadReached100At = &date
		}
	case "install_perc":
		n, valid := softwarePercent(value)
		if !valid || (e.InstallReceivedAt != nil && at.Before(*e.InstallReceivedAt)) {
			return
		}
		e.InstallPercent, e.InstallReceivedAt = &n, &date
		// A small nonzero install placeholder is not phase evidence.
	case "state":
		if value == "updating" {
			e.Phase = "installing"
			if e.InstallStartedAt == nil {
				e.InstallStartedAt = &date
			}
		} else if value == "online" && e.Phase == "installing" {
			e.Phase = "unconfirmed"
		}
	}
	if len(s.Episodes) > 64 {
		sort.SliceStable(s.Episodes, func(i, j int) bool { return s.Episodes[i].Version != target && s.Episodes[j].Version == target })
		s.Episodes = append([]softwareUpdateEpisode(nil), s.Episodes[len(s.Episodes)-64:]...)
	}
}

func softwareObservationPayload(carID int, state carSoftwareState) map[string]any {
	// Receipt diagnostics are copied before export and are explicitly not car
	// sample times. Bind each percent to its episode before exposing it.
	out := map[string]any{"car_id": carID, "source": "teslamate_mqtt", "current_version": state.Version,
		"target_version": state.UpdateVersion, "history": state.Episodes}
	runtime := mqttSourceRuntime.Load()
	connected := false
	fields := map[string]mqttFieldReceipt{}
	if runtime != nil {
		runtime.mu.RLock()
		c := runtime.connections["software"]
		connected = c.Connected && runtime.cars[carID] && mqttFleetSnapshotUsable(runtime.lastFleetSuccess, time.Now())
		if receipt := runtime.receipts[carID]; receipt != nil {
			for key, v := range receipt.Fields {
				if v.ConnectionEpoch == c.Epoch {
					fields[key] = v
				}
			}
		}
		runtime.mu.RUnlock()
	}
	out["connected"] = connected
	for _, e := range state.Episodes {
		if e.Version != softwareVersionIdentity(state.UpdateVersion) || e.InstalledObservedAt != nil {
			continue
		}
		phase := e.Phase
		if phase == "installing" {
			r, ok := fields["software.state"]
			if !connected || !ok || r.Retained || r.ValueStatus != "known" {
				phase = "unconfirmed" // persisted phase is history after reconnect
			}
		}
		out["phase"] = phase
		for _, p := range []struct {
			key, field string
			percent    *float64
			at         *time.Time
		}{
			{"download", "download_perc", e.DownloadPercent, e.DownloadReceivedAt},
			{"install", "install_perc", e.InstallPercent, e.InstallReceivedAt},
		} {
			if p.percent == nil || p.at == nil {
				continue
			}
			r, ok := fields["software."+p.field]
			live := connected && ok && r.ValueStatus == "known" && !r.Retained && r.ReceivedAt.Equal(*p.at)
			out[p.key] = map[string]any{"percent": *p.percent, "received_at": *p.at, "current_connection": live}
		}
	}
	return out
}
