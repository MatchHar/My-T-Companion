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

func TestRemovedDeviceCannotSilentlyRejoinAfterRestart(t *testing.T) {
	r, requests := deviceIsolationRegistry(t)
	a, b, c := requests[0], requests[1], requests[2]
	if err := r.removeDevice(b.InstallationID, pushDeviceRevision(r.store.Subscribers[1])); err != nil {
		t.Fatal(err)
	}
	r = newPushSubscriberRegistry()
	result, err := r.upsert(b)
	if err == nil || result["error"] != "device_removed" {
		t.Fatal("heartbeat restored removed phone")
	}
	for _, q := range []pushPairRequest{a, c} {
		if _, err := r.upsert(q); err != nil {
			t.Fatal(err)
		}
	}
	b.Rejoin = result["revision"].(string)
	if _, err := r.upsert(b); err != nil {
		t.Fatal(err)
	}
	if err := r.removeDevice(b.InstallationID, pushDeviceRevision(r.store.Subscribers[2])); err != nil {
		t.Fatal(err)
	}
	if _, err := r.upsert(b); err == nil {
		t.Fatal("stale manual rejoin restored removed phone")
	}
}
func TestIndependentChargeNoticePairing(t *testing.T) {
	r, requests := deviceIsolationRegistry(t)
	a, b := requests[0], requests[1]
	off := false
	a.ChargingLiveActivity = &off
	a.ChargeNotices = &chargeNoticePreferences{Enabled: true, Unknown: "other", Zone: "UTC", Excluded: []int{2}, Home: chargeNoticeRules{Complete: true}}
	if _, err := r.upsert(a); err != nil {
		t.Fatal(err)
	}
	r = newPushSubscriberRegistry()
	subs := r.matching(1, func(s pushSubscriber) bool { return subscriberWantsPushFeature(s, 1, "charge_notices") })
	if len(subs) != 1 || subs[0].InstallationID != a.InstallationID || subs[0].wantsChargingLiveActivity(1) || subs[0].ChargeNotices.applies(2) {
		t.Fatal("wrong recipient")
	}
	if !subs[0].ChargeNotices.eligible([]byte(`{"car_id":1,"notice":"complete","place":"home"}`), time.Now()) || subs[0].ChargeNotices.eligible([]byte(`{"car_id":1,"notice":"start","place":"home"}`), time.Now()) {
		t.Fatal("rules not applied")
	}
	if _, err := r.pause(b.InstallationID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.upsert(requests[0]); err != nil {
		t.Fatal(err)
	}
	if !r.store.Subscribers[0].ChargeNotices.applies(1) {
		t.Fatal("legacy request cleared alert settings")
	}
}

func TestChargeSlowPhoneDoesNotBlockOtherPhoneOrResurrectRemovedQueue(t *testing.T) {
	reg, reqs := deviceIsolationRegistry(t)
	for _, q := range reqs[:2] {
		q.ChargeNotices = &chargeNoticePreferences{Enabled: true, Zone: "UTC", Unknown: "other", Other: chargeNoticeRules{Start: true}}
		if _, err := reg.upsert(q); err != nil {
			t.Fatal(err)
		}
	}
	if reg.snapshot(reqs[0].InstallationID)["charge_notices"] != nil {
		t.Fatal("status GET disclosed charge locations")
	}
	batches := map[string]*chargeBatch{}
	for _, s := range reg.matching(1, func(sub pushSubscriber) bool { return sub.ChargeNotices.applies(1) }) {
		data, _ := json.Marshal(map[string]any{"event_id": targetScopedPushEventID("start", s.InstallationID, s.SourceID, "vehicle_charge_notice"), "installation_id": s.InstallationID, "source_id": s.SourceID, "car_id": 1, "type": "vehicle_charge_notice", "place": "other", "notice": "start", "observed_at": time.Now().UTC().Format(time.RFC3339)})
		batches[s.InstallationID] = &chargeBatch{sub: s, messages: [][]byte{data, data}}
	}
	entered := make(chan struct{}, 4)
	fast := make(chan struct{}, 4)
	release := make(chan struct{})
	reg.http = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("X-My-T-Installation") == reqs[0].InstallationID {
			entered <- struct{}{}
			<-release
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Header: make(http.Header)}, nil
		} else {
			fast <- struct{}{}
		}
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Header: make(http.Header)}, nil
	})}
	done := make(chan struct{})
	go func() { dispatchChargeBatches(reg, batches); close(done) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("slow phone never started")
	}
	select {
	case <-fast:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("other phone blocked")
	}
	if err := reg.removeDevice(reqs[0].InstallationID, pushDeviceRevision(batches[reqs[0].InstallationID].sub)); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	<-done
	if len(reg.store.Outbox) != 0 {
		t.Fatal("failed in-flight request recreated deleted queue")
	}
	if len(entered) != 0 || len(fast) != 1 {
		t.Fatal("removed phone received a second request or active phone missed one")
	}
}
