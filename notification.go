package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

// Official Cloudflare-hosted product push host (primary).
const officialSoftwarePushRelayURL = "https://push.my-tesla.app/v1/events"
const officialVehicleRegistrationURL = "https://push.my-tesla.app/v1/vehicle-registrations"

func isTrustedSoftwarePushRelayURL(raw string) bool {
	return strings.TrimSpace(raw) == officialSoftwarePushRelayURL
}

func newPushRelayHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		// The only accepted destination is the official HTTPS endpoint. Do not
		// follow redirects to another host even if that endpoint is ever
		// misconfigured or compromised.
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (m *softwareNotificationMonitor) disable() error {
	m.stop()
	m.mu.Lock()
	m.enabled = false
	m.installationID = ""
	m.relayURL = ""
	m.relaySecret = ""
	m.lastError = ""
	m.mu.Unlock()
	err := os.Remove(m.pairingPath())
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

type softwareNotificationEvent struct {
	EventID        string `json:"event_id"`
	InstallationID string `json:"installation_id"`
	SourceID       string `json:"source_id,omitempty"`
	CarID          int    `json:"car_id"`
	VehicleName    string `json:"vehicle_name,omitempty"`
	Type           string `json:"type"`
	CurrentVersion string `json:"current_version,omitempty"`
	UpdateVersion  string `json:"update_version,omitempty"`
	ObservedAt     string `json:"observed_at"`
}

type carSoftwareState struct {
	Episodes                 []softwareUpdateEpisode `json:"episodes,omitempty"`
	DisplayName              string                  `json:"display_name,omitempty"`
	Version                  string                  `json:"version,omitempty"`
	UpdateAvailable          bool                    `json:"update_available"`
	UpdateVersion            string                  `json:"update_version,omitempty"`
	UpdateAvailabilityStatus string                  `json:"update_availability_status,omitempty"`
	DownloadPercent          int                     `json:"download_percent,omitempty"`
	InstallPercent           int                     `json:"install_percent,omitempty"`
}

type softwareNotificationStore struct {
	Cars      map[int]carSoftwareState `json:"cars"`
	Delivered map[string]string        `json:"delivered"`
}

// Connection-local evidence is deliberately not restored from disk. A retained
// receipt supplies a baseline, never the time of an installation/update event.
type softwareObservationBaseline struct {
	Epoch                uint64
	AggregateSeen        bool
	AggregateInitialized bool
	VersionKnown         bool
	AvailableKnown       bool
	LiveUpdateVersion    string
}

type softwarePushPairing struct {
	InstallationID string `json:"installation_id"`
	RelayURL       string `json:"relay_url"`
	RelaySecret    string `json:"relay_secret"`
}

type softwareNotificationMonitor struct {
	mu               sync.Mutex
	store            softwareNotificationStore
	statePath        string
	installationID   string
	relayURL         string
	relaySecret      string
	mqttBroker       string
	mqttClientID     string
	mqttUsername     string
	mqttPassword     string
	client           mqtt.Client
	httpClient       *http.Client
	inFlight         map[string]bool
	enabled          bool
	connected        bool
	lastEventAt      *time.Time
	lastError        string
	started          bool
	observations     map[int]softwareObservationBaseline
	generation       uint64
	observationEpoch uint64
}

func newSoftwareNotificationMonitorFromEnvironment() *softwareNotificationMonitor {
	installationID := strings.TrimSpace(os.Getenv("PUSH_INSTALLATION_ID"))
	relayURL := strings.TrimSpace(os.Getenv("PUSH_RELAY_URL"))
	relaySecret := strings.TrimSpace(os.Getenv("PUSH_RELAY_SECRET"))
	monitor := &softwareNotificationMonitor{
		statePath:      getenv("PUSH_STATE_PATH", "/data/software-notifications.json"),
		installationID: installationID,
		relayURL:       relayURL,
		relaySecret:    relaySecret,
		mqttBroker:     getenv("MQTT_BROKER_URL", "tcp://mosquitto:1883"),
		mqttClientID:   getenv("MQTT_CLIENT_ID", "my-t-companion"),
		mqttUsername:   strings.TrimSpace(os.Getenv("MQTT_USERNAME")),
		mqttPassword:   strings.TrimSpace(os.Getenv("MQTT_PASSWORD")),
		httpClient:     newPushRelayHTTPClient(12 * time.Second),
		inFlight:       map[string]bool{},
		store: softwareNotificationStore{
			Cars:      map[int]carSoftwareState{},
			Delivered: map[string]string{},
		},
	}
	monitor.enabled = installationID != "" && relayURL != "" && relaySecret != ""
	monitor.load()
	monitor.loadPairing()
	return monitor
}

func (m *softwareNotificationMonitor) start() {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return
	}
	m.started = true
	enabled := m.enabled
	m.mu.Unlock()
	if !enabled {
		log.Printf("[info] vehicle software push disabled; relay pairing is not configured")
		return
	}

	options := mqtt.NewClientOptions().
		AddBroker(m.mqttBroker).
		SetClientID(m.mqttClientID).
		SetAutoReconnect(true).
		SetConnectRetry(true).
		SetConnectRetryInterval(10 * time.Second).
		SetKeepAlive(30 * time.Second).
		SetOrderMatters(true)
	if m.mqttUsername != "" {
		options.SetUsername(m.mqttUsername)
		options.SetPassword(m.mqttPassword)
	}
	options.SetConnectionLostHandler(func(client mqtt.Client, err error) {
		m.mu.Lock()
		if m.client != client {
			m.mu.Unlock()
			return
		}
		m.connected = false
		m.resetObservationBaselineLocked()
		m.lastError = err.Error()
		recordMQTTConnection("software", false)
		m.mu.Unlock()
		log.Printf("[warn] TeslaMate MQTT disconnected: %v", err)
	})
	options.SetOnConnectHandler(func(client mqtt.Client) {
		m.mu.Lock()
		if m.client != client || !m.started || !client.IsConnected() {
			m.mu.Unlock()
			client.Disconnect(250)
			return
		}
		m.resetObservationBaselineLocked()
		generation := m.generation
		epoch := beginMQTTConnection("software")
		m.mu.Unlock()
		token := client.SubscribeMultiple(softwareNotificationTopics(), m.handleMQTTMessage)
		if token.WaitTimeout(10*time.Second) && token.Error() == nil {
			m.mu.Lock()
			if m.client != client || m.generation != generation || !client.IsConnected() || !recordMQTTConnection("software", true, epoch) {
				m.mu.Unlock()
				return
			}
			m.connected = true
			m.lastError = ""
			m.mu.Unlock()
			log.Printf("[info] subscribed to TeslaMate software update MQTT topics")
			return
		}
		err := token.Error()
		if err == nil {
			err = fmt.Errorf("MQTT subscription timed out")
		}
		m.mu.Lock()
		if m.client != client || m.generation != generation || mqttConnectionEpoch("software") != epoch {
			m.mu.Unlock()
			return
		}
		m.connected = false
		m.resetObservationBaselineLocked()
		m.lastError = err.Error()
		recordMQTTConnection("software", false)
		m.mu.Unlock()
		requestMQTTBaselineRetry()
		log.Printf("[error] TeslaMate MQTT subscribe: %v", err)
	})

	client := mqtt.NewClient(options)
	m.mu.Lock()
	m.client = client
	m.mu.Unlock()
	token := client.Connect()
	if !token.WaitTimeout(15 * time.Second) {
		m.mu.Lock()
		m.lastError = "MQTT initial connection timed out"
		m.mu.Unlock()
		return
	}
	if err := token.Error(); err != nil {
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		log.Printf("[warn] TeslaMate MQTT initial connection: %v", err)
	}
}

