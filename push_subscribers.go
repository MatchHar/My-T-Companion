package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxPushSubscribers            = 8
	maxPushOutboxItems            = 256
	maxVehicleRegistrationItems   = 32
	maxVehiclePushPreferenceItems = 32
	pausedPushSubscriberRetention = 365 * 24 * time.Hour
	defaultPushRetryDelay         = 2 * time.Second
	maxPushRetryDelay             = 15 * time.Minute
)

type pushSubscriberStatus string

const (
	pushStatusActive pushSubscriberStatus = "active"
	pushStatusPaused pushSubscriberStatus = "paused"
)

type pushSubscriber struct {
	ChargeNotices          *chargeNoticePreferences `json:"charge_notices,omitempty"`
	InstallationID         string                   `json:"installation_id"`
	DeviceName             string                   `json:"device_name,omitempty"`
	SourceID               string                   `json:"source_id,omitempty"`
	RelayURL               string                   `json:"relay_url"`
	RelaySecret            string                   `json:"relay_secret"`
	Status                 pushSubscriberStatus     `json:"status"`
	SoftwareUpdate         bool                     `json:"software_update"`
	LockSecure             bool                     `json:"lock_secure"`
	ChargingLiveActivity   bool                     `json:"charging_live_activity"`
	NavigationLiveActivity bool                     `json:"navigation_live_activity"`
	NavigationTripAlerts   bool                     `json:"navigation_trip_alerts"`
	LowBattery             bool                     `json:"low_battery"`
	CarIDs                 []int                    `json:"car_ids,omitempty"`
	VehiclePreferences     []vehiclePushPreferences `json:"vehicle_preferences,omitempty"`
	UpdatedAt              string                   `json:"updated_at,omitempty"`
	LastSeenAt             string                   `json:"last_seen_at,omitempty"`
}

type vehiclePushPreferences struct {
	CarID                  int  `json:"car_id"`
	SoftwareUpdate         bool `json:"software_update"`
	LockSecure             bool `json:"lock_secure"`
	ChargingLiveActivity   bool `json:"charging_live_activity"`
	NavigationLiveActivity bool `json:"navigation_live_activity"`
	NavigationTripAlerts   bool `json:"navigation_trip_alerts"`
	LowBattery             bool `json:"low_battery"`
}

func (s pushSubscriber) wantsCar(carID int) bool {
	// A phone subscribes to one TeslaMate server, not to the vehicle that was
	// selected when it paired. Keep the field only for wire compatibility with
	// older Apps and treat every subscriber as all-cars.
	return true
}

func (s pushSubscriber) preferencesForCar(carID int) vehiclePushPreferences {
	for _, preferences := range s.VehiclePreferences {
		if preferences.CarID == carID {
			return preferences
		}
	}
	return vehiclePushPreferences{
		CarID:                  carID,
		SoftwareUpdate:         s.SoftwareUpdate,
		LockSecure:             s.LockSecure,
		ChargingLiveActivity:   s.ChargingLiveActivity,
		NavigationLiveActivity: s.NavigationLiveActivity,
		NavigationTripAlerts:   s.NavigationTripAlerts,
		LowBattery:             s.LowBattery,
	}
}

func (s pushSubscriber) wantsSoftwareUpdate(carID int) bool {
	return s.preferencesForCar(carID).SoftwareUpdate
}

func (s pushSubscriber) wantsLockSecure(carID int) bool {
	return s.preferencesForCar(carID).LockSecure
}

func (s pushSubscriber) wantsChargingLiveActivity(carID int) bool {
	return s.preferencesForCar(carID).ChargingLiveActivity
}

func (s pushSubscriber) wantsNavigationLiveActivity(carID int) bool {
	return s.preferencesForCar(carID).NavigationLiveActivity
}

func (s pushSubscriber) wantsNavigationTripAlerts(carID int) bool {
	return s.preferencesForCar(carID).NavigationTripAlerts
}

func (s pushSubscriber) wantsLowBattery(carID int) bool {
	return s.preferencesForCar(carID).LowBattery
}

func (s pushSubscriber) anyChargingLiveActivity() bool {
	if s.ChargingLiveActivity {
		return true
	}
	for _, preferences := range s.VehiclePreferences {
		if preferences.ChargingLiveActivity {
			return true
		}
	}
	return false
}

func (s pushSubscriber) anyNavigationLiveActivity() bool {
	if s.NavigationLiveActivity {
		return true
	}
	for _, preferences := range s.VehiclePreferences {
		if preferences.NavigationLiveActivity {
			return true
		}
	}
	return false
}

func (s pushSubscriber) pairing() softwarePushPairing {
	return softwarePushPairing{
		InstallationID: s.InstallationID,
		RelayURL:       s.RelayURL,
		RelaySecret:    s.RelaySecret,
	}
}

type pushSubscriberStore struct {
	Removed          map[string]string `json:"removed,omitempty"`
	Subscribers      []pushSubscriber  `json:"subscribers"`
	Outbox           []queuedPush      `json:"outbox,omitempty"`
	VehicleNamespace string            `json:"vehicle_namespace,omitempty"`
	// A local authorization record permits only cleanup for the same previously
	// admitted installation/source/car/session after its ordinary preference is off.
	LiveActivitySessions map[string]string `json:"live_activity_sessions,omitempty"`
}

type vehicleRegistrationReport struct {
	InstallationID string   `json:"installation_id"`
	VehicleAliases []string `json:"vehicle_aliases"`
}

type queuedPush struct {
	ID             string          `json:"id"`
	InstallationID string          `json:"installation_id"`
	Payload        json.RawMessage `json:"payload"`
	EventType      string          `json:"event_type"`
	SessionID      string          `json:"session_id,omitempty"`
	CarID          int             `json:"car_id,omitempty"`
	Outcome        string          `json:"outcome,omitempty"`
	Attempts       int             `json:"attempts"`
	CreatedAt      string          `json:"created_at"`
	NextAttemptAt  string          `json:"next_attempt_at"`
	ExpiresAt      string          `json:"expires_at"`
}

type pushPayloadMetadata struct {
	InstallationID   string `json:"installation_id,omitempty"`
	SourceID         string `json:"source_id,omitempty"`
	Revision         int    `json:"revision,omitempty"`
	EventID          string `json:"event_id"`
	Type             string `json:"type"`
	SessionID        string `json:"session_id,omitempty"`
	LogicalSessionID string `json:"logical_session_id,omitempty"`
	CarID            int    `json:"car_id,omitempty"`
	ObservedAt       string `json:"observed_at,omitempty"`
}

type pushDeliveryOutcome string

const (
	pushDeliveryAPNsAccepted  pushDeliveryOutcome = "apns_accepted"
	pushDeliveryQueued        pushDeliveryOutcome = "queued"
	pushDeliveryAwaitingToken pushDeliveryOutcome = "awaiting_token"
	pushDeliveryExpired       pushDeliveryOutcome = "expired"
	pushDeliveryFailed        pushDeliveryOutcome = "failed"
)

type pushDeliveryResult struct {
	Outcome pushDeliveryOutcome
	Status  int
	Err     error
}

