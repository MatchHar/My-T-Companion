package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

// Preferences never travel to the APNs relay. Only the selected event, time
// zone and charging metrics leave the owner's Companion.
type chargeNoticeRules struct {
	Plug         bool `json:"plug"`
	Start        bool `json:"start"`
	Estimate     bool `json:"estimate"`
	Lead         int  `json:"lead"`
	Complete     bool `json:"complete"`
	Interruption bool `json:"interruption"`
	Change       bool `json:"change"`
	Missed       bool `json:"missed"`
}
type chargePoint struct {
	Radius    int     `json:"radius,omitempty"`
	ID        string  `json:"id"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
}
type chargeCardRules struct {
	Supercharger bool `json:"supercharger"`
	Home         bool `json:"home"`
	Other        bool `json:"other"`
}

type chargeNoticePreferences struct {
	Cards        *chargeCardRules  `json:"cards,omitempty"`
	Enabled      bool              `json:"enabled"`
	Home         chargeNoticeRules `json:"home"`
	Supercharger chargeNoticeRules `json:"supercharger"`
	Other        chargeNoticeRules `json:"other"`
	Unknown      string            `json:"unknown"`
	Places       []chargePoint     `json:"places"`
	Fences       []string          `json:"fences"`
	Quiet        bool              `json:"quiet"`
	Bypass       bool              `json:"bypass"`
	Zone         string            `json:"zone"`
	Excluded     []int             `json:"excluded"`
}

func (p *chargeNoticePreferences) valid() bool {
	if p == nil {
		return true
	}
	if len(p.Places) > 20 || len(p.Fences) > 20 || len(p.Excluded) > 512 || !slices.Contains([]string{"other", "home", "off"}, p.Unknown) || p.Zone == "" || len(p.Zone) > 80 {
		return false
	}
	if _, err := time.LoadLocation(p.Zone); err != nil {
		return false
	}
	for _, v := range p.Places {
		if (v.Radius != 0 && (v.Radius < 50 || v.Radius > 500)) || math.Abs(v.Latitude) > 90 || math.Abs(v.Longitude) > 180 || len(v.ID) != 36 {
			return false
		}
	}
	for _, v := range p.Fences {
		if strings.TrimSpace(v) == "" || len(v) > 128 {
			return false
		}
	}
	for _, r := range []chargeNoticeRules{p.Home, p.Supercharger, p.Other} {
		if !slices.Contains([]int{0, 5, 10, 15, 30}, r.Lead) {
			return false
		}
	}
	return true
}
func (p *chargeNoticePreferences) applies(id int) bool {
	return p != nil && p.Enabled && !slices.Contains(p.Excluded, id)
}

type noticeSample struct {
	unhealthy, resumed bool
	provisionalPublic  bool

	name, fence, status, charger                                                 string
	lat, lon, power                                                              *float64
	soc, target                                                                  *int
	plugged                                                                      bool
	start, plug, done, lost, scheduled, eta, etaAt, fresh, lastStatus, lastPower time.Time
	samples                                                                      int
	generation                                                                   int
}

func (p *chargeNoticePreferences) location(s noticeSample) string {
	if s.charger == "supercharger" || strings.Contains(strings.ToLower(s.fence), "supercharger") || strings.Contains(s.fence, "超級充電站") || strings.Contains(s.fence, "超级充电站") {
		return "supercharger"
	}
	for _, f := range p.Fences {
		if strings.EqualFold(f, s.fence) {
			return "home"
		}
	}
	if s.lat != nil && s.lon != nil {
		for _, v := range p.Places {
			radius := v.Radius
			if radius == 0 {
				radius = 100
			}
			if math.Hypot(*s.lat-v.Latitude, (*s.lon-v.Longitude)*math.Cos(v.Latitude*math.Pi/180))*111195 <= float64(radius) {
				return "home"
			}
		}
		if len(p.Places) > 0 {
			return "other"
		}
	}
	if s.charger == "other" || s.fence != "" {
		return "other"
	}
	return p.Unknown
}
func (s *noticeSample) read(k, v string, t time.Time, retained bool) {
	v = normalizedMQTTValue(v)
	switch k {
	case "healthy":
		s.unhealthy = v != "true"
	case "display_name":
		s.name = v
	case "geofence":
		s.fence = v
	case "latitude":
		s.lat = parseBoundedFloat(v, -90, 90)
	case "longitude":
		s.lon = parseBoundedFloat(v, -180, 180)
	case "battery_level":
		s.soc = parseBoundedInt(v, 0, 100)
	case "charge_limit_soc":
		goal := parseBoundedInt(v, 1, 100)
		if s.target != nil && (goal == nil || *goal != *s.target) {
			s.clearETA()
			s.generation++
		}
		s.target = goal
	case "scheduled_charging_start_time":
		s.scheduled, _ = time.Parse(time.RFC3339, v)
	case "plugged_in":
		if v == "true" && !s.plugged && !retained {
			s.plug = t
		}
		s.plugged = v == "true"
		if !s.plugged {
			s.plug = time.Time{}
			s.lost = time.Time{}
			s.scheduled = time.Time{}
			s.clearETA()
			s.charger = ""
			s.provisionalPublic = false
		}
	case "charger_power":
		s.power = parseBoundedFloat(v, 0, 500)
		if !retained {
			s.lastPower = t
			// After a restart resume ETA tracking only on new live power.
			// A retained "Charging" snapshot alone must not generate a start.
			if s.status == "charging" && s.start.IsZero() && s.power != nil && *s.power > 0 {
				s.start = t
				s.resumed = true
			}
		}
	case "charging_state":
		status := strings.ToLower(v)
		if !retained {
			s.lastStatus = t
			if status != s.status {
				switch status {
				case "charging":
					s.start = t
					s.resumed = false
					s.done = time.Time{}
					s.lost = time.Time{}
					s.generation = 0
					s.charger = ""
					s.provisionalPublic = false
					if t.Sub(s.etaAt) > 20*time.Second {
						s.clearETA()
					}
				case "complete":
					if s.status == "charging" {
						s.done = t
					}
					s.lost = time.Time{}
					s.clearETA()
				case "nopower":
					if s.status == "charging" {
						s.lost = t
					}
					s.clearETA()
				default:
					s.lost = time.Time{}
					s.clearETA()
				}
			}
		}
		s.status = status
	case "time_to_full_charge":
		if retained {
			return
		}
		hours := parseBoundedFloat(v, 0, 168)
		if hours == nil || *hours <= 0 || math.IsNaN(*hours) {
			s.clearETA()
			return
		}
		eta := t.Add(time.Duration(*hours*3600) * time.Second)
		if math.Abs(eta.Sub(s.eta).Seconds()) > 180 {
			s.samples = 0
		}
		if t.Sub(s.etaAt) >= 5*time.Second {
			s.samples++
		}
		s.eta = eta
		s.etaAt = t
	default:
		return
	}
	if !retained && (k == "charger_power" || k == "charging_state" || k == "battery_level" || k == "time_to_full_charge") {
		s.fresh = t
	}
}
func (s *noticeSample) clearETA() { s.eta = time.Time{}; s.etaAt = time.Time{}; s.samples = 0 }

type noticeHistory struct {
	seen     map[string]int64
	estimate time.Time
	key      string
	changed  time.Time
}
type noticeCandidate struct {
	kind, place string
	at          time.Time
}

const chargeNetworkGrace = 45 * time.Second

func (h *noticeHistory) next(s noticeSample, p *chargeNoticePreferences, now time.Time) []noticeCandidate {
	if s.unhealthy {
		return nil
	}
	place := p.location(s)
	if place == "off" {
		return nil
	}
	rule := p.Other
	if place == "home" {
		rule = p.Home
	} else if place == "supercharger" {
		rule = p.Supercharger
	}
	zone, err := time.LoadLocation(p.Zone)
	if err != nil {
		return nil
	}
	hour := now.In(zone).Hour()
	quiet := p.Quiet && (hour >= 22 || hour < 7)
	if h.seen == nil {
		h.seen = map[string]int64{}
	}
	var out []noticeCandidate
	emit := func(kind string, enabled bool, at time.Time) {
		if at.IsZero() || at.After(now) || h.seen[kind] >= at.Unix() {
			return
		}
		h.seen[kind] = at.Unix()
		if enabled && (!quiet || kind == "interruption" && p.Bypass) {
			out = append(out, noticeCandidate{kind, place, at})
		}
	}
	// MQTT often precedes the first branded database sample. Don't consume
	// a one-shot event with the fallback rule while the network is pending.
	// Bound each wait by its own timestamp so the plug window cannot expire.
	pending := place == "other" && (s.charger == "" || s.provisionalPublic) && s.status == "charging" && !s.start.IsZero()
	if s.plugged && now.Sub(s.plug) >= 10*time.Second && now.Sub(s.plug) < time.Minute && (!pending || now.Sub(s.plug) >= chargeNetworkGrace) {
		emit("plug", rule.Plug, s.plug)
	}
	if now.Sub(s.fresh) > 2*time.Minute {
		return out
	}
	if s.status == "complete" && now.Sub(s.done) < 2*time.Minute {
		emit("complete", rule.Complete, s.done)
	}
	if !s.plugged && s.status != "charging" {
		return out
	}
	if s.status == "nopower" && !s.lost.IsZero() && now.Sub(s.lost) >= 45*time.Second && now.Sub(s.lost) < 3*time.Minute && s.soc != nil && s.target != nil && *s.soc < *s.target {
		emit("interruption", rule.Interruption, s.lost)
	}
	if place == "home" && s.plugged && (s.status == "stopped" || s.status == "nopower") && now.Sub(s.scheduled) >= 10*time.Minute && now.Sub(s.scheduled) < 20*time.Minute && s.start.Before(s.scheduled) && s.soc != nil && s.target != nil && *s.soc < *s.target && (s.lastStatus.After(s.scheduled) || (s.lastPower.After(s.scheduled) && s.power != nil && *s.power == 0)) {
		emit("missed", rule.Missed, s.scheduled)
	}
	if s.status != "charging" || s.start.IsZero() || s.lastPower.Before(s.start.Add(-20*time.Second)) || s.power == nil || *s.power <= 0 || now.Sub(s.start) < 10*time.Second {
		return out
	}
	if !s.resumed && now.Sub(s.start) < 2*time.Minute && (!pending || now.Sub(s.start) >= chargeNetworkGrace) {
		emit("start", rule.Start, s.start)
	}
	if s.soc == nil || s.target == nil || *s.soc >= *s.target || !s.eta.After(now) || now.Sub(s.etaAt) > 3*time.Minute || s.samples < 2 {
		return out
	}
	wait, threshold := time.Minute, 15*time.Minute
	if place == "supercharger" {
		wait = 30 * time.Second
		threshold = 5 * time.Minute
	}
	if now.Sub(s.start) < wait {
		return out
	}
	key := fmt.Sprint(s.start.Unix(), "/", s.generation)
	if key != h.key {
		delete(h.seen, "soon")
		h.key = key
		h.estimate = time.Time{}
		h.changed = time.Time{}
	}
	if rule.Lead > 0 && s.eta.Sub(now) <= time.Duration(rule.Lead)*time.Minute {
		if h.seen["soon"] < s.start.Unix() {
			emit("soon", true, s.etaAt)
		}
		h.estimate = s.eta
	} else if h.estimate.IsZero() {
		emit("estimate", rule.Estimate, s.etaAt)
		h.estimate = s.eta
		h.changed = now
	} else if math.Abs(h.estimate.Sub(s.eta).Seconds()) >= threshold.Seconds() && now.Sub(h.changed) >= 2*time.Minute {
		emit("change", rule.Change, s.etaAt)
		h.estimate = s.eta
		h.changed = now
	}
	return out
}

type chargeAlertEngine struct {
	mu      sync.Mutex
	cars    map[int]noticeSample
	history map[string]*noticeHistory
}

func (a *chargeAlertEngine) observe(id int, k, v string, t time.Time, retained bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cars == nil {
		a.cars = map[int]noticeSample{}
	}
	s := a.cars[id]
	s.read(k, v, t, retained)
	a.cars[id] = s
}
func (a *chargeAlertEngine) run() {
	a.history = map[string]*noticeHistory{}
	for range time.Tick(10 * time.Second) {
		now := time.Now().UTC()
		batches := map[string]*chargeBatch{}
		if pushRegistry == nil {
			continue
		}
		a.mu.Lock()
		cars := map[int]noticeSample{}
		for id, s := range a.cars {
			cars[id] = s
		}
		a.mu.Unlock()
		for id, s := range cars {
			subs := pushRegistry.matching(id, func(sub pushSubscriber) bool { return sub.ChargeNotices.applies(id) })
			if len(subs) == 0 {
				continue
			}
			if s.charger != "supercharger" && s.status == "charging" && !s.start.IsZero() && now.Sub(s.start) < 4*time.Minute && db != nil {
				// Read the latest process for the enabled car, never an older
				// open row superseded by a completed charge.
				rows, err := readChargingDatabase(context.Background(), db, []int{id}, []int{0}, now)
				if err == nil && len(rows) == 1 && rows[0].CarID == id {
					if class, provisional := noticeCharger(rows[0], s.start, time.Now().UTC()); class != "" {
						a.mu.Lock()
						current := a.cars[id]
						if current.start == s.start && current.status == s.status && current.charger != "supercharger" {
							current.charger = class
							current.provisionalPublic = provisional
							a.cars[id] = current
						}
						a.mu.Unlock()
					}
				}
			}
			// Database reads may overlap an unplug, disconnection or a new session.
			a.mu.Lock()
			current, exists := a.cars[id]
			a.mu.Unlock()
			if !exists || current.status != s.status || current.start != s.start {
				continue
			}
			s = current
			for _, sub := range subs {
				key := fmt.Sprintf("%d/%s/%s", id, sub.InstallationID, sub.SourceID)
				if a.history[key] == nil {
					a.history[key] = &noticeHistory{}
				}
				for _, e := range a.history[key].next(s, sub.ChargeNotices, now) {
					base := fmt.Sprintf("%d/%s/%d", id, e.kind, e.at.Unix())
					event := map[string]any{"event_id": targetScopedPushEventID(base, sub.InstallationID, sub.SourceID, "vehicle_charge_notice"), "installation_id": sub.InstallationID, "source_id": sub.SourceID, "type": "vehicle_charge_notice", "car_id": id, "vehicle_name": s.name, "observed_at": now.UTC().Format(time.RFC3339), "notice": e.kind, "place": e.place, "zone": sub.ChargeNotices.Zone, "occurred": e.at.Unix(), "battery_level": s.soc, "target_level": s.target}
					if e.kind == "estimate" || e.kind == "change" || e.kind == "soon" {
						event["estimated_complete_at"] = s.eta.Unix()
						event["power_kw"] = s.power
					}
					if b, err := json.Marshal(event); err == nil {
						batch := batches[sub.InstallationID]
						if batch == nil {
							batch = &chargeBatch{sub: sub}
							batches[sub.InstallationID] = batch
						}
						batch.messages = append(batch.messages, b)
					}
				}
			}
		}
		dispatchChargeBatches(pushRegistry, batches)
	}
}

func (a *chargeAlertEngine) reset(allowed map[int]bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for id := range a.cars {
		if !allowed[id] {
			delete(a.cars, id)
		}
	}
}

func (p *chargeNoticePreferences) eligible(payload []byte, now time.Time) bool {
	var e struct {
		Notice string
		Place  string
		CarID  int   `json:"car_id"`
		ETA    int64 `json:"estimated_complete_at"`
	}
	if json.Unmarshal(payload, &e) != nil || !p.applies(e.CarID) || e.ETA > 0 && e.ETA <= now.Unix() {
		return false
	}
	zone, err := time.LoadLocation(p.Zone)
	if err != nil {
		return false
	}
	hour := now.In(zone).Hour()
	if p.Quiet && (hour >= 22 || hour < 7) && !(p.Bypass && e.Notice == "interruption") {
		return false
	}
	r := p.Other
	switch e.Place {
	case "home":
		r = p.Home
	case "supercharger":
		r = p.Supercharger
	case "other":
	default:
		return false
	}
	switch e.Notice {
	case "plug":
		return r.Plug
	case "start":
		return r.Start
	case "estimate":
		return r.Estimate
	case "soon":
		return r.Lead > 0 && e.ETA > 0 && e.ETA-now.Unix() <= int64(r.Lead*60)
	case "change":
		return r.Change
	case "complete":
		return r.Complete
	case "interruption":
		return r.Interruption
	case "missed":
		return e.Place == "home" && r.Missed
	}
	return false
}

// At most one sender per registered installation. Preserve order on the same
// phone, but a slow relay request must not hold up the other phones in a batch.
type chargeBatch struct {
	sub      pushSubscriber
	messages [][]byte
}

func dispatchChargeBatches(r *pushSubscriberRegistry, batches map[string]*chargeBatch) {
	var wg sync.WaitGroup
	for _, b := range batches {
		wg.Go(func() {
			for _, data := range b.messages {
				_ = r.deliverJSON(b.sub, data)
			}
		})
	}
	wg.Wait()
}