func softwareNotificationTopics() map[string]byte {
	return teslaMateMQTTTopics([]string{
		"display_name", "version", "update_available", "update_version",
		"software_update", "download_perc", "install_perc", "state",
	})
}

// A new fleet member may publish before the DB inventory refresh completes.
// Resubscribe for its retained baseline without invalidating other cars' evidence.
func (m *softwareNotificationMonitor) refreshFleetSubscription() {
	m.mu.Lock()
	client, generation := m.client, m.generation
	epoch := mqttConnectionEpoch("software")
	m.mu.Unlock()
	if client == nil || !client.IsConnected() {
		return
	}
	token := client.SubscribeMultiple(softwareNotificationTopics(), m.handleMQTTMessage)
	if !token.WaitTimeout(5*time.Second) || token.Error() != nil {
		requestMQTTBaselineRetry()
		log.Printf("[warn] software fleet baseline subscription did not complete")
		return
	}
	m.mu.Lock()
	if m.client != client || m.generation != generation || !client.IsConnected() || !recordMQTTConnection("software", true, epoch) {
		m.mu.Unlock()
		return
	}
	m.connected = true
	m.lastError = ""
	m.mu.Unlock()
}

// Preserve notification dedupe history, but do not let a removed/disabled car's
// last state become the baseline if that source-local ID is enabled again.
func (m *softwareNotificationMonitor) reconcileFleet(cars map[int]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	for carID := range m.store.Cars {
		if !cars[carID] {
			delete(m.store.Cars, carID)
			delete(m.observations, carID)
			changed = true
		}
	}
	for carID := range m.observations {
		if !cars[carID] {
			delete(m.observations, carID)
		}
	}
	if changed {
		_ = m.saveLocked()
	}
}