var errPushNoLongerEligible = errors.New("push event no longer eligible")
var errPushContextUnconfirmed = errors.New("push context temporarily unconfirmed")

// Used by monitor fan-out to select possible terminal cleanup recipients. The
// registry still checks the current source and an authorized session before POST.
func pushSubscriberWantsEvent(sub pushSubscriber, carID int, feature string, terminal bool, sessionID string) bool {
	if terminal && strings.TrimSpace(sessionID) != "" {
		return true
	}
	switch feature {
	case "charging_live_activity":
		return sub.wantsChargingLiveActivity(carID)
	case "navigation_live_activity":
		return sub.wantsNavigationLiveActivity(carID)
	default:
		return false
	}
}

func pushEventFeature(eventType string) (string, bool) {
	switch eventType {
	case "update_available", "update_installed":
		return "software_update", false
	case "vehicle_lock_secure":
		return "lock_secure", false
	case "vehicle_charge_notice":
		return "charge_notices", false
	case "vehicle_low_battery", "vehicle_low_battery_severe", "vehicle_low_battery_reminder":
		return "low_battery", false
	case "charging_started", "charging_updated":
		return "charging_live_activity", false
	case "charging_ended":
		return "charging_live_activity", true
	case "navigation_started", "navigation_updated":
		return "navigation_live_activity", false
	case "navigation_ended":
		return "navigation_live_activity", true
	case "destination_trip_started", "destination_trip_arrived":
		return "navigation_trip_alerts", false
	default:
		return "", false
	}
}

func subscriberWantsPushFeature(sub pushSubscriber, carID int, feature string) bool {
	switch feature {
	case "software_update":
		return sub.wantsSoftwareUpdate(carID)
	case "lock_secure":
		return sub.wantsLockSecure(carID)
	case "charge_notices":
		return sub.ChargeNotices.applies(carID)
	case "low_battery":
		return sub.wantsLowBattery(carID)
	case "charging_live_activity":
		return sub.wantsChargingLiveActivity(carID)
	case "navigation_live_activity":
		return sub.wantsNavigationLiveActivity(carID)
	case "navigation_trip_alerts":
		return sub.wantsNavigationTripAlerts(carID)
	default:
		return false
	}
}

func liveActivityAuthorizationKey(sub pushSubscriber, metadata pushPayloadMetadata, feature string) string {
	digest := sha256.Sum256([]byte(strings.Join([]string{
		strings.ToLower(strings.TrimSpace(sub.SourceID)), strconv.Itoa(metadata.CarID), feature, metadata.SessionID,
	}, ":")))
	return sub.InstallationID + ":" + hex.EncodeToString(digest[:])
}

func (r *pushSubscriberRegistry) deliverySubscriber(installationID string, metadata pushPayloadMetadata) (pushSubscriber, bool) {
	feature, terminal := pushEventFeature(metadata.Type)
	if feature == "" || metadata.CarID <= 0 || (metadata.InstallationID != "" && metadata.InstallationID != installationID) {
		return pushSubscriber{}, false
	}
	r.mu.Lock()
	index := r.indexLocked(installationID)
	if index < 0 {
		r.mu.Unlock()
		return pushSubscriber{}, false
	}
	sub := r.store.Subscribers[index]
	key := liveActivityAuthorizationKey(sub, metadata, feature)
	authorizedAt := r.store.LiveActivitySessions[key]
	r.mu.Unlock()
	if !validPushSubscriber(sub) || sub.Status != pushStatusActive ||
		strings.ToLower(strings.TrimSpace(metadata.SourceID)) != strings.ToLower(strings.TrimSpace(sub.SourceID)) {
		return pushSubscriber{}, false
	}
	ordinaryAllowed := subscriberWantsPushFeature(sub, metadata.CarID, feature) && mqttCarEligible(metadata.CarID)
	if terminal {
		if strings.TrimSpace(metadata.SessionID) == "" {
			return pushSubscriber{}, false
		}
		known := authorizedAt != "" && !timestampIsOlderThan(authorizedAt, time.Now().UTC(), chargingTransientMaximumAge)
		if !known {
			known = monitorKnowsLiveActivitySession(sub, metadata, feature)
		}
		return sub, ordinaryAllowed || known
	}
	if feature == "charging_live_activity" && chargingPush != nil {
		ordinaryAllowed = ordinaryAllowed && chargingPush.chargingPayloadCurrent(sub, metadata)
	}
	return sub, ordinaryAllowed
}

// Migration path for a session started before the authorization map existed.
// Session matching stays source/car scoped and never uses a vehicle name/VIN.
func monitorKnowsLiveActivitySession(sub pushSubscriber, metadata pushPayloadMetadata, feature string) bool {
	if feature == "charging_live_activity" && chargingPush != nil {
		chargingPush.mu.Lock()
		state := chargingPush.store.Cars[metadata.CarID]
		chargingPush.mu.Unlock()
		return state.SessionID != "" && scopedLiveActivitySessionID(state.SessionID, sub.SourceID, "charge") == metadata.SessionID
	}
	if feature == "navigation_live_activity" && navigationPush != nil {
		navigationPush.mu.Lock()
		state := navigationPush.store.Cars[metadata.CarID]
		navigationPush.mu.Unlock()
		return state.SessionID != "" && scopedLiveActivitySessionID(state.SessionID, sub.SourceID, "navigation") == metadata.SessionID
	}
	return false
}

func (r *pushSubscriberRegistry) rememberLiveActivitySession(sub pushSubscriber, metadata pushPayloadMetadata) {
	feature, terminal := pushEventFeature(metadata.Type)
	if terminal || metadata.SessionID == "" || feature != "charging_live_activity" && feature != "navigation_live_activity" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store.LiveActivitySessions == nil {
		r.store.LiveActivitySessions = map[string]string{}
	}
	now := time.Now().UTC()
	r.store.LiveActivitySessions[liveActivityAuthorizationKey(sub, metadata, feature)] = now.Format(time.RFC3339)
	pruneTimestampMap(r.store.LiveActivitySessions, now, chargingTransientMaximumAge, 1024)
	if err := r.saveLocked(); err != nil {
		log.Printf("[warn] live activity authorization save: %v", err)
	}
}

