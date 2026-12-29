package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	defaultParkingEventRetentionDays = 0
	defaultParkingEventMaximum       = 50000
	parkingEventPersistenceDelay     = 50 * time.Millisecond
	maximumParkingCurrentCars        = 256
)

type parkingObservedEvent struct {
	ID              string   `json:"id"`
	CarID           int      `json:"car_id"`
	Type            string   `json:"type"`
	Field           string   `json:"field"`
	Value           string   `json:"value"`
	ObservedAt      string   `json:"observed_at"`
	BatteryLevel    *int     `json:"battery_level,omitempty"`
	RatedRangeKM    *float64 `json:"rated_battery_range_km,omitempty"`
	ChargingState   string   `json:"charging_state,omitempty"`
	ChargeCable     string   `json:"charge_cable,omitempty"`
	ObservationMode string   `json:"observation_mode"`
}

type parkingEventCarState struct {
	Values       map[string]string `json:"values"`
	BatteryLevel *int              `json:"battery_level,omitempty"`
	RatedRangeKM *float64          `json:"rated_battery_range_km,omitempty"`
}

type parkingEventStore struct {
	Cars         map[int]parkingEventCarState  `json:"cars"`
	Events       []parkingObservedEvent        `json:"events"`
	DoorReceipts map[string]parkingDoorReceipt `json:"door_receipts,omitempty"`
}

type parkingDoorReceipt struct {
	CarID            int    `json:"car_id"`
	Field            string `json:"field"`
	ReceivedCount    int    `json:"received_count"`
	StoredEventCount int    `json:"stored_event_count"`
	LastReceivedAt   string `json:"last_received_at,omitempty"`
	LastStoredAt     string `json:"last_stored_at,omitempty"`
	LastValue        string `json:"last_value,omitempty"`
	BaselineOnly     bool   `json:"baseline_only"`
}

var namedDoorMQTTFields = []string{
	"driver_front_door_open",
	"driver_rear_door_open",
	"passenger_front_door_open",
	"passenger_rear_door_open",
}

type parkingEventMonitor struct {
	visits        *visitArchive
	mu            sync.RWMutex
	statePath     string
	retentionDays int
	maximumEvents int
	mqttBroker    string
	mqttClientID  string
	mqttUsername  string
	mqttPassword  string
	client        mqtt.Client
	connected     bool
	lastError     string
	store         parkingEventStore
	persistCh     chan struct{}
	persistStopCh chan struct{}
	persistDoneCh chan struct{}
	baselines     map[int]map[string]bool
	lastReceipt   map[int]time.Time
}

func newParkingEventMonitorFromEnvironment() *parkingEventMonitor {
	retention := defaultParkingEventRetentionDays
	if parsed, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PARKING_EVENT_RETENTION_DAYS"))); err == nil &&
		(parsed == 0 || (parsed >= 30 && parsed <= 3650)) {
		retention = parsed
	}
	maximum := defaultParkingEventMaximum
	if parsed, err := strconv.Atoi(strings.TrimSpace(os.Getenv("PARKING_EVENT_MAX_EVENTS"))); err == nil &&
		parsed >= 1000 && parsed <= 500000 {
		maximum = parsed
	}
	monitor := &parkingEventMonitor{
		statePath:     getenv("PARKING_EVENT_STATE_PATH", "/data/parking-events.json"),
		retentionDays: retention,
		maximumEvents: maximum,
		mqttBroker:    getenv("MQTT_BROKER_URL", "tcp://mosquitto:1883"),
		mqttClientID:  getenv("MQTT_CLIENT_ID", "my-t-companion") + "-parking-events",
		mqttUsername:  strings.TrimSpace(os.Getenv("MQTT_USERNAME")),
		mqttPassword:  strings.TrimSpace(os.Getenv("MQTT_PASSWORD")),
		store: parkingEventStore{
			Cars:   map[int]parkingEventCarState{},
			Events: []parkingObservedEvent{},
		},
	}
	if enabled, err := strconv.ParseBool(getenv("VISIT_HISTORY_ENABLED", "true")); err == nil && enabled {
		monitor.visits = openVisitArchive(filepath.Dir(monitor.statePath), retention)
	}
	monitor.load()
	return monitor
}