func (m *softwareNotificationMonitor) configure(pairing softwarePushPairing) error {
	if len(pairing.InstallationID) != 48 {
		return fmt.Errorf("missing pairing values")
	}
	if _, err := hex.DecodeString(pairing.InstallationID); err != nil {
		return fmt.Errorf("invalid installation ID")
	}
	secret, err := hex.DecodeString(pairing.RelaySecret)
	if err != nil || len(secret) != 32 {
		return fmt.Errorf("invalid relay secret")
	}
	relayURL, err := url.Parse(pairing.RelayURL)
	if err != nil || !isTrustedSoftwarePushRelayURL(relayURL.String()) {
		return fmt.Errorf("untrusted relay URL")
	}
	m.mu.Lock()
	samePairing := m.installationID == pairing.InstallationID &&
		m.relayURL == pairing.RelayURL &&
		m.relaySecret == pairing.RelaySecret
	m.installationID = pairing.InstallationID
	m.relayURL = pairing.RelayURL
	m.relaySecret = pairing.RelaySecret
	m.enabled = true
	path := m.pairingPath()
	data, err := json.Marshal(pairing)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0700)
	}
	if err == nil {
		err = os.WriteFile(path+".tmp", data, 0600)
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if samePairing && m.started {
		m.mu.Unlock()
		return nil
	}
	oldClient := m.client
	m.client = nil
	m.connected = false
	m.started = false
	m.mu.Unlock()
	if oldClient != nil && oldClient.IsConnected() {
		oldClient.Disconnect(250)
	}
	m.start()
	return nil
}

func (m *softwareNotificationMonitor) loadPairing() {
	data, err := os.ReadFile(m.pairingPath())
	if err != nil {
		return
	}
	var pairing softwarePushPairing
	if json.Unmarshal(data, &pairing) != nil || pairing.InstallationID == "" ||
		pairing.RelayURL == "" || pairing.RelaySecret == "" {
		return
	}
	m.installationID = pairing.InstallationID
	m.relayURL = pairing.RelayURL
	m.relaySecret = pairing.RelaySecret
	m.enabled = true
}

func (m *softwareNotificationMonitor) pairingPath() string {
	return filepath.Join(filepath.Dir(m.statePath), "software-push-pairing.json")
}

func (m *softwareNotificationMonitor) stop() {
	m.mu.Lock()
	client := m.client
	m.client = nil
	m.connected = false
	m.started = false
	m.resetObservationBaselineLocked()
	recordMQTTConnection("software", false)
	m.mu.Unlock()
	if client != nil && client.IsConnected() {
		client.Disconnect(250)
	}
}

func (m *softwareNotificationMonitor) handleMQTTMessage(_ mqtt.Client, message mqtt.Message) {
	at := time.Now().UTC()
	carID, field, ok := acceptTeslaMateMQTTMessageAt(message, at, "software")
	if !ok || message.Duplicate() {
		return
	}
	switch field {
	case "display_name", "version", "update_available", "update_version", "software_update", "download_perc", "install_perc", "state":
	default:
		return
	}
	m.observeMessage(carID, field, strings.TrimSpace(string(message.Payload())), at, message.Retained())
}

func (m *softwareNotificationMonitor) observe(carID int, field, value string, observedAt time.Time) {
	m.observeMessage(carID, field, value, observedAt, false)
}

func (m *softwareNotificationMonitor) resetObservationBaselineLocked() {
	m.observations = map[int]softwareObservationBaseline{}
	m.generation++
}