// Upgrade migration: fleet reconciliation is about to remove an existing
// monitor session. Keep only its exact authenticated terminal-cleanup identity;
// this does not authorize a new start/update or expand a subscriber's source.
// The caller may hold a monitor lock, so this must never reenter monitor state.
func (r *pushSubscriberRegistry) rememberKnownLiveActivityCleanup(carID int, feature, logicalSessionID string) {
	if r == nil || carID <= 0 || strings.TrimSpace(logicalSessionID) == "" ||
		(feature != "charging_live_activity" && feature != "navigation_live_activity") {
		return
	}
	kind := "charge"
	if feature == "navigation_live_activity" {
		kind = "navigation"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.store.LiveActivitySessions == nil {
		r.store.LiveActivitySessions = map[string]string{}
	}
	now := time.Now().UTC()
	for _, sub := range r.store.Subscribers {
		if sub.Status != pushStatusActive || !validPushSubscriber(sub) {
			continue
		}
		metadata := pushPayloadMetadata{CarID: carID, SessionID: scopedLiveActivitySessionID(logicalSessionID, sub.SourceID, kind)}
		r.store.LiveActivitySessions[liveActivityAuthorizationKey(sub, metadata, feature)] = now.Format(time.RFC3339)
	}
	pruneTimestampMap(r.store.LiveActivitySessions, now, chargingTransientMaximumAge, 1024)
	if err := r.saveLocked(); err != nil {
		log.Printf("[warn] existing live activity cleanup authorization save: %v", err)
	}
}

type pushDeliveryResolution struct {
	Revision       int
	InstallationID string
	EventID        string
	EventType      string
	SessionID      string
	CarID          int
	Outcome        string
}

type pushDeliveryResolver func(pushDeliveryResolution)

type relayErrorBody struct {
	Error string `json:"error"`
}

// targetPushEventID turns one logical Companion event into a stable delivery
// identity for one iPhone. Retries for the same target keep the same ID, while
// a second installation (or a second delivery surface such as a trip banner)
// cannot collide with the first installation at the relay.
func targetPushEventID(baseEventID, installationID, eventType string) string {
	input := strings.Join([]string{
		"my-t-target-push-event-v1",
		strings.TrimSpace(baseEventID),
		strings.ToLower(strings.TrimSpace(installationID)),
		strings.TrimSpace(eventType),
	}, ":")
	digest := sha256.Sum256([]byte(input))
	return hex.EncodeToString(digest[:16])
}

// targetScopedPushEventID adds the saved My T connection identity to the
// delivery identity. Two Companion servers can legitimately pair the same
// iPhone and expose the same TeslaMate-local car ID; their events must still
// remain distinct at the relay.
func targetScopedPushEventID(baseEventID, installationID, sourceID, eventType string) string {
	sourceID = strings.ToLower(strings.TrimSpace(sourceID))
	if sourceID == "" {
		return targetPushEventID(baseEventID, installationID, eventType)
	}
	return targetPushEventID(strings.Join([]string{
		strings.TrimSpace(baseEventID),
		sourceID,
	}, ":"), installationID, eventType)
}

// scopedLiveActivitySessionID keeps retries and terminal events stable while
// ensuring equal local session IDs on two TeslaMate servers cannot address the
// same ActivityKit session on one phone. Legacy pairings without source_id keep
// their original session ID until the App refreshes the registration.
func scopedLiveActivitySessionID(sessionID, sourceID, kind string) string {
	sessionID = strings.TrimSpace(sessionID)
	sourceID = strings.ToLower(strings.TrimSpace(sourceID))
	if sessionID == "" || sourceID == "" {
		return sessionID
	}
	digest := sha256.Sum256([]byte(strings.Join([]string{
		"my-t-live-activity-session-v1",
		strings.TrimSpace(kind),
		sourceID,
		sessionID,
	}, ":")))
	prefix := strings.TrimSpace(kind)
	if prefix == "" {
		prefix = "activity"
	}
	return prefix + "-" + hex.EncodeToString(digest[:16])
}

type pushSubscriberRegistry struct {
	mu        sync.Mutex
	path      string
	store     pushSubscriberStore
	http      *http.Client
	stopCh    chan struct{}
	stopOnce  sync.Once
	wg        sync.WaitGroup
	resolvers []pushDeliveryResolver
}

func newPushSubscriberRegistry() *pushSubscriberRegistry {
	base := filepath.Dir(getenv("PUSH_STATE_PATH", "/data/software-notifications.json"))
	r := &pushSubscriberRegistry{
		path: filepath.Join(base, "push-subscribers.json"),
		http: newPushRelayHTTPClient(12 * time.Second),
		store: pushSubscriberStore{
			Subscribers: []pushSubscriber{},
			Outbox:      []queuedPush{},
		},
		stopCh: make(chan struct{}),
	}
	r.load()
	allCarsMigrated := r.migrateStoredCarFiltersLocked()
	r.migrateLegacyPairingLocked()
	// Paused installations remain until an explicit device-management removal.
	if r.ensureVehicleNamespaceLocked() || allCarsMigrated {
		if err := r.saveLocked(); err != nil {
			log.Printf("[warn] vehicle namespace save: %v", err)
		}
	}
	return r
}

func (r *pushSubscriberRegistry) migrateStoredCarFiltersLocked() bool {
	changed := false
	for i := range r.store.Subscribers {
		if len(r.store.Subscribers[i].CarIDs) == 0 {
			continue
		}
		r.store.Subscribers[i].CarIDs = nil
		changed = true
	}
	return changed
}

func (r *pushSubscriberRegistry) load() {
	data, err := os.ReadFile(r.path)
	if err != nil {
		return
	}
	var stored pushSubscriberStore
	if json.Unmarshal(data, &stored) != nil {
		return
	}
	if stored.Subscribers == nil {
		stored.Subscribers = []pushSubscriber{}
	}
	if stored.Outbox == nil {
		stored.Outbox = []queuedPush{}
	}
	validSubscribers := stored.Subscribers[:0]
	validIDs := map[string]bool{}
	for _, sub := range stored.Subscribers {
		if !validPushSubscriber(sub) {
			log.Printf("[warn] discarded invalid stored push subscriber")
			continue
		}
		validSubscribers = append(validSubscribers, sub)
		validIDs[sub.InstallationID] = true
	}
	stored.Subscribers = validSubscribers
	now := time.Now().UTC()
	validOutbox := stored.Outbox[:0]
	for _, item := range stored.Outbox {
		expires, err := time.Parse(time.RFC3339, item.ExpiresAt)
		if err == nil && expires.After(now) && validIDs[item.InstallationID] && len(item.Payload) <= 16<<10 {
			validOutbox = append(validOutbox, item)
		}
	}
	stored.Outbox = validOutbox
	pruneTimestampMap(stored.LiveActivitySessions, now, chargingTransientMaximumAge, 1024)
	r.store = stored
}

func (r *pushSubscriberRegistry) start() {
	r.wg.Add(2)
	go r.retryLoop()
	go r.vehicleRegistrationLoop()
}

func (r *pushSubscriberRegistry) stop() {
	r.stopOnce.Do(func() { close(r.stopCh) })
	r.wg.Wait()
}

func (r *pushSubscriberRegistry) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(r.path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(r.store, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, r.path)
}

func (r *pushSubscriberRegistry) ensureVehicleNamespaceLocked() bool {
	decoded, err := hex.DecodeString(r.store.VehicleNamespace)
	if err == nil && len(decoded) == 32 {
		return false
	}
	random := make([]byte, 32)
	if _, err := cryptorand.Read(random); err != nil {
		log.Printf("[warn] vehicle namespace generation: %v", err)
		return false
	}
	r.store.VehicleNamespace = hex.EncodeToString(random)
	return true
}

func (r *pushSubscriberRegistry) migrateLegacyPairingLocked() {
	if len(r.store.Subscribers) > 0 || len(r.store.Removed) > 0 {
		return
	}
	pairingPath := filepath.Join(filepath.Dir(r.path), "software-push-pairing.json")
	data, err := os.ReadFile(pairingPath)
	if err != nil {
		return
	}
	var pairing softwarePushPairing
	if json.Unmarshal(data, &pairing) != nil || pairing.InstallationID == "" {
		return
	}
	lockEnabled := false
	if raw, err := os.ReadFile(filepath.Join(filepath.Dir(r.path), "lock-secure-prefs.json")); err == nil {
		var prefs lockSecurePrefs
		if json.Unmarshal(raw, &prefs) == nil {
			lockEnabled = prefs.Enabled
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	r.store.Subscribers = []pushSubscriber{{
		InstallationID:         pairing.InstallationID,
		RelayURL:               pairing.RelayURL,
		RelaySecret:            pairing.RelaySecret,
		Status:                 pushStatusActive,
		SoftwareUpdate:         true,
		LockSecure:             lockEnabled,
		ChargingLiveActivity:   true,
		NavigationLiveActivity: true,
		UpdatedAt:              now,
		LastSeenAt:             now,
	}}
	if err := r.saveLocked(); err != nil {
		log.Printf("[warn] push subscriber migration save: %v", err)
		return
	}
	log.Printf("[info] migrated legacy software-push-pairing.json into push-subscribers.json")
}

type pushPairRequest struct {
	Rejoin                 string                    `json:"rejoin_revision,omitempty"`
	ChargeNotices          *chargeNoticePreferences  `json:"charge_notices,omitempty"`
	InstallationID         string                    `json:"installation_id"`
	DeviceName             *string                   `json:"device_name,omitempty"`
	SourceID               string                    `json:"source_id,omitempty"`
	RelayURL               string                    `json:"relay_url"`
	RelaySecret            string                    `json:"relay_secret"`
	Status                 string                    `json:"status,omitempty"`
	Mode                   string                    `json:"mode,omitempty"`
	SoftwareUpdate         *bool                     `json:"software_update,omitempty"`
	LockSecure             *bool                     `json:"lock_secure,omitempty"`
	ChargingLiveActivity   *bool                     `json:"charging_live_activity,omitempty"`
	NavigationLiveActivity *bool                     `json:"navigation_live_activity,omitempty"`
	NavigationTripAlerts   *bool                     `json:"navigation_trip_alerts,omitempty"`
	LowBattery             *bool                     `json:"low_battery,omitempty"`
	CarIDs                 []int                     `json:"car_ids,omitempty"`
	VehiclePreferences     *[]vehiclePushPreferences `json:"vehicle_preferences,omitempty"`
}

func (r *pushSubscriberRegistry) upsert(req pushPairRequest) (map[string]any, error) {
	if !req.ChargeNotices.valid() {
		return nil, fmt.Errorf("invalid charge notice settings")
	}
	if len(req.InstallationID) != 48 {
		return nil, fmt.Errorf("missing pairing values")
	}
	if _, err := hex.DecodeString(req.InstallationID); err != nil {
		return nil, fmt.Errorf("invalid installation ID")
	}
	secret, err := hex.DecodeString(req.RelaySecret)
	if err != nil || len(secret) != 32 {
		return nil, fmt.Errorf("invalid relay secret")
	}
	if !isTrustedSoftwarePushRelayURL(req.RelayURL) {
		return nil, fmt.Errorf("untrusted relay URL")
	}
	sourceID := strings.TrimSpace(req.SourceID)
	if len(sourceID) > 80 {
		return nil, fmt.Errorf("invalid source ID")
	}
	status := pushStatusActive
	if strings.EqualFold(strings.TrimSpace(req.Status), string(pushStatusPaused)) {
		status = pushStatusPaused
	}
	// Legacy replace requests are safe joins. No client can silently evict
	// another installation by pairing or changing its own preferences.
	if req.DeviceName != nil && !validPushDeviceName(*req.DeviceName) {
		return nil, fmt.Errorf("invalid_device_name")
	}
	var normalizedVehiclePreferences []vehiclePushPreferences
	if req.VehiclePreferences != nil {
		var err error
		normalizedVehiclePreferences, err = normalizeVehiclePushPreferences(*req.VehiclePreferences)
		if err != nil {
			return nil, err
		}
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	revision := r.store.Removed[req.InstallationID]
	if revision != "" && (status != pushStatusActive || req.Rejoin != revision) {
		return map[string]any{"error": "device_removed", "revision": revision}, fmt.Errorf("device_removed")
	}
	idx := r.indexLocked(req.InstallationID)
	known := idx >= 0
	if !known && len(r.store.Subscribers) >= maxPushSubscribers {
		return nil, fmt.Errorf("subscriber_limit")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	var sub pushSubscriber
	if known {
		sub = r.store.Subscribers[idx]
	} else {
		sub = pushSubscriber{
			InstallationID: req.InstallationID,
		}
	}
	if req.DeviceName != nil {
		sub.DeviceName = strings.TrimSpace(*req.DeviceName)
	}
	sub.RelayURL = req.RelayURL
	sub.RelaySecret = req.RelaySecret
	sub.SourceID = sourceID
	sub.Status = status
	sub.UpdatedAt = now
	sub.LastSeenAt = now
	if req.SoftwareUpdate != nil {
		sub.SoftwareUpdate = *req.SoftwareUpdate
	} else if !known {
		// Legacy POST /pair with only the three pairing fields: treat as on.
		sub.SoftwareUpdate = true
		sub.ChargingLiveActivity = true
		sub.NavigationLiveActivity = true
	}
	if req.LockSecure != nil {
		sub.LockSecure = *req.LockSecure
	}
	if req.ChargingLiveActivity != nil {
		sub.ChargingLiveActivity = *req.ChargingLiveActivity
	}
	if req.NavigationLiveActivity != nil {
		sub.NavigationLiveActivity = *req.NavigationLiveActivity
	}
	if req.NavigationTripAlerts != nil {
		sub.NavigationTripAlerts = *req.NavigationTripAlerts
	}
	if req.ChargeNotices != nil {
		sub.ChargeNotices = req.ChargeNotices
	}
	if req.LowBattery != nil {
		sub.LowBattery = *req.LowBattery
	}
	// `car_ids` is accepted for backward wire compatibility but intentionally
	// ignored. Every enabled event applies to every car on this server.
	sub.CarIDs = nil
	if req.VehiclePreferences != nil {
		sub.VehiclePreferences = normalizedVehiclePreferences
	}

	previous := append([]pushSubscriber(nil), r.store.Subscribers...)
	if revision != "" {
		delete(r.store.Removed, req.InstallationID)
	}
	if known {
		r.store.Subscribers[idx] = sub
	} else {
		r.store.Subscribers = append(r.store.Subscribers, sub)
	}

	if err := r.saveLocked(); err != nil {
		r.store.Subscribers = previous
		if revision != "" {
			r.store.Removed[req.InstallationID] = revision
		}
		return nil, err
	}
	r.syncLegacyPairingLocked()
	result := r.snapshotLocked(req.InstallationID)
	// Never put home coordinates in status GETs or another phone's device list.
	if req.ChargeNotices != nil {
		result["charge_notices"] = sub.ChargeNotices
	}
	return result, nil
}

func (r *pushSubscriberRegistry) pause(installationID string) (map[string]any, error) {
	if strings.TrimSpace(installationID) == "" {
		return nil, fmt.Errorf("missing_installation")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := r.indexLocked(installationID)
	if idx < 0 {
		return r.snapshotLocked(installationID), nil
	}
	r.store.Subscribers[idx].Status = pushStatusPaused
	r.store.Subscribers[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	r.removeOutboxForLocked(installationID)
	if err := r.saveLocked(); err != nil {
		return nil, err
	}
	r.syncLegacyPairingLocked()
	return r.snapshotLocked(installationID), nil
}

func (r *pushSubscriberRegistry) unsubscribe(installationID string) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if strings.TrimSpace(installationID) == "" {
		return nil, fmt.Errorf("need_installation_id")
	}

	next := r.store.Subscribers[:0]
	for _, sub := range r.store.Subscribers {
		if sub.InstallationID != installationID {
			next = append(next, sub)
		}
	}
	r.store.Subscribers = next
	r.removeOutboxForLocked(installationID)
	if err := r.saveLocked(); err != nil {
		return nil, err
	}
	r.syncLegacyPairingLocked()
	return r.snapshotLocked(installationID), nil
}

func (r *pushSubscriberRegistry) setLockSecure(installationID string, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := r.indexLocked(installationID)
	if idx < 0 {
		return fmt.Errorf("not_paired")
	}
	r.store.Subscribers[idx].LockSecure = enabled
	r.store.Subscribers[idx].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	return r.saveLocked()
}

func (r *pushSubscriberRegistry) snapshot(installationID string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked(installationID)
}

func (r *pushSubscriberRegistry) snapshotLocked(installationID string) map[string]any {
	self := "absent"
	var prefs *pushSubscriber
	others := 0
	active := 0
	for i := range r.store.Subscribers {
		sub := r.store.Subscribers[i]
		if sub.Status == pushStatusActive {
			active++
		}
		if installationID != "" && sub.InstallationID == installationID {
			self = string(sub.Status)
			copy := sub
			prefs = &copy
			continue
		}
		if sub.Status == pushStatusActive {
			others++
		}
	}
	result := map[string]any{
		"push_subscribers":   true,
		"self_status":        self,
		"subscriber_count":   len(r.store.Subscribers),
		"active_count":       active,
		"other_active":       others,
		"pending_deliveries": r.pendingForInstallationLocked(installationID),
		"known":              self != "absent",
	}
	if prefs != nil {
		result["software_update"] = prefs.SoftwareUpdate
		result["lock_secure"] = prefs.LockSecure
		result["charging_live_activity"] = prefs.ChargingLiveActivity
		result["navigation_live_activity"] = prefs.NavigationLiveActivity
		result["navigation_trip_alerts"] = prefs.NavigationTripAlerts
		result["low_battery"] = prefs.LowBattery

		result["car_ids"] = []int{}
		// Keep an explicit empty list as [] (not JSON null) so the App can
		// confirm that clearing every override reached Companion.
		result["vehicle_preferences"] = append([]vehiclePushPreferences{}, prefs.VehiclePreferences...)
		result["charging_live_activity_any"] = prefs.anyChargingLiveActivity()
		result["navigation_live_activity_any"] = prefs.anyNavigationLiveActivity()
	}
	return result
}

func (r *pushSubscriberRegistry) indexLocked(id string) int {
	for i, sub := range r.store.Subscribers {
		if sub.InstallationID == id {
			return i
		}
	}
	return -1
}

func normalizeVehiclePushPreferences(values []vehiclePushPreferences) ([]vehiclePushPreferences, error) {
	if len(values) > maxVehiclePushPreferenceItems {
		return nil, fmt.Errorf("too_many_vehicle_preferences")
	}
	seen := make(map[int]bool, len(values))
	normalized := make([]vehiclePushPreferences, 0, len(values))
	for _, preferences := range values {
		if preferences.CarID <= 0 || seen[preferences.CarID] {
			return nil, fmt.Errorf("invalid_vehicle_preferences")
		}
		seen[preferences.CarID] = true
		normalized = append(normalized, preferences)
	}
	sort.Slice(normalized, func(i, j int) bool {
		return normalized[i].CarID < normalized[j].CarID
	})
	return normalized, nil
}

func (r *pushSubscriberRegistry) oldestPausedSubscriberIndexLocked() int {
	oldestIdx := -1
	var oldestActivity time.Time
	for index, subscriber := range r.store.Subscribers {
		if subscriber.Status != pushStatusPaused {
			continue
		}
		activity := pushSubscriberActivityTime(subscriber)
		if oldestIdx < 0 || activity.Before(oldestActivity) {
			oldestIdx = index
			oldestActivity = activity
		}
	}
	return oldestIdx
}

func pushSubscriberActivityTime(subscriber pushSubscriber) time.Time {
	var latest time.Time
	for _, raw := range []string{subscriber.LastSeenAt, subscriber.UpdatedAt} {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err == nil && parsed.After(latest) {
			latest = parsed
		}
	}
	return latest
}

func (r *pushSubscriberRegistry) pruneExpiredPausedLocked(now time.Time) bool {
	changed := false
	for index := len(r.store.Subscribers) - 1; index >= 0; index-- {
		subscriber := r.store.Subscribers[index]
		if subscriber.Status != pushStatusPaused {
			continue
		}
		activity := pushSubscriberActivityTime(subscriber)
		if !activity.IsZero() && now.Sub(activity) <= pausedPushSubscriberRetention {
			continue
		}
		r.removeSubscriberAtLocked(index, "retention")
		changed = true
	}
	return changed
}

func (r *pushSubscriberRegistry) removeSubscriberAtLocked(index int, reason string) {
	if index < 0 || index >= len(r.store.Subscribers) {
		return
	}
	installationID := r.store.Subscribers[index].InstallationID
	copy(r.store.Subscribers[index:], r.store.Subscribers[index+1:])
	r.store.Subscribers = r.store.Subscribers[:len(r.store.Subscribers)-1]
	r.removeOutboxForLocked(installationID)
	prefix := installationID
	if len(prefix) > 8 {
		prefix = prefix[:8]
	}
	log.Printf("[info] removed paused push subscriber installation=%s reason=%s", prefix, reason)
}

func (r *pushSubscriberRegistry) syncLegacyPairingLocked() {
	path := filepath.Join(filepath.Dir(r.path), "software-push-pairing.json")
	var primary *pushSubscriber
	for i := range r.store.Subscribers {
		sub := r.store.Subscribers[i]
		if sub.Status == pushStatusActive {
			primary = &r.store.Subscribers[i]
			break
		}
	}
	if primary == nil {
		_ = os.Remove(path)
		return
	}
	data, err := json.Marshal(primary.pairing())
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

func (r *pushSubscriberRegistry) matching(carID int, pred func(pushSubscriber) bool) []pushSubscriber {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]pushSubscriber, 0, len(r.store.Subscribers))
	for _, sub := range r.store.Subscribers {
		if sub.Status != pushStatusActive {
			continue
		}
		if !sub.wantsCar(carID) {
			continue
		}
		if pred != nil && !pred(sub) {
			continue
		}
		out = append(out, sub)
	}
	return out
}

func (r *pushSubscriberRegistry) addDeliveryResolver(fn pushDeliveryResolver) {
	if r == nil || fn == nil {
		return
	}
	r.mu.Lock()
	r.resolvers = append(r.resolvers, fn)
	r.mu.Unlock()
}

// The monitor must not duplicate a queued push-to-start while its exact
// authenticated source/session and actual sample are still usable. This is
// only a scheduling check; postJSON independently revalidates before HTTP.
func (r *pushSubscriberRegistry) hasPendingChargingStart(carID int, logicalSessionID string, now time.Time) bool {
	if r == nil || logicalSessionID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range r.store.Outbox {
		var metadata pushPayloadMetadata
		if json.Unmarshal(item.Payload, &metadata) != nil || metadata.Type != "charging_started" || metadata.CarID != carID || metadata.InstallationID != item.InstallationID {
			continue
		}
		at, clockErr := time.Parse(time.RFC3339Nano, metadata.ObservedAt)
		expires, expiryErr := time.Parse(time.RFC3339, item.ExpiresAt)
		if clockErr != nil || expiryErr != nil || at.After(now) || now.Sub(at) > chargingSampleMaximumAge || !expires.After(now) {
			continue
		}
		index := r.indexLocked(item.InstallationID)
		if index < 0 {
			continue
		}
		sub := r.store.Subscribers[index]
		if sub.Status == pushStatusActive && validPushSubscriber(sub) && sub.wantsChargingLiveActivity(carID) &&
			metadata.SourceID == sub.SourceID && metadata.SessionID == scopedLiveActivitySessionID(logicalSessionID, sub.SourceID, "charge") {
			return true
		}
	}
	return false
}

func (r *pushSubscriberRegistry) notifyDeliveryResolution(resolution pushDeliveryResolution) {
	if r == nil {
		return
	}
	r.mu.Lock()
	resolvers := append([]pushDeliveryResolver(nil), r.resolvers...)
	r.mu.Unlock()
	for _, resolver := range resolvers {
		resolver(resolution)
	}
}

func (r *pushSubscriberRegistry) deliverJSON(sub pushSubscriber, payload []byte) error {
	return r.deliverJSONResult(sub, payload).Err
}

func (r *pushSubscriberRegistry) deliverJSONResult(sub pushSubscriber, payload []byte) pushDeliveryResult {
	if !validPushSubscriber(sub) {
		return pushDeliveryResult{Outcome: pushDeliveryFailed, Err: fmt.Errorf("invalid stored push subscriber")}
	}
	var metadata pushPayloadMetadata
	if len(payload) == 0 || len(payload) > 16<<10 || json.Unmarshal(payload, &metadata) != nil ||
		strings.TrimSpace(metadata.EventID) == "" || strings.TrimSpace(metadata.Type) == "" {
		return pushDeliveryResult{Outcome: pushDeliveryFailed, Err: fmt.Errorf("invalid push event payload")}
	}
	status, retryAfter, body, err := r.postJSON(sub, payload)
	if errors.Is(err, errPushNoLongerEligible) {
		return pushDeliveryResult{Outcome: pushDeliveryExpired}
	}
	if err == nil && status >= 200 && status < 300 {
		return pushDeliveryResult{Outcome: pushDeliveryAPNsAccepted, Status: status}
	}
	outcome := classifyRelayResponse(status, body)
	if err != nil {
		outcome = pushDeliveryQueued
	}
	if err != nil || retryableRelayStatus(status) {
		if queueErr := r.enqueue(sub, metadata, payload, retryAfter, outcome); queueErr != nil {
			if err != nil {
				return pushDeliveryResult{
					Outcome: pushDeliveryFailed,
					Status:  status,
					Err:     fmt.Errorf("relay delivery failed (%v); durable queue failed: %w", err, queueErr),
				}
			}
			return pushDeliveryResult{Outcome: pushDeliveryFailed, Status: status, Err: queueErr}
		}
		return pushDeliveryResult{Outcome: outcome, Status: status}
	}
	if status == http.StatusNotFound || status == http.StatusGone {
		r.pauseInvalidSubscriber(sub.InstallationID)
	}
	return pushDeliveryResult{
		Outcome: pushDeliveryFailed,
		Status:  status,
		Err:     fmt.Errorf("relay returned HTTP %d", status),
	}
}

func classifyRelayResponse(status int, body []byte) pushDeliveryOutcome {
	if status >= 200 && status < 300 {
		return pushDeliveryAPNsAccepted
	}
	var parsed relayErrorBody
	_ = json.Unmarshal(body, &parsed)
	if status == http.StatusConflict && parsed.Error == "live_activity_token_pending" {
		return pushDeliveryAwaitingToken
	}
	if retryableRelayStatus(status) || status == 0 {
		return pushDeliveryQueued
	}
	return pushDeliveryFailed
}

func (r *pushSubscriberRegistry) postJSON(sub pushSubscriber, payload []byte) (int, time.Duration, []byte, error) {
	var metadata pushPayloadMetadata
	if json.Unmarshal(payload, &metadata) != nil {
		return 0, 0, nil, errPushNoLongerEligible
	}
	var chargingContext context.Context
	if feature, _ := pushEventFeature(metadata.Type); feature == "charging_live_activity" && chargingPush != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		release, err := chargingPush.acquireChargingDelivery(ctx)
		if err != nil {
			return 0, 0, nil, err
		}
		defer release()
		chargingContext = ctx
	}
	// Resolve immediately before creating the HTTP request. Never trust the
	// subscriber/preferences/source copied when fan-out or queuing began.
	current, eligible := r.deliverySubscriber(sub.InstallationID, metadata)
	if !eligible {
		return 0, 0, nil, errPushNoLongerEligible
	}
	if feature, _ := pushEventFeature(metadata.Type); feature == "low_battery" {
		if err := lowBatteryPush.payloadEligibility(payload); err != nil {
			return 0, 0, nil, err
		}
	}
	if metadata.Type == "vehicle_charge_notice" && !current.ChargeNotices.eligible(payload, time.Now()) {
		return 0, 0, nil, errPushNoLongerEligible
	}
	sub = current
	r.rememberLiveActivitySession(sub, metadata)
	// Recording a durable cleanup binding can involve disk I/O. Recheck after
	// that work, before taking the credentials/preferences used for this request.
	current, eligible = r.deliverySubscriber(sub.InstallationID, metadata)
	if !eligible {
		return 0, 0, nil, errPushNoLongerEligible
	}
	if feature, _ := pushEventFeature(metadata.Type); feature == "low_battery" {
		if err := lowBatteryPush.payloadEligibility(payload); err != nil {
			return 0, 0, nil, err
		}
	}
	if metadata.Type == "vehicle_charge_notice" && !current.ChargeNotices.eligible(payload, time.Now()) {
		return 0, 0, nil, errPushNoLongerEligible
	}
	sub = current
	signature := hmac.New(sha256.New, relaySecretBytes(sub.RelaySecret))
	_, _ = signature.Write(payload)
	ctx := chargingContext
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, officialSoftwarePushRelayURL, bytes.NewReader(payload))
	if err != nil {
		return 0, 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-My-T-Installation", sub.InstallationID)
	request.Header.Set("X-My-T-Signature", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	client := r.http
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, 0, nil, err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4<<10))
	return response.StatusCode, relayRetryAfter(response.Header.Get("Retry-After")), body, nil
}

func relayRetryAfter(raw string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || seconds <= 0 {
		return 0
	}
	if seconds >= int(maxPushRetryDelay/time.Second) {
		return maxPushRetryDelay
	}
	delay := time.Duration(seconds) * time.Second
	return delay
}

func (r *pushSubscriberRegistry) reportVehicleRegistrations(installationID string) error {
	if db == nil {
		return fmt.Errorf("database unavailable")
	}
	r.mu.Lock()
	namespace := r.store.VehicleNamespace
	subscribers := append([]pushSubscriber(nil), r.store.Subscribers...)
	r.mu.Unlock()

	var authSubscriber *pushSubscriber
	for index := range subscribers {
		if subscribers[index].Status != pushStatusActive {
			continue
		}
		if installationID != "" && subscribers[index].InstallationID == installationID {
			copy := subscribers[index]
			authSubscriber = &copy
			break
		}
		if authSubscriber == nil {
			copy := subscribers[index]
			authSubscriber = &copy
		}
	}
	if authSubscriber == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rows, err := db.QueryContext(
		ctx,
		"SELECT id FROM cars WHERE id > 0 ORDER BY id LIMIT $1",
		maxVehicleRegistrationItems,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	aliases := make([]string, 0)
	for rows.Next() {
		var carID int
		if err := rows.Scan(&carID); err != nil {
			return err
		}
		if !anyActiveSubscriberWantsCar(subscribers, carID) {
			continue
		}
		alias, err := anonymousVehicleAlias(namespace, carID)
		if err != nil {
			return err
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(aliases) == 0 {
		return nil
	}
	payload, err := json.Marshal(vehicleRegistrationReport{
		InstallationID: authSubscriber.InstallationID,
		VehicleAliases: aliases,
	})
	if err != nil {
		return err
	}
	if len(payload) > 16<<10 {
		return fmt.Errorf("vehicle registration payload too large")
	}
	status, err := r.postVehicleRegistrations(*authSubscriber, payload)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return fmt.Errorf("vehicle registration relay returned HTTP %d", status)
	}
	return nil
}

func anyActiveSubscriberWantsCar(subscribers []pushSubscriber, carID int) bool {
	for _, sub := range subscribers {
		if sub.Status == pushStatusActive && sub.wantsCar(carID) {
			return true
		}
	}
	return false
}

func anonymousVehicleAlias(namespace string, carID int) (string, error) {
	key, err := hex.DecodeString(namespace)
	if err != nil || len(key) != 32 || carID <= 0 {
		return "", fmt.Errorf("invalid vehicle alias input")
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("my-t-vehicle-v1:" + strconv.Itoa(carID)))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func (r *pushSubscriberRegistry) postVehicleRegistrations(sub pushSubscriber, payload []byte) (int, error) {
	if !validPushSubscriber(sub) {
		return 0, fmt.Errorf("invalid stored push subscriber")
	}
	signature := hmac.New(sha256.New, relaySecretBytes(sub.RelaySecret))
	_, _ = signature.Write(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		officialVehicleRegistrationURL,
		bytes.NewReader(payload),
	)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-My-T-Installation", sub.InstallationID)
	request.Header.Set("X-My-T-Signature", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	client := r.http
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func (r *pushSubscriberRegistry) enqueue(
	sub pushSubscriber,
	metadata pushPayloadMetadata,
	payload []byte,
	retryAfter time.Duration,
	outcome pushDeliveryOutcome,
) error {
	now := time.Now().UTC()
	delay := max(defaultPushRetryDelay, retryAfter)
	id := sub.InstallationID + ":" + metadata.EventID
	if outcome == "" {
		outcome = pushDeliveryQueued
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A request can fail after a device was removed, paused or rebound.
	// Never recreate its queue from that late failure.
	activeIndex := r.indexLocked(sub.InstallationID)
	if activeIndex < 0 {
		return errPushNoLongerEligible
	}
	currentSub := r.store.Subscribers[activeIndex]
	if currentSub.Status != pushStatusActive || currentSub.SourceID != sub.SourceID || currentSub.RelaySecret != sub.RelaySecret {
		return errPushNoLongerEligible
	}
	for index := range r.store.Outbox {
		if r.store.Outbox[index].ID == id {
			r.store.Outbox[index].Payload = append(json.RawMessage(nil), payload...)
			r.store.Outbox[index].EventType = metadata.Type
			r.store.Outbox[index].SessionID = metadata.SessionID
			r.store.Outbox[index].CarID = metadata.CarID
			r.store.Outbox[index].Outcome = string(outcome)
			next := now.Add(delay)
			current, err := time.Parse(time.RFC3339, r.store.Outbox[index].NextAttemptAt)
			if err != nil || current.Before(next) {
				r.store.Outbox[index].NextAttemptAt = next.Format(time.RFC3339)
			}
			return r.saveLocked()
		}
	}
	if len(r.store.Outbox) >= maxPushOutboxItems {
		return fmt.Errorf("push_outbox_full")
	}
	r.store.Outbox = append(r.store.Outbox, queuedPush{
		ID:             id,
		InstallationID: sub.InstallationID,
		Payload:        append(json.RawMessage(nil), payload...),
		EventType:      metadata.Type,
		SessionID:      metadata.SessionID,
		CarID:          metadata.CarID,
		Outcome:        string(outcome),
		CreatedAt:      now.Format(time.RFC3339),
		NextAttemptAt:  now.Add(delay).Format(time.RFC3339),
		ExpiresAt:      now.Add(pushEventTTL(metadata.Type)).Format(time.RFC3339),
	})
	return r.saveLocked()
}

func (r *pushSubscriberRegistry) retryLoop() {
	defer r.wg.Done()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopCh:
			return
		case <-ticker.C:
			r.retryDue(time.Now().UTC())
		}
	}
}

func (r *pushSubscriberRegistry) vehicleRegistrationLoop() {
	defer r.wg.Done()
	initial := time.NewTimer(30 * time.Second)
	defer initial.Stop()
	select {
	case <-r.stopCh:
		return
	case <-initial.C:
		if err := r.reportVehicleRegistrations(""); err != nil {
			log.Printf("[warn] anonymous vehicle statistics: %v", err)
		}
	}
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-r.stopCh:
			return
		case <-ticker.C:
			if err := r.reportVehicleRegistrations(""); err != nil {
				log.Printf("[warn] anonymous vehicle statistics: %v", err)
			}
		}
	}
}

func (r *pushSubscriberRegistry) retryDue(now time.Time) {
	r.mu.Lock()
	items := append([]queuedPush(nil), r.store.Outbox...)
	subs := append([]pushSubscriber(nil), r.store.Subscribers...)
	r.mu.Unlock()
	byID := make(map[string]pushSubscriber, len(subs))
	for _, sub := range subs {
		if sub.Status == pushStatusActive {
			byID[sub.InstallationID] = sub
		}
	}
	for _, item := range items {
		next, nextErr := time.Parse(time.RFC3339, item.NextAttemptAt)
		expires, expiresErr := time.Parse(time.RFC3339, item.ExpiresAt)
		if expiresErr != nil || !expires.After(now) {
			r.removeOutboxItem(item.ID)
			r.notifyDeliveryResolution(outboxResolution(item, string(pushDeliveryExpired)))
			continue
		}
		if nextErr == nil && next.After(now) {
			continue
		}
		sub, ok := byID[item.InstallationID]
		if !ok {
			r.removeOutboxItem(item.ID)
			continue
		}
		status, retryAfter, body, err := r.postJSON(sub, item.Payload)
		if errors.Is(err, errPushNoLongerEligible) {
			r.removeOutboxItem(item.ID)
			r.notifyDeliveryResolution(outboxResolution(item, string(pushDeliveryExpired)))
			continue
		}
		if err == nil && status >= 200 && status < 300 {
			r.removeOutboxItem(item.ID)
			r.notifyDeliveryResolution(outboxResolution(item, string(pushDeliveryAPNsAccepted)))
			continue
		}
		if status == http.StatusNotFound || status == http.StatusGone {
			r.pauseInvalidSubscriber(item.InstallationID)
			r.notifyDeliveryResolution(outboxResolution(item, string(pushDeliveryFailed)))
			continue
		}
		if err == nil && !retryableRelayStatus(status) {
			log.Printf("[warn] dropped permanent relay failure installation=%s status=%d", shortInstallationID(item.InstallationID), status)
			r.removeOutboxItem(item.ID)
			r.notifyDeliveryResolution(outboxResolution(item, string(pushDeliveryFailed)))
			continue
		}
		outcome := classifyRelayResponse(status, body)
		if err != nil {
			outcome = pushDeliveryQueued
		}
		r.rescheduleOutboxItem(item.ID, now, retryAfter)
		r.notifyDeliveryResolution(outboxResolution(item, string(outcome)))
	}
}

func outboxResolution(item queuedPush, outcome string) pushDeliveryResolution {
	sessionID := item.SessionID
	eventType := item.EventType
	eventID := ""
	carID := item.CarID
	var metadata pushPayloadMetadata
	if json.Unmarshal(item.Payload, &metadata) == nil {
		if metadata.LogicalSessionID != "" {
			sessionID = metadata.LogicalSessionID
		} else if sessionID == "" {
			sessionID = metadata.SessionID
		}
		if eventType == "" {
			eventType = metadata.Type
		}
		eventID = metadata.EventID
		if carID == 0 {
			carID = metadata.CarID
		}
	}
	return pushDeliveryResolution{
		Revision:       metadata.Revision,
		InstallationID: item.InstallationID,
		EventID:        eventID,
		EventType:      eventType,
		SessionID:      sessionID,
		CarID:          carID,
		Outcome:        outcome,
	}
}

func (r *pushSubscriberRegistry) rescheduleOutboxItem(id string, now time.Time, retryAfter time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for index := range r.store.Outbox {
		if r.store.Outbox[index].ID != id {
			continue
		}
		r.store.Outbox[index].Attempts++
		attempt := r.store.Outbox[index].Attempts
		delay := time.Duration(1<<min(attempt, 8)) * 2 * time.Second
		if retryAfter > delay {
			delay = retryAfter
		}
		if delay > maxPushRetryDelay {
			delay = maxPushRetryDelay
		}
		r.store.Outbox[index].NextAttemptAt = now.Add(delay).Format(time.RFC3339)
		_ = r.saveLocked()
		return
	}
}

func (r *pushSubscriberRegistry) removeOutboxItem(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := r.store.Outbox[:0]
	for _, item := range r.store.Outbox {
		if item.ID != id {
			next = append(next, item)
		}
	}
	r.store.Outbox = next
	_ = r.saveLocked()
}

func (r *pushSubscriberRegistry) pauseInvalidSubscriber(installationID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if index := r.indexLocked(installationID); index >= 0 {
		r.store.Subscribers[index].Status = pushStatusPaused
		r.store.Subscribers[index].UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	r.removeOutboxForLocked(installationID)
	r.syncLegacyPairingLocked()
	_ = r.saveLocked()
}

func (r *pushSubscriberRegistry) removeOutboxForLocked(installationID string) {
	for key := range r.store.LiveActivitySessions {
		if strings.HasPrefix(key, installationID+":") {
			delete(r.store.LiveActivitySessions, key)
		}
	}
	next := r.store.Outbox[:0]
	for _, item := range r.store.Outbox {
		if item.InstallationID != installationID {
			next = append(next, item)
		}
	}
	r.store.Outbox = next
}

func (r *pushSubscriberRegistry) removeOutboxExceptLocked(installationID string) {
	for key := range r.store.LiveActivitySessions {
		if !strings.HasPrefix(key, installationID+":") {
			delete(r.store.LiveActivitySessions, key)
		}
	}
	next := r.store.Outbox[:0]
	for _, item := range r.store.Outbox {
		if item.InstallationID == installationID {
			next = append(next, item)
		}
	}
	r.store.Outbox = next
}

func retryableRelayStatus(status int) bool {
	return status == 0 || status == http.StatusConflict || status == http.StatusTooManyRequests || status >= 500
}

func pushEventTTL(eventType string) time.Duration {
	if eventType == "vehicle_charge_notice" {
		return 2 * time.Minute
	}
	switch eventType {
	case "charging_updated", "navigation_updated":
		return 10 * time.Minute
	case "charging_started", "navigation_started":
		return 30 * time.Minute
	case "destination_trip_started", "destination_trip_arrived", "vehicle_lock_secure",
		"vehicle_low_battery", "vehicle_low_battery_reminder", "vehicle_low_battery_severe":
		return time.Hour
	case "charging_ended", "navigation_ended":
		return 2 * time.Hour
	default:
		return 24 * time.Hour
	}
}

func validPushSubscriber(sub pushSubscriber) bool {
	if len(sub.InstallationID) != 48 || len(strings.TrimSpace(sub.SourceID)) > 80 || !isTrustedSoftwarePushRelayURL(sub.RelayURL) {
		return false
	}
	if _, err := hex.DecodeString(sub.InstallationID); err != nil {
		return false
	}
	secret, err := hex.DecodeString(sub.RelaySecret)
	return err == nil && len(secret) == 32 && (sub.Status == pushStatusActive || sub.Status == pushStatusPaused)
}

func shortInstallationID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

func installationIDFromRequest(r *http.Request) string {
	id := strings.TrimSpace(r.Header.Get("X-My-T-Installation"))
	if id != "" {
		return id
	}
	return strings.TrimSpace(r.URL.Query().Get("installation_id"))
}
