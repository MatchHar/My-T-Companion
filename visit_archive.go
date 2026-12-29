package main

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Deliberately independent of relay enrollment, APNs delivery and its 200-session log.
// Keep destination changes, never a continuous GPS trail.
type visitLeg struct {
	Name      string      `json:"name"`
	Point     *[2]float64 `json:"point,omitempty"`
	First     time.Time   `json:"first"`
	Last      time.Time   `json:"last"`
	End       *time.Time  `json:"end,omitempty"`
	ETA       *time.Time  `json:"eta,omitempty"`
	Remaining *float64    `json:"remaining,omitempty"`
	Reason    string      `json:"reason,omitempty"`
}
type visitArchive struct {
	mu                   sync.Mutex
	path                 string
	days                 int
	cars                 map[int][]visitLeg
	damaged, writeFailed bool
	timer                *time.Timer
}

func openVisitArchive(dir string, days int) *visitArchive {
	a := &visitArchive{path: filepath.Join(dir, "visit-legs.json"), days: days, cars: make(map[int][]visitLeg)}
	data, err := os.ReadFile(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return a
	}
	if err != nil || json.Unmarshal(data, &a.cars) != nil || a.cars == nil {
		a.damaged = true
		log.Print("[warn] visit archive unreadable, preserving original")
		return a
	}
	if a.prune(time.Now().UTC()) {
		a.writeLocked()
	}
	return a
}
func (a *visitArchive) prune(now time.Time) bool {
	const maxLegsPerVehicle = 20000
	changed := false
	cutoff := now.AddDate(0, 0, -a.days)
	for id, legs := range a.cars {
		i := max(0, len(legs)-maxLegsPerVehicle)
		for a.days > 0 && i < len(legs) && legs[i].Last.Before(cutoff) {
			i++
		}
		if i > 0 {
			a.cars[id] = legs[i:]
			changed = true
		}
	}
	return changed
}
func (a *visitArchive) writeLocked() {
	if a.damaged {
		return
	}
	data, err := json.Marshal(a.cars)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(a.path), 0700)
	}
	if err == nil {
		err = os.WriteFile(a.path+".tmp", data, 0600)
	}
	if err == nil {
		err = os.Rename(a.path+".tmp", a.path)
	}
	if err != nil && !a.writeFailed {
		log.Print("[warn] visit archive persistence failed")
	}
	a.writeFailed = err != nil
}
func (a *visitArchive) flush() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil {
		a.timer.Stop()
		a.timer = nil
		a.writeLocked()
	}
}
func (a *visitArchive) observe(id int, field, value string, now time.Time, retained bool) {
	if retained || id <= 0 || field != "active_route" && field != "state" {
		return
	}
	var c navigationRouteCandidate
	reason := "ended"
	if field == "state" {
		if !navigationVehicleStateIsParkingEvidence(value) {
			return
		}
		reason = "parked"
	} else {
		if !json.Valid([]byte(value)) && value != "" && value != "nil" {
			return
		}
		c = parseActiveRouteCandidate(value)
		if len(c.Destination) > 512 {
			c.Invalid = true
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.damaged {
		return
	}
	now = now.UTC()
	legs := a.cars[id]
	var last *visitLeg
	if len(legs) > 0 {
		l := &legs[len(legs)-1]
		if now.Before(l.Last) || l.End != nil && now.Before(*l.End) {
			return
		}
		if l.End == nil {
			last = l
		}
	}
	var point *[2]float64
	if validRouteCoordinate(c.Latitude, c.Longitude) {
		point = &[2]float64{*c.Latitude, *c.Longitude}
	}
	if c.RemainingKM != nil && (*c.RemainingKM < 0 || *c.RemainingKM > 50000) {
		c.RemainingKM = nil
	}
	closeOnly := field == "state" || c.Invalid
	if closeOnly && last == nil {
		return
	}
	transition := false
	if last != nil {
		changed := !strings.EqualFold(c.Destination, last.Name) || (point != nil && last.Point != nil && haversineM(point[0], point[1], last.Point[0], last.Point[1]) > 100)
		if closeOnly || changed || now.Sub(last.Last) > 10*time.Minute {
			if !closeOnly {
				reason = "replaced"
			}
			last.End = &now
			last.Reason = reason
			last = nil
			transition = true
		}
	}
	if !closeOnly {
		if last == nil {
			legs = append(legs, visitLeg{Name: c.Destination, First: now})
			last = &legs[len(legs)-1]
			transition = true
		}
		last.Last = now
		if point != nil {
			last.Point = point
		}
		if c.RemainingKM != nil {
			last.Remaining = c.RemainingKM
		}
		if last.ETA == nil && c.RemainingMinutes != nil && *c.RemainingMinutes >= 0 && *c.RemainingMinutes < 60*72 {
			eta := now.Add(time.Duration(*c.RemainingMinutes) * time.Minute)
			last.ETA = &eta
		}
	}
	a.cars[id] = legs
	if transition || a.writeFailed {
		if a.timer != nil {
			a.timer.Stop()
			a.timer = nil
		}
		a.prune(now)
		a.writeLocked()
	} else if a.timer == nil {
		a.timer = time.AfterFunc(15*time.Second, a.flush)
	}
}
func (a *visitArchive) snapshot(id int) ([]visitLeg, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.damaged {
		return nil, false
	}
	if a.prune(time.Now().UTC()) {
		a.writeLocked()
	}
	return append([]visitLeg(nil), a.cars[id]...), !a.writeFailed
}

// Select the final observed leg on this drive, including a route manually ended
// just before parking. Never fall back to an older destination after rerouting.
func visitEvidence(legs []visitLeg, start, end time.Time, point *[2]float64) (*visitLeg, bool) {
	i := sort.Search(len(legs), func(i int) bool { return legs[i].First.After(end) }) - 1
	if i < 0 {
		return nil, false
	}
	l := legs[i]
	if l.Last.Before(start) || l.Last.After(end.Add(90*time.Second)) {
		return nil, false
	}
	age := end.Sub(l.Last)
	if l.End != nil && l.End.Before(start) {
		return nil, false
	}
	if l.Reason == "legacy" || age > 10*time.Minute || l.Point == nil || point == nil || l.Remaining != nil && *l.Remaining > 0.8 {
		return &l, false
	}
	radius := 100.0
	name := strings.ToLower(l.Name)
	if strings.Contains(name, "開市客") || strings.Contains(name, "开市客") || strings.Contains(name, "costco") || strings.Contains(name, "walmart") || strings.Contains(name, "好市多") || strings.Contains(name, "mall") {
		radius = 300
	}
	if name == "home" || name == "家" || name == "住家" {
		radius = 60
	}
	distance := haversineM(point[0], point[1], l.Point[0], l.Point[1])
	return &l, distance <= radius && (distance <= 60 || l.Remaining != nil && *l.Remaining <= 0.35)
}