func (m *softwareNotificationMonitor) observeMessage(carID int, field, value string, observedAt time.Time, retained bool) {
	m.mu.Lock()
	if m.observations == nil {
		m.observations = map[int]softwareObservationBaseline{}
	}
	state := m.store.Cars[carID]
	previous := state
	baseline, hasBaseline := m.observations[carID]
	if !hasBaseline {
		m.observationEpoch++
		baseline.Epoch = m.observationEpoch
	}
	var eventType, eventVersion string
	switch field {
	case "display_name":
		state.DisplayName = normalizedMQTTValue(value)
	case "version":
		if !baseline.AggregateSeen {
			state.Version = normalizedMQTTValue(value)
			_, comparable := softwareVersionIsNewer(state.Version, previous.Version)
			if !retained && baseline.VersionKnown && comparable && softwareVersionIdentity(previous.Version) != softwareVersionIdentity(state.Version) {
				eventType, eventVersion = "update_installed", state.Version
			}
			_, baseline.VersionKnown = softwareVersionIsNewer(state.Version, state.Version)
		}
	case "update_available":
		if !baseline.AggregateSeen {
			parsed := parseMQTTBool(value)
			baseline.AvailableKnown = parsed != nil
			state.UpdateAvailable = parsed != nil && *parsed
			// Separate scalar topics cannot prove that a version received before
			// this availability transition belongs to it. Require a subsequent
			// live version; the aggregate path avoids this conservative omission.
			baseline.LiveUpdateVersion = ""
			state.UpdateAvailabilityStatus = "unconfirmed"
			if parsed != nil && !*parsed {
				state.UpdateAvailabilityStatus = "not_available"
			}
		}
	case "update_version":
		if !baseline.AggregateSeen {
			state.UpdateVersion = normalizedMQTTValue(value)
			if retained {
				baseline.LiveUpdateVersion = ""
			} else if baseline.AvailableKnown && state.UpdateAvailable {
				baseline.LiveUpdateVersion = state.UpdateVersion
			} else {
				baseline.LiveUpdateVersion = ""
			}
		}
	case "software_update":
		var aggregate struct {
			InstalledVersion *string `json:"installed_version"`
			LatestVersion    *string `json:"latest_version"`
		}
		baseline.AggregateSeen = true
		if json.Unmarshal([]byte(value), &aggregate) != nil || aggregate.InstalledVersion == nil || aggregate.LatestVersion == nil ||
			normalizedMQTTValue(*aggregate.InstalledVersion) == "" || normalizedMQTTValue(*aggregate.LatestVersion) == "" {
			baseline.AggregateInitialized = false
			state.Version, state.UpdateVersion, state.UpdateAvailable = "", "", false
			state.UpdateAvailabilityStatus = "unconfirmed"
			break
		}
		state.Version = normalizedMQTTValue(*aggregate.InstalledVersion)
		state.UpdateVersion = normalizedMQTTValue(*aggregate.LatestVersion)
		newer, comparable := softwareVersionIsNewer(state.UpdateVersion, state.Version)
		state.UpdateAvailable = comparable && newer
		state.UpdateAvailabilityStatus = "unconfirmed"
		if comparable {
			state.UpdateAvailabilityStatus = "not_available"
			if newer {
				state.UpdateAvailabilityStatus = "available"
			}
		}
		if softwareVersionIdentity(state.UpdateVersion) == softwareVersionIdentity(state.Version) {
			state.UpdateVersion = ""
		}
		if !retained && baseline.AggregateInitialized {
			// Installed progress wins when the same publication remembers an
			// older latest-version field. A later update requires its own change.
			_, installedComparable := softwareVersionIsNewer(state.Version, previous.Version)
			if installedComparable && softwareVersionIdentity(previous.Version) != softwareVersionIdentity(state.Version) {
				eventType, eventVersion = "update_installed", state.Version
			} else if state.UpdateAvailable && (!previous.UpdateAvailable || softwareVersionIdentity(previous.UpdateVersion) != softwareVersionIdentity(state.UpdateVersion)) {
				eventType, eventVersion = "update_available", state.UpdateVersion
			}
		}
		baseline.AggregateInitialized = comparable
	case "download_perc":
		if n, ok := softwarePercent(value); ok {
			state.DownloadPercent = int(n)
		}
	case "install_perc":
		if n, ok := softwarePercent(value); ok {
			state.InstallPercent = int(n)
		}
	case "state": // installation phase is handled by the lifecycle recorder
	default:
		m.mu.Unlock()
		return
	}
	// Legacy availability needs a live version observed in this connection. An
	// availability=true message alone must never reuse an old retained version.
	if !retained && !baseline.AggregateSeen && field == "update_version" &&
		baseline.AvailableKnown && state.UpdateAvailable && baseline.LiveUpdateVersion != "" &&
		softwareVersionIdentity(baseline.LiveUpdateVersion) != softwareVersionIdentity(state.Version) {
		if newer, known := softwareVersionIsNewer(baseline.LiveUpdateVersion, state.Version); known && newer {
			state.UpdateAvailabilityStatus = "available"
			eventType, eventVersion = "update_available", baseline.LiveUpdateVersion
		}
	}
	state.observeLifecycle(field, value, observedAt, retained)
	m.observations[carID] = baseline
	m.store.Cars[carID] = state
	_ = m.saveLocked()
	if eventType == "" {
		m.mu.Unlock()
		return
	}
	originID := fmt.Sprintf("%d:%s:%s", carID, eventType, eventVersion)
	if _, delivered := m.store.Delivered[originID]; delivered {
		m.mu.Unlock()
		return
	}
	if m.inFlight[originID] {
		m.mu.Unlock()
		return
	}
	m.inFlight[originID] = true
	generation := m.generation
	m.mu.Unlock()

	go m.fanOutSoftware(originID, carID, state, eventType, eventVersion, observedAt, generation, baseline.Epoch)
}

