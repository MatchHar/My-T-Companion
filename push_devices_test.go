package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func deviceIsolationRegistry(t *testing.T) (*pushSubscriberRegistry, []pushPairRequest) {
	t.Helper()
	t.Setenv("PUSH_STATE_PATH", filepath.Join(t.TempDir(), "software-notifications.json"))
	reg := newPushSubscriberRegistry()
	on, off := true, false
	requests := []pushPairRequest{}
	for _, name := range []string{"Phone A", "Phone B", "Phone C"} {
		id, secret, url := testInstallation()
		alias := name
		req := pushPairRequest{InstallationID: id, RelaySecret: secret, RelayURL: url, DeviceName: &alias,
			SoftwareUpdate: &off, ChargingLiveActivity: &on, NavigationLiveActivity: &off, LowBattery: &on}
		if _, err := reg.upsert(req); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, req)
	}
	return reg, requests
}

func TestMultiplePhonesJoinReplacePauseAndUnknownDeleteAreIsolated(t *testing.T) {
	reg, requests := deviceIsolationRegistry(t)
	a, b := requests[0], requests[1]
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	reg.store.Outbox = []queuedPush{{ID: "A", InstallationID: a.InstallationID, ExpiresAt: expires}, {ID: "B", InstallationID: b.InstallationID, ExpiresAt: expires}}
	reg.store.LiveActivitySessions = map[string]string{a.InstallationID + ":session": "charging", b.InstallationID + ":session": "navigation"}
	otherBefore, _ := json.Marshal(reg.store.Subscribers[1:])
	a.Mode = "replace"
	off := false
	a.ChargingLiveActivity = &off
	if _, err := reg.upsert(a); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.pause(a.InstallationID); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.unsubscribe(""); err == nil {
		t.Fatal("an unidentified old client must never delete another phone, even when alone")
	}
	otherAfter, _ := json.Marshal(reg.store.Subscribers[1:])
	if !bytes.Equal(otherBefore, otherAfter) {
		t.Fatal("other phones changed")
	}
	if len(reg.store.Outbox) != 1 || reg.store.Outbox[0].InstallationID != b.InstallationID || len(reg.store.LiveActivitySessions) != 1 {
		t.Fatal("another phone's pending data changed")
	}
	if reg.snapshot(a.InstallationID)["pending_deliveries"] != 0 || reg.snapshot(b.InstallationID)["pending_deliveries"] != 1 {
		t.Fatal("pending count must be device scoped")
	}
}

func TestDeviceManagementListsNoSecretsAndOnlyRemovesConfirmedTarget(t *testing.T) {
	reg, requests := deviceIsolationRegistry(t)
	a, b, c := requests[0], requests[1], requests[2]
	doc := reg.devices(a.InstallationID)
	data, _ := json.Marshal(doc)
	for _, req := range requests {
		if bytes.Contains(data, []byte(req.RelaySecret)) || bytes.Contains(data, []byte(req.RelayURL)) {
			t.Fatal("device list exposed pairing secret or relay endpoint")
		}
	}
	if !bytes.Contains(data, []byte("Phone B")) {
		t.Fatal("friendly alias missing")
	}
	bRevision := pushDeviceRevision(reg.store.Subscribers[1])
	before, _ := json.Marshal(reg.store)
	if err := reg.removeDevice(b.InstallationID, "stale"); err == nil {
		t.Fatal("stale confirmation accepted")
	}
	after, _ := json.Marshal(reg.store)
	if !bytes.Equal(before, after) {
		t.Fatal("stale confirmation modified registry")
	}
	if err := reg.removeDevice(b.InstallationID, bRevision); err != nil {
		t.Fatal(err)
	}
	if reg.snapshot(b.InstallationID)["known"] != false || reg.snapshot(a.InstallationID)["known"] != true || reg.snapshot(c.InstallationID)["known"] != true {
		t.Fatal("removal affected another device")
	}
}

func TestDeviceRemovalSaveFailureRollsBackAllInstallations(t *testing.T) {
	reg, requests := deviceIsolationRegistry(t)
	before, _ := json.Marshal(reg.store)
	blocked := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocked, []byte("x"), 0600)
	reg.path = filepath.Join(blocked, "cannot-write.json")
	if err := reg.removeDevice(requests[1].InstallationID, pushDeviceRevision(reg.store.Subscribers[1])); err == nil {
		t.Fatal("expected disk failure")
	}
	after, _ := json.Marshal(reg.store)
	if !bytes.Equal(before, after) {
		t.Fatal("save failure changed devices in memory")
	}
}