func (m *parkingEventMonitor) start() {
	m.startPersistenceWorker()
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
		m.resetMQTTBaselineLocked()
		recordMQTTConnection("parking", false)
		m.connected = false
		m.lastError = err.Error()
		m.mu.Unlock()
		log.Printf("[warn] parking-event MQTT disconnected: %v", err)
	})
	options.SetOnConnectHandler(func(client mqtt.Client) {
		m.mu.Lock()
		if m.client != client || !client.IsConnected() {
			m.mu.Unlock()
			return
		}
		m.resetMQTTBaselineLocked()
		epoch := beginMQTTConnection("parking")
		m.mu.Unlock()
		topics := teslaMateMQTTTopics(parkingEventMQTTFields)
		token := client.SubscribeMultiple(topics, m.handleMQTTMessage)
		if token.WaitTimeout(10*time.Second) && token.Error() == nil {
			m.mu.Lock()
			if m.client != client || !client.IsConnected() || !recordMQTTConnection("parking", true, epoch) {
				m.mu.Unlock()
				return
			}
			m.connected = true
			m.lastError = ""
			m.mu.Unlock()
			log.Printf("[info] subscribed to TeslaMate parking-event MQTT topics")
			return
		}
		err := token.Error()
		if err == nil {
			err = fmt.Errorf("MQTT parking-event subscription timed out")
		}
		m.mu.Lock()
		if m.client != client || mqttConnectionEpoch("parking") != epoch {
			m.mu.Unlock()
			return
		}
		m.connected = false
		m.lastError = err.Error()
		m.mu.Unlock()
		requestMQTTBaselineRetry()
	})
	client := mqtt.NewClient(options)
	m.mu.Lock()
	m.client = client
	m.mu.Unlock()
	token := client.Connect()
	if !token.WaitTimeout(15 * time.Second) {
		m.mu.Lock()
		m.lastError = "MQTT parking-event connection timed out"
		m.mu.Unlock()
		return
	}
	if err := token.Error(); err != nil {
		m.mu.Lock()
		m.lastError = err.Error()
		m.mu.Unlock()
		log.Printf("[warn] TeslaMate parking-event MQTT initial connection: %v", err)
	}
}

func (m *parkingEventMonitor) stop() {
	m.mu.Lock()
	recordMQTTConnection("parking", false)
	client := m.client
	m.client = nil
	m.connected = false
	m.baselines = nil
	m.mu.Unlock()
	if client != nil && client.IsConnected() {
		client.Disconnect(250)
	}
	m.stopPersistenceWorker()
	if m.visits != nil {
		m.visits.flush()
	}
}

func (m *parkingEventMonitor) refreshFleetSubscription() {
	m.mu.RLock()
	client := m.client
	m.mu.RUnlock()
	if client == nil || !client.IsConnected() {
		return
	}
	epoch := mqttConnectionEpoch("parking")
	token := client.SubscribeMultiple(teslaMateMQTTTopics(parkingEventMQTTFields), m.handleMQTTMessage)
	if !token.WaitTimeout(10*time.Second) || token.Error() != nil {
		m.mu.Lock()
		if m.client != client || mqttConnectionEpoch("parking") != epoch {
			m.mu.Unlock()
			return
		}
		m.lastError = "MQTT parking-event fleet subscription failed"
		m.mu.Unlock()
		requestMQTTBaselineRetry()
		return
	}
	m.mu.Lock()
	if m.client != client || !client.IsConnected() || !recordMQTTConnection("parking", true, epoch) {
		m.mu.Unlock()
		return
	}
	m.connected = true
	if m.lastError == "MQTT parking-event fleet subscription failed" || m.lastError == "MQTT parking-event subscription timed out" {
		m.lastError = ""
	}
	m.mu.Unlock()
}

func (m *parkingEventMonitor) reconcileFleet(cars map[int]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.store.Cars {
		if cars[id] {
			continue
		}
		delete(m.store.Cars, id)
		delete(m.baselines, id)
		delete(m.lastReceipt, id)
	}
	for key, receipt := range m.store.DoorReceipts {
		if !cars[receipt.CarID] {
			delete(m.store.DoorReceipts, key)
		}
	}
	m.persistLocked()
}

