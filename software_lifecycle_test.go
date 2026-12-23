package main

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSoftwareLifecyclePersistsPhasesAndDoesNotInventTimes(t *testing.T) {
	at := time.Date(2026, 12, 10, 19, 0, 0, 0, time.UTC)
	s := carSoftwareState{Version: "2026.38.5.13", UpdateVersion: "2026.38.6.13", UpdateAvailable: true, UpdateAvailabilityStatus: "available"}
	s.observeLifecycle("software_update", "", at, true)
	if len(s.Episodes) != 0 {
		t.Fatal("retained baseline dated a new update")
	}
	s.observeLifecycle("download_perc", "0", at, false)
	if s.Episodes[0].Phase != "" || s.Episodes[0].DownloadStartedAt != nil {
		t.Fatal("zero placeholder started a download")
	}
	s.observeLifecycle("download_perc", "10.5", at, false)
	s.observeLifecycle("install_perc", "4", at.Add(time.Minute), false)
	e := s.Episodes[0]
	if e.Phase != "downloading" || e.InstallStartedAt != nil || *e.DownloadPercent != 10.5 {
		t.Fatal("placeholder or decimal mishandled")
	}
	s.observeLifecycle("download_perc", "100", at.Add(2*time.Minute), false)
	s.observeLifecycle("download_perc", "12.5", at.Add(3*time.Minute), false)
	if s.Episodes[0].DownloadReached100At != nil {
		t.Fatal("new download round retained completion")
	}
	s.observeLifecycle("state", "updating", at.Add(4*time.Minute), false)
	s.observeLifecycle("install_perc", "60", at.Add(5*time.Minute), false)
	s.observeLifecycle("install_perc", "4", at.Add(time.Minute), false)
	if *s.Episodes[0].InstallPercent != 60 || s.Episodes[0].InstallStartedAt == nil {
		t.Fatal("old progress replaced new phase")
	}
	s.observeLifecycle("install_perc", "100", at.Add(6*time.Minute), false)
	if s.Episodes[0].InstalledObservedAt != nil {
		t.Fatal("100% fabricated completion")
	}
	data, _ := json.Marshal(s)
	var restored carSoftwareState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	restored.Version = "2026.38.6.13"
	restored.observeLifecycle("version", restored.Version, at.Add(7*time.Minute), true)
	if restored.Episodes[0].InstalledObservedAt != nil {
		t.Fatal("reconnect fabricated completed time")
	}
	restored.observeLifecycle("display_name", "car", at.Add(7*time.Minute), false)
	if restored.Episodes[0].InstalledObservedAt != nil {
		t.Fatal("unrelated traffic dated retained firmware")
	}
	restored.observeLifecycle("version", restored.Version, at.Add(8*time.Minute), false)
	if restored.Episodes[0].InstalledObservedAt == nil || restored.Episodes[0].Phase != "completed" {
		t.Fatal("real installed firmware did not close episode")
	}
}
func TestSoftwareLifecycleNumericProgressAndIsolation(t *testing.T) {
	for _, raw := range []string{"0", "10.5", "60.0", "1e1", "100"} {
		if _, ok := softwarePercent(raw); !ok {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{"NaN", "Infinity", "-1", "100.1", "", "unknown"} {
		if _, ok := softwarePercent(raw); ok {
			t.Fatal(raw)
		}
	}
	s := carSoftwareState{Version: "2026.1", UpdateVersion: "2026.2", UpdateAvailable: true, UpdateAvailabilityStatus: "unconfirmed"}
	s.observeLifecycle("download_perc", "60", time.Now(), false)
	if len(s.Episodes) != 0 {
		t.Fatal("unconfirmed target borrowed progress")
	}
}

func TestSoftwareLifecycleWireUsesSameReceiptClockAndDropsReconnectFreshness(t *testing.T) {
	installMQTTTestRuntime(t, map[int]bool{1: true})
	epoch := beginMQTTConnection("software")
	recordMQTTConnection("software", true, epoch)
	m, _ := softwareTestMonitor(t)
	m.handleMQTTMessage(nil, friendMQTTTestMessage{topic: "teslamate/cars/1/software_update", payload: []byte(`{"installed_version":"2026.1","latest_version":"2026.2"}`), retained: true})
	m.handleMQTTMessage(nil, friendMQTTTestMessage{topic: "teslamate/cars/1/state", payload: []byte("updating")})
	m.handleMQTTMessage(nil, friendMQTTTestMessage{topic: "teslamate/cars/1/install_perc", payload: []byte("60.5")})
	wire := softwareObservationPayload(1, m.carState(1))
	progress, ok := wire["install"].(map[string]any)
	if !ok || progress["current_connection"] != true || progress["percent"] != 60.5 {
		t.Fatalf("fresh wire incorrectly stale: %#v", wire)
	}
	recordMQTTConnection("software", false)
	if softwareObservationPayload(1, m.carState(1))["install"].(map[string]any)["current_connection"] != false {
		t.Fatal("disconnected progress claimed live")
	}
	beginMQTTConnection("software")
	recordMQTTConnection("software", true)
	m.handleMQTTMessage(nil, friendMQTTTestMessage{topic: "teslamate/cars/1/install_perc", payload: []byte("60.5"), retained: true})
	if softwareObservationPayload(1, m.carState(1))["install"].(map[string]any)["current_connection"] != false {
		t.Fatal("retained replay advanced source clock")
	}
	if softwareObservationPayload(1, m.carState(1))["phase"] != "unconfirmed" {
		t.Fatal("persisted installation phase revived on reconnect")
	}
}

func TestTeslaMate460InstallPolls(t *testing.T) {
	s := carSoftwareState{Version: "2026.38.5.13", UpdateVersion: "2026.38.6.13", UpdateAvailable: true, UpdateAvailabilityStatus: "available"}
	at := time.Now().UTC()
	s.observeLifecycle("state", "updating", at, false)
	for i, v := range []string{"10", "60", "80"} {
		date := at.Add(time.Duration(i+1) * time.Minute)
		s.observeLifecycle("install_perc", v, date, false)
		e := s.Episodes[0]
		if e.Phase != "installing" || *e.InstallPercent != []float64{10, 60, 80}[i] || !e.InstallReceivedAt.Equal(date) || !e.InstallStartedAt.Equal(at) || e.InstalledObservedAt != nil {
			t.Fatal(e)
		}
	}
}