func (m *softwareNotificationMonitor) fanOutSoftware(
	originID string,
	carID int,
	state carSoftwareState,
	eventType, eventVersion string,
	observedAt time.Time,
	generation uint64,
	observationEpoch uint64,
) {
	defer func() {
		m.mu.Lock()
		delete(m.inFlight, originID)
		m.mu.Unlock()
	}()
	subs := []pushSubscriber{}
	if pushRegistry != nil {
		subs = pushRegistry.matching(carID, func(s pushSubscriber) bool { return s.wantsSoftwareUpdate(carID) })
	} else if m.installationID != "" {
		subs = []pushSubscriber{{
			InstallationID: m.installationID,
			RelayURL:       m.relayURL,
			RelaySecret:    m.relaySecret,
			SoftwareUpdate: true,
			Status:         pushStatusActive,
		}}
	}
	deliveredAll := len(subs) > 0
	for _, sub := range subs {
		m.mu.Lock()
		baseline, known := m.observations[carID]
		current := m.generation == generation && known && baseline.Epoch == observationEpoch
		m.mu.Unlock()
		if !current {
			return
		}
		event := m.makeEvent(sub.InstallationID, sub.SourceID, carID, state, eventType, eventVersion, observedAt)
		if err := m.deliverTo(sub, *event); err != nil {
			log.Printf("[warn] software fan-out installation=%s: %v", sub.InstallationID[:8], err)
			deliveredAll = false
			continue
		}
	}
	if !deliveredAll {
		return
	}
	m.mu.Lock()
	m.store.Delivered[originID] = observedAt.Format(time.RFC3339)
	m.lastError = ""
	now := time.Now().UTC()
	m.lastEventAt = &now
	_ = m.saveLocked()
	m.mu.Unlock()
}

func (m *softwareNotificationMonitor) makeEvent(
	installationID string,
	sourceID string,
	carID int,
	state carSoftwareState,
	eventType, eventVersion string,
	observedAt time.Time,
) *softwareNotificationEvent {
	idInput := fmt.Sprintf("%s:%s:%d:%s:%s", installationID, sourceID, carID, eventType, eventVersion)
	idHash := sha256.Sum256([]byte(idInput))
	return &softwareNotificationEvent{
		EventID:        hex.EncodeToString(idHash[:16]),
		InstallationID: installationID,
		SourceID:       sourceID,
		CarID:          carID,
		VehicleName:    state.DisplayName,
		Type:           eventType,
		CurrentVersion: state.Version,
		UpdateVersion:  state.UpdateVersion,
		ObservedAt:     observedAt.Format(time.RFC3339),
	}
}

