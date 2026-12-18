package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

func validPushDeviceName(name string) bool {
	if utf8.RuneCountInString(strings.TrimSpace(name)) > 40 {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) || unicode.In(c, unicode.Cf) {
			return false
		}
	}
	return true
}

func pushDeviceRevision(sub pushSubscriber) string {
	// A heartbeat is not a preference change. Changing the source, pairing or
	// choices while a confirmation is open does invalidate that confirmation.
	sub.UpdatedAt = ""
	sub.LastSeenAt = ""
	data, _ := json.Marshal(sub)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func (r *pushSubscriberRegistry) pendingForInstallationLocked(id string) int {
	if id == "" {
		return 0
	}
	count := 0
	for _, item := range r.store.Outbox {
		if item.InstallationID == id {
			count++
		}
	}
	return count
}

// Only an authenticated server administrator can enumerate or explicitly
// remove another device. This is never called by ordinary pairing/preferences.
// Apple IDs and client-supplied account-group strings are not authorization.
func (r *pushSubscriberRegistry) devices(actorID string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := make([]map[string]any, 0, len(r.store.Subscribers))
	for _, sub := range r.store.Subscribers {
		name := strings.TrimSpace(sub.DeviceName)
		if name == "" || !validPushDeviceName(name) {
			name = "iPhone · " + sub.InstallationID[max(0, len(sub.InstallationID)-4):]
		}
		features := []string{}
		for _, feature := range []string{"software_update", "lock_secure", "charging_live_activity", "navigation_live_activity", "navigation_trip_alerts", "low_battery", "charge_notices"} {
			if subscriberWantsAnyFeature(sub, feature) {
				features = append(features, feature)
			}
		}
		rows = append(rows, map[string]any{"installation_id": sub.InstallationID, "device_name": name,
			"status": sub.Status, "is_current": sub.InstallationID == actorID, "last_seen_at": sub.LastSeenAt,
			"features": features, "revision": pushDeviceRevision(sub)})
	}
	return map[string]any{"devices": rows, "capacity": maxPushSubscribers, "device_isolation": true}
}

func subscriberWantsAnyFeature(sub pushSubscriber, feature string) bool {
	if subscriberWantsPushFeature(sub, 0, feature) {
		return true
	}
	for _, prefs := range sub.VehiclePreferences {
		if subscriberWantsPushFeature(sub, prefs.CarID, feature) {
			return true
		}
	}
	return false
}

func (r *pushSubscriberRegistry) removeDevice(target, revision string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := r.indexLocked(target)
	if idx < 0 {
		return fmt.Errorf("device_not_found")
	}
	if revision == "" || revision != pushDeviceRevision(r.store.Subscribers[idx]) {
		return fmt.Errorf("device_changed")
	}
	// Clone before changing slices/maps so a failed save cannot alter either
	// the requested device or any unrelated installation in memory.
	data, err := json.Marshal(r.store)
	if err != nil {
		return err
	}
	var backup pushSubscriberStore
	if err = json.Unmarshal(data, &backup); err != nil {
		return err
	}
	r.store.Subscribers = append(r.store.Subscribers[:idx], r.store.Subscribers[idx+1:]...)
	r.removeOutboxForLocked(target)
	// Only an explicit opt-in after this particular removal may restore it.
	// No APNs token, name, preferences or relay credentials are retained.
	if r.store.Removed == nil {
		r.store.Removed = map[string]string{}
	}
	var generation [16]byte
	rand.Read(generation[:])
	r.store.Removed[target] = hex.EncodeToString(generation[:])
	if err = r.saveLocked(); err != nil {
		r.store = backup
		return err
	}
	r.syncLegacyPairingLocked()
	return nil
}

func handlePushDevices(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet && req.Method != http.MethodDelete {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !authorized(req) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	if pushRegistry == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Unavailable"})
		return
	}
	actor := installationIDFromRequest(req)
	if req.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, pushRegistry.devices(actor))
		return
	}
	// Explicit target + confirmation + fresh revision are deliberately distinct
	// from DELETE /pair, which only operates on the named current installation.
	req.Body = http.MaxBytesReader(w, req.Body, 4096)
	defer req.Body.Close()
	var body struct {
		Target   string `json:"target_installation_id"`
		Revision string `json:"revision"`
		Confirm  bool   `json:"confirm_remove"`
	}
	_, actorDecodeError := hex.DecodeString(actor)
	if json.NewDecoder(req.Body).Decode(&body) != nil || len(actor) != 48 || actorDecodeError != nil || body.Target == "" || body.Target == actor || !body.Confirm {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "explicit_other_device_required"})
		return
	}
	if err := pushRegistry.removeDevice(body.Target, body.Revision); err != nil {
		status := http.StatusInternalServerError
		if err.Error() == "device_changed" {
			status = http.StatusConflict
		}
		if err.Error() == "device_not_found" {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	applyRegistryToMonitors()
	writeJSON(w, http.StatusOK, pushRegistry.devices(actor))
}