var parkingEventMQTTFields = []string{
	"active_route",
	"state",
	"scheduled_charging_start_time",
	"battery_level",
	"rated_battery_range_km",
	"plugged_in",
	"charging_state",
	"conn_charge_cable",
	"locked",
	"sentry_mode",
	"windows_open",
	"driver_front_window_open",
	"driver_rear_window_open",
	"passenger_front_window_open",
	"passenger_rear_window_open",
	"sun_roof_state",
	"sun_roof_installed",
	"sun_roof_percent_open",
	"service_mode",
	"doors_open",
	"driver_front_door_open",
	"driver_rear_door_open",
	"passenger_front_door_open",
	"passenger_rear_door_open",
	"trunk_open",
	"frunk_open",
	"is_climate_on",
	"is_preconditioning",
	"battery_heater",
	"charge_port_door_open",
}

func (m *parkingEventMonitor) handleMQTTMessage(_ mqtt.Client, message mqtt.Message) {
	carID, field, ok := acceptTeslaMateMQTTMessage(message, "parking")
	if !ok || message.Duplicate() {
		return
	}
	now := time.Now().UTC()
	if m.visits != nil {
		m.visits.observe(carID, field, string(message.Payload()), now, message.Retained())
	}
	if field != "active_route" {
		m.observeMessage(carID, field, string(message.Payload()), now, message.Retained())
	}
}

func (m *parkingEventMonitor) observe(carID int, field, rawValue string, observedAt time.Time) {
	m.observeMessage(carID, field, rawValue, observedAt, false)
}

func (m *parkingEventMonitor) resetMQTTBaseline() {
	m.mu.Lock()
	m.resetMQTTBaselineLocked()
	m.mu.Unlock()
}

func (m *parkingEventMonitor) resetMQTTBaselineLocked() {
	m.baselines = nil
}