func TestDeviceRemovalRouteRequiresExplicitTargetConfirmationAndRevision(t *testing.T) {
	reg, requests := deviceIsolationRegistry(t)
	old := pushRegistry
	pushRegistry = reg
	defer func() { pushRegistry = old }()
	// Existing API authentication is required before management, not an iCloud label.
	previousToken := apiToken
	apiToken = "unit-test-device-admin"
	defer func() { apiToken = previousToken }()
	unauthorized := httptest.NewRecorder()
	handlePushDevices(unauthorized, httptest.NewRequest(http.MethodGet, "/api/v1/notifications/devices", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatal("management must require server authentication")
	}
	for _, body := range []string{`{}`, `{"target_installation_id":"` + requests[1].InstallationID + `"}`, `{"target_installation_id":"` + requests[0].InstallationID + `","confirm_remove":true}`} {
		req := httptest.NewRequest(http.MethodDelete, "/api/v1/notifications/devices", strings.NewReader(body))
		req.Header.Set("X-My-T-Installation", requests[0].InstallationID)
		req.Header.Set("Authorization", "Bearer "+apiToken)
		response := httptest.NewRecorder()
		handlePushDevices(response, req)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("expected explicit confirmation failure, got %d", response.Code)
		}
		if len(reg.store.Subscribers) != 3 {
			t.Fatal("invalid request altered device list")
		}
	}
	body := `{"target_installation_id":"` + requests[1].InstallationID + `","confirm_remove":true,"revision":"` + pushDeviceRevision(reg.store.Subscribers[1]) + `"}`
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/notifications/devices", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+apiToken)
	req.Header.Set("X-My-T-Installation", requests[0].InstallationID)
	response := httptest.NewRecorder()
	handlePushDevices(response, req)
	if response.Code != http.StatusOK || len(reg.store.Subscribers) != 2 || reg.snapshot(requests[2].InstallationID)["known"] != true {
		t.Fatalf("explicit removal failed: status %d", response.Code)
	}
}

func TestPushDeviceNameAndRevisionValidation(t *testing.T) {
	if validPushDeviceName("bad\nname") || validPushDeviceName(strings.Repeat("a", 41)) || !validPushDeviceName("家中 iPhone") {
		t.Fatal("name bounds failed")
	}
	reg, _ := deviceIsolationRegistry(t)
	sub := reg.store.Subscribers[0]
	first := pushDeviceRevision(sub)
	sub.LastSeenAt = time.Now().String()
	if pushDeviceRevision(sub) != first {
		t.Fatal("heartbeat invalidated confirmation")
	}
	sub.NavigationLiveActivity = !sub.NavigationLiveActivity
	if pushDeviceRevision(sub) == first {
		t.Fatal("changed settings did not invalidate confirmation")
	}
}

func TestUnidentifiedUnpairCannotRemoveTheOnlyRemainingPhone(t *testing.T) {
	reg, reqs := deviceIsolationRegistry(t)
	reg.unsubscribe(reqs[1].InstallationID)
	reg.unsubscribe(reqs[2].InstallationID)
	before, _ := json.Marshal(reg.store)
	if _, err := reg.unsubscribe(""); err == nil || err.Error() != "need_installation_id" {
		t.Fatal("legacy unidentified unpair must be rejected")
	}
	after, _ := json.Marshal(reg.store)
	if !bytes.Equal(before, after) {
		t.Fatal("only remaining phone changed")
	}
}

func TestPairRouteRejectsCrossPhoneBodyAndUpdatesPausedDeviceAlias(t *testing.T) {
	reg, reqs := deviceIsolationRegistry(t)
	oldRegistry, oldToken := pushRegistry, apiToken
	pushRegistry = reg
	apiToken = "unit-test-device-admin"
	defer func() { pushRegistry = oldRegistry; apiToken = oldToken }()
	call := func(actor string, body pushPairRequest) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		request := httptest.NewRequest(http.MethodPost, "/api/v1/notifications/software-update/pair", bytes.NewReader(data))
		request.Header.Set("Authorization", "Bearer "+apiToken)
		request.Header.Set("X-My-T-Installation", actor)
		response := httptest.NewRecorder()
		handleSoftwareNotificationPair(response, request)
		return response
	}
	before, _ := json.Marshal(reg.store)
	if response := call(reqs[0].InstallationID, reqs[1]); response.Code != http.StatusBadRequest {
		t.Fatal("cross-phone body accepted")
	}
	after, _ := json.Marshal(reg.store)
	if !bytes.Equal(before, after) {
		t.Fatal("mismatched body changed devices")
	}
	renamed := "Old phone"
	body := reqs[0]
	body.Status = "paused"
	body.DeviceName = &renamed
	if response := call(body.InstallationID, body); response.Code != http.StatusOK {
		t.Fatalf("paused rename failed: %d", response.Code)
	}
	if reg.store.Subscribers[0].DeviceName != renamed || reg.store.Subscribers[0].Status != pushStatusPaused || reg.store.Subscribers[1].Status != pushStatusActive {
		t.Fatal("paused rename changed unrelated device or lost alias")
	}
}