func (m *softwareNotificationMonitor) deliverTo(sub pushSubscriber, event softwareNotificationEvent) error {
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if pushRegistry != nil {
		return pushRegistry.deliverJSON(sub, payload)
	}
	signature := hmac.New(sha256.New, relaySecretBytes(sub.RelaySecret))
	_, _ = signature.Write(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, officialSoftwarePushRelayURL, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-My-T-Installation", sub.InstallationID)
	request.Header.Set("X-My-T-Signature", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	response, err := m.httpClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("relay returned HTTP %d", response.StatusCode)
	}
	return nil
}

func relaySecretBytes(value string) []byte {
	if decoded, err := hex.DecodeString(value); err == nil && len(decoded) >= 16 {
		return decoded
	}
	return []byte(value)
}

func (m *softwareNotificationMonitor) carState(carID int) carSoftwareState {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.store.Cars[carID]
	state.Episodes = append([]softwareUpdateEpisode(nil), state.Episodes...)
	baseline, known := m.observations[carID]
	if !known || baseline.AggregateSeen && !baseline.AggregateInitialized ||
		!baseline.AggregateSeen && !baseline.AvailableKnown {
		state.UpdateAvailable = false
		state.UpdateAvailabilityStatus = "unconfirmed"
	}
	return state
}

func (m *softwareNotificationMonitor) status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := map[string]any{
		"enabled":          m.enabled,
		"mqtt_connected":   m.connected,
		"delivery_mode":    "developer_operated_apns_relay",
		"privacy_mode":     "no_vin_location_or_teslamate_credentials",
		"tracked_cars":     len(m.store.Cars),
		"delivered_events": len(m.store.Delivered),
	}
	if m.lastEventAt != nil {
		result["last_delivered_at"] = m.lastEventAt.Format(time.RFC3339)
	}
	if m.lastError != "" {
		result["last_error"] = m.lastError
	}
	return result
}

func (m *softwareNotificationMonitor) load() {
	data, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var stored softwareNotificationStore
	if json.Unmarshal(data, &stored) == nil {
		if stored.Cars != nil {
			m.store.Cars = stored.Cars
		}
		if stored.Delivered != nil {
			m.store.Delivered = stored.Delivered
		}
		pruneTimestampMap(m.store.Delivered, time.Now().UTC(), softwareDeliveredRetention, softwareDeliveredMaximum)
	}
}

func (m *softwareNotificationMonitor) saveLocked() error {
	pruneTimestampMap(m.store.Delivered, time.Now().UTC(), softwareDeliveredRetention, softwareDeliveredMaximum)
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0700); err != nil {
		return err
	}
	data, err := json.Marshal(m.store)
	if err != nil {
		return err
	}
	temp := m.statePath + ".tmp"
	if err := os.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return os.Rename(temp, m.statePath)
}

func normalizedMQTTValue(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "nil", "null", "unknown":
		return ""
	default:
		return strings.TrimSpace(value)
	}
}

// TeslaMate's installed string can include a build hash while latest is the
// first token. Hash-only changes are not software installations.
func softwareVersionIdentity(value string) string {
	parts := strings.Fields(normalizedMQTTValue(value))
	if len(parts) == 0 {
		return ""
	}
	return parts[0]
}

// Do not invent an ordering for unrecognized labels. Numeric dotted versions
// establish that a remembered latest value is genuinely ahead of installed.
func softwareVersionIsNewer(latest, installed string) (bool, bool) {
	parse := func(raw string) ([]uint64, bool) {
		parts := strings.Split(softwareVersionIdentity(raw), ".")
		if len(parts) < 2 || len(parts) > 8 {
			return nil, false
		}
		values := make([]uint64, len(parts))
		for i, part := range parts {
			if part == "" {
				return nil, false
			}
			for _, char := range part {
				if char < '0' || char > '9' {
					return nil, false
				}
			}
			value, err := strconv.ParseUint(part, 10, 32)
			if err != nil {
				return nil, false
			}
			values[i] = value
		}
		return values, true
	}
	left, leftOK := parse(latest)
	right, rightOK := parse(installed)
	if !leftOK || !rightOK {
		return false, false
	}
	for i := 0; i < len(left) || i < len(right); i++ {
		var l, r uint64
		if i < len(left) {
			l = left[i]
		}
		if i < len(right) {
			r = right[i]
		}
		if l != r {
			return l > r, true
		}
	}
	return false, true
}

func collapsedDisplayName(value string) string {
	return strings.Join(strings.Fields(normalizedMQTTValue(value)), " ")
}