func (m *parkingEventMonitor) observeMessage(carID int, field, rawValue string, observedAt time.Time, retained bool) {
	value := strings.ToLower(normalizedMQTTValue(rawValue))
	if field == "scheduled_charging_start_time" {
		value = normalizedMQTTValue(rawValue)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.boundCurrentCarsLocked(carID, observedAt)
	if m.baselines == nil {
		m.baselines = map[int]map[string]bool{}
	}
	if m.baselines[carID] == nil {
		m.baselines[carID] = map[string]bool{}
	}

	state := m.store.Cars[carID]
	if state.Values == nil {
		state.Values = map[string]string{}
	}
	// A null-only scalar receipt still owns a current-cache slot. Otherwise its
	// baseline/receipt maps could grow while Cars remained empty.
	m.store.Cars[carID] = state
	switch field {
	case "battery_level":
		parsed := parseBoundedInt(value, 0, 100)
		if equalParkingInt(state.BatteryLevel, parsed) {
			return
		}
		state.BatteryLevel = parsed
		m.store.Cars[carID] = state
		m.persistLocked()
		return
	case "rated_battery_range_km":
		parsed := parseBoundedFloat(value, 0, 1000)
		if equalParkingFloat(state.RatedRangeKM, parsed) {
			return
		}
		state.RatedRangeKM = parsed
		m.store.Cars[carID] = state
		m.persistLocked()
		return
	}

	previous := state.Values[field]
	initialized := m.baselines[carID][field]
	known := parkingEventValueKnown(field, value)
	m.baselines[carID][field] = known
	state.Values[field] = value
	m.store.Cars[carID] = state

	// Retained MQTT values arrive at every subscription. The first observation
	// establishes a baseline only; it must never be presented as a transition.
	if retained || !known || !initialized {
		if isNamedDoorField(field) {
			m.recordDoorReceiptLocked(carID, field, value, observedAt, false, true)
		}
		m.persistLocked()
		return
	}
	if previous == value {
		if isNamedDoorField(field) {
			m.recordDoorReceiptLocked(carID, field, value, observedAt, false, false)
			m.persistLocked()
		}
		return
	}
	eventType := parkingEventType(field, previous, value)
	if eventType == "" {
		if isNamedDoorField(field) {
			m.recordDoorReceiptLocked(carID, field, value, observedAt, false, false)
		}
		m.persistLocked()
		return
	}
	event := parkingObservedEvent{
		ID:              fmt.Sprintf("%d-%d-%s", carID, observedAt.UnixNano(), eventType),
		CarID:           carID,
		Type:            eventType,
		Field:           field,
		Value:           value,
		ObservedAt:      observedAt.Format(time.RFC3339Nano),
		BatteryLevel:    cloneParkingInt(state.BatteryLevel),
		RatedRangeKM:    cloneFloat(state.RatedRangeKM),
		ChargingState:   state.Values["charging_state"],
		ChargeCable:     state.Values["conn_charge_cable"],
		ObservationMode: "teslamate_mqtt_first_observed",
	}
	m.store.Events = append(m.store.Events, event)
	m.pruneLocked(observedAt)
	if isNamedDoorField(field) {
		m.recordDoorReceiptLocked(carID, field, value, observedAt, true, false)
	}
	m.persistLocked()
}

func parkingEventValueKnown(field, value string) bool {
	switch field {
	case "state":
		return value == "online" || value == "suspended" || value == "asleep" || value == "offline" || value == "driving" || value == "charging" || value == "updating"
	case "scheduled_charging_start_time":
		_, err := time.Parse(time.RFC3339Nano, value)
		return err == nil
	case "charging_state":
		switch value {
		case "disconnected", "starting", "charging", "stopped", "complete", "nopower":
			return true
		}
	case "sun_roof_state":
		return value == "open" || value == "vent" || value == "moving" || value == "closed"
	default:
		return value == "true" || value == "false"
	}
	return false
}

// Bound only disposable current caches; historical events keep their own policy.
func (m *parkingEventMonitor) boundCurrentCarsLocked(carID int, observedAt time.Time) {
	if m.lastReceipt == nil {
		m.lastReceipt = map[int]time.Time{}
	}
	for {
		_, exists := m.store.Cars[carID]
		if len(m.store.Cars) <= maximumParkingCurrentCars && (len(m.store.Cars) < maximumParkingCurrentCars || exists) {
			break
		}
		oldestID := 0
		var oldest time.Time
		for id := range m.store.Cars {
			at := m.lastReceipt[id]
			if oldestID == 0 || at.Before(oldest) || (at.Equal(oldest) && id < oldestID) {
				oldestID, oldest = id, at
			}
		}
		delete(m.store.Cars, oldestID)
		delete(m.baselines, oldestID)
		delete(m.lastReceipt, oldestID)
		for _, field := range namedDoorMQTTFields {
			delete(m.store.DoorReceipts, doorReceiptKey(oldestID, field))
		}
	}
	m.lastReceipt[carID] = observedAt
}

func parkingEventType(field, previous, value string) string {
	switch field {
	case "plugged_in":
		if value == "true" {
			return "plug_connected"
		}
		if value == "false" {
			return "plug_disconnected"
		}
	case "charging_state":
		return parkingChargingEventType(previous, value)
	case "locked":
		if value == "true" {
			return "vehicle_locked"
		}
		if value == "false" {
			return "vehicle_unlocked"
		}
	case "sentry_mode":
		return boolEvent(value, "sentry_enabled", "sentry_disabled")
	case "windows_open":
		return boolEvent(value, "windows_opened", "windows_closed")
	case "driver_front_window_open":
		return boolEvent(value, "driver_front_window_opened", "driver_front_window_closed")
	case "driver_rear_window_open":
		return boolEvent(value, "driver_rear_window_opened", "driver_rear_window_closed")
	case "passenger_front_window_open":
		return boolEvent(value, "passenger_front_window_opened", "passenger_front_window_closed")
	case "passenger_rear_window_open":
		return boolEvent(value, "passenger_rear_window_opened", "passenger_rear_window_closed")
	case "service_mode":
		return boolEvent(value, "service_mode_started", "service_mode_ended")
	case "sun_roof_state":
		switch value {
		case "open", "vent", "moving":
			return "sunroof_opened"
		case "closed":
			return "sunroof_closed"
		}
	case "doors_open":
		return boolEvent(value, "doors_opened", "doors_closed")
	case "driver_front_door_open":
		return boolEvent(value, "driver_front_door_opened", "driver_front_door_closed")
	case "driver_rear_door_open":
		return boolEvent(value, "driver_rear_door_opened", "driver_rear_door_closed")
	case "passenger_front_door_open":
		return boolEvent(value, "passenger_front_door_opened", "passenger_front_door_closed")
	case "passenger_rear_door_open":
		return boolEvent(value, "passenger_rear_door_opened", "passenger_rear_door_closed")
	case "trunk_open":
		return boolEvent(value, "trunk_opened", "trunk_closed")
	case "frunk_open":
		return boolEvent(value, "frunk_opened", "frunk_closed")
	case "is_climate_on":
		return boolEvent(value, "climate_started", "climate_stopped")
	case "is_preconditioning":
		return boolEvent(value, "preconditioning_started", "preconditioning_stopped")
	case "battery_heater":
		return boolEvent(value, "battery_heating_started", "battery_heating_stopped")
	case "charge_port_door_open":
		return boolEvent(value, "charge_port_opened", "charge_port_closed")
	}
	return ""
}

func parkingChargingEventType(previous, current string) string {
	switch current {
	case "charging":
		if previous != "charging" {
			return "charging_started"
		}
	case "complete":
		if previous != "complete" {
			return "charging_completed"
		}
	case "stopped":
		// Plugged/waiting is not a charge stop. Only a real charging interval
		// may emit charging_stopped.
		if previous == "charging" {
			return "charging_stopped"
		}
	case "nopower":
		if previous != "nopower" {
			return "charging_no_power"
		}
	}
	return ""
}

func isNamedDoorField(field string) bool {
	switch field {
	case "driver_front_door_open", "driver_rear_door_open",
		"passenger_front_door_open", "passenger_rear_door_open":
		return true
	default:
		return false
	}
}

func doorReceiptKey(carID int, field string) string {
	return strconv.Itoa(carID) + ":" + field
}

func (m *parkingEventMonitor) recordDoorReceiptLocked(carID int, field, value string, observedAt time.Time, stored, baseline bool) {
	if m.store.DoorReceipts == nil {
		m.store.DoorReceipts = map[string]parkingDoorReceipt{}
	}
	key := doorReceiptKey(carID, field)
	rec := m.store.DoorReceipts[key]
	rec.CarID = carID
	rec.Field = field
	rec.ReceivedCount++
	rec.LastReceivedAt = observedAt.Format(time.RFC3339Nano)
	rec.LastValue = value
	if stored {
		rec.StoredEventCount++
		rec.LastStoredAt = rec.LastReceivedAt
		rec.BaselineOnly = false
	} else if rec.StoredEventCount == 0 {
		rec.BaselineOnly = baseline || rec.BaselineOnly
	}
	m.store.DoorReceipts[key] = rec
}

func (m *parkingEventMonitor) mqttConnected() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.connected
}

func (m *parkingEventMonitor) doorDiagnostics(carID int) []parkingDoorReceipt {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]parkingDoorReceipt, 0, len(namedDoorMQTTFields))
	for _, field := range namedDoorMQTTFields {
		rec, ok := m.store.DoorReceipts[doorReceiptKey(carID, field)]
		if !ok {
			rec = parkingDoorReceipt{CarID: carID, Field: field}
		}
		out = append(out, rec)
	}
	return out
}

func boolEvent(value, trueEvent, falseEvent string) string {
	if value == "true" {
		return trueEvent
	}
	if value == "false" {
		return falseEvent
	}
	return ""
}

func (m *parkingEventMonitor) currentValues(carID int) map[string]string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.store.Cars[carID]
	if state.Values == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(state.Values))
	for key, value := range state.Values {
		out[key] = value
	}
	return out
}

func (m *parkingEventMonitor) events(carID int, startDate, endDate time.Time) []parkingObservedEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := []parkingObservedEvent{}
	for _, event := range m.store.Events {
		if event.CarID != carID {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, event.ObservedAt)
		// Inclusive end: parking sessions often end exactly on a drive start /
		// unplug observation; exclusive end dropped those boundary events.
		if err == nil && !at.Before(startDate) && !at.After(endDate) {
			result = append(result, event)
		}
	}
	return result
}

func (m *parkingEventMonitor) pruneLocked(now time.Time) {
	maximumEvents := m.maximumEvents
	if maximumEvents <= 0 {
		maximumEvents = defaultParkingEventMaximum
	}
	kept := m.store.Events[:0]
	for _, event := range m.store.Events {
		at, err := time.Parse(time.RFC3339Nano, event.ObservedAt)
		if err == nil && (m.retentionDays == 0 || !at.Before(now.AddDate(0, 0, -m.retentionDays))) {
			kept = append(kept, event)
		}
	}
	if len(kept) > maximumEvents {
		kept = kept[len(kept)-maximumEvents:]
	}
	m.store.Events = kept
}

func (m *parkingEventMonitor) load() {
	data, err := os.ReadFile(m.statePath)
	if err != nil {
		return
	}
	var stored parkingEventStore
	if json.Unmarshal(data, &stored) == nil {
		if stored.Cars != nil {
			m.store.Cars = stored.Cars
		}
		if stored.Events != nil {
			m.store.Events = stored.Events
		}
		if stored.DoorReceipts != nil {
			m.store.DoorReceipts = stored.DoorReceipts
		}
		m.pruneLocked(time.Now().UTC())
	}
}

func (m *parkingEventMonitor) saveLocked() error {
	data, err := json.Marshal(m.store)
	if err != nil {
		return err
	}
	return m.writeState(data)
}

func (m *parkingEventMonitor) persistLocked() {
	if m.persistCh == nil {
		if err := m.saveLocked(); err != nil {
			log.Printf("[warn] persist parking events: %v", err)
		}
		return
	}
	select {
	case m.persistCh <- struct{}{}:
	default:
	}
}

func (m *parkingEventMonitor) startPersistenceWorker() {
	m.mu.Lock()
	if m.persistCh != nil {
		m.mu.Unlock()
		return
	}
	requests := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	m.persistCh = requests
	m.persistStopCh = stop
	m.persistDoneCh = done
	m.mu.Unlock()

	go m.runPersistenceWorker(requests, stop, done)
}

func (m *parkingEventMonitor) stopPersistenceWorker() {
	m.mu.Lock()
	stop := m.persistStopCh
	done := m.persistDoneCh
	if stop == nil {
		m.mu.Unlock()
		return
	}
	m.persistStopCh = nil
	close(stop)
	m.mu.Unlock()

	<-done

	m.mu.Lock()
	if m.persistDoneCh == done {
		m.persistCh = nil
		m.persistDoneCh = nil
	}
	m.mu.Unlock()
}

func (m *parkingEventMonitor) runPersistenceWorker(requests <-chan struct{}, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-requests:
			timer := time.NewTimer(parkingEventPersistenceDelay)
			select {
			case <-timer.C:
				m.persistSnapshot()
			case <-stop:
				timer.Stop()
				m.persistSnapshot()
				return
			}
		case <-stop:
			m.persistSnapshot()
			return
		}
	}
}

func (m *parkingEventMonitor) persistSnapshot() {
	m.mu.RLock()
	snapshot := cloneParkingEventStore(m.store)
	m.mu.RUnlock()

	data, err := json.Marshal(snapshot)
	if err == nil {
		err = m.writeState(data)
	}
	if err != nil {
		log.Printf("[warn] persist parking events: %v", err)
	}
}

func (m *parkingEventMonitor) writeState(data []byte) error {
	if err := os.MkdirAll(filepath.Dir(m.statePath), 0700); err != nil {
		return err
	}
	temp := m.statePath + ".tmp"
	if err := os.WriteFile(temp, data, 0600); err != nil {
		return err
	}
	return os.Rename(temp, m.statePath)
}

func cloneParkingEventStore(store parkingEventStore) parkingEventStore {
	cloned := parkingEventStore{
		Cars:         make(map[int]parkingEventCarState, len(store.Cars)),
		Events:       append([]parkingObservedEvent(nil), store.Events...),
		DoorReceipts: make(map[string]parkingDoorReceipt, len(store.DoorReceipts)),
	}
	for carID, state := range store.Cars {
		values := make(map[string]string, len(state.Values))
		for field, value := range state.Values {
			values[field] = value
		}
		state.Values = values
		state.BatteryLevel = cloneParkingInt(state.BatteryLevel)
		state.RatedRangeKM = cloneFloat(state.RatedRangeKM)
		cloned.Cars[carID] = state
	}
	for key, receipt := range store.DoorReceipts {
		cloned.DoorReceipts[key] = receipt
	}
	return cloned
}

func equalParkingInt(left, right *int) bool {
	return (left == nil && right == nil) || (left != nil && right != nil && *left == *right)
}

func equalParkingFloat(left, right *float64) bool {
	return (left == nil && right == nil) || (left != nil && right != nil && *left == *right)
}

func cloneParkingInt(value *int) *int {
	if value == nil {
		return nil
	}
	cloned := *value
	return &cloned
}
