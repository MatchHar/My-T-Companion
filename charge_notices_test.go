package main

import (
	"testing"
	"time"
)

func TestNoticeLocationsAndPhones(t *testing.T) {
	p := chargeNoticePreferences{Enabled: true, Zone: "America/Toronto", Unknown: "other", Excluded: []int{3}, Fences: []string{"House"}}
	if !p.valid() || p.applies(3) || !p.applies(1) || (*chargeNoticePreferences)(nil).applies(1) {
		t.Fatal("device scope")
	}
	s := noticeSample{fence: "house"}
	if p.location(s) != "home" {
		t.Fatal("fence")
	}
	s.fence = ""
	s.read("latitude", "43", time.Now(), true)
	s.read("longitude", "-79", time.Now(), true)
	p.Places = []chargePoint{{Latitude: 43.0004, Longitude: -79}}
	if p.location(s) != "home" {
		t.Fatal("near home")
	}
	s.charger = "supercharger"
	if p.location(s) != "supercharger" {
		t.Fatal("Tesla DC")
	}
	p.Other.Lead = 17
	if p.valid() {
		t.Fatal("invalid lead")
	}
}
func TestNoticeTimeline(t *testing.T) {
	n := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	p := chargeNoticePreferences{Zone: "America/Toronto", Unknown: "other", Other: chargeNoticeRules{Start: true, Estimate: true, Lead: 5, Complete: true, Change: true, Interruption: true}}
	var s noticeSample
	var h, quiet noticeHistory
	read := func(k, v string, d int) { s.read(k, v, n.Add(time.Duration(d)*time.Second), false) }
	check := func(d int, want string) {
		t.Helper()
		got := h.next(s, &p, n.Add(time.Duration(d)*time.Second))
		if want == "" && len(got) == 0 {
			return
		}
		if len(got) != 1 || got[0].kind != want {
			t.Fatalf("%ds: %+v want %q", d, got, want)
		}
	}
	read("plugged_in", "true", 0)
	read("battery_level", "40", 0)
	read("charge_limit_soc", "80", 0)
	read("charging_state", "Stopped", 0)
	check(10, "")
	read("charging_state", "Charging", 15)
	read("charger_power", "7", 16)
	s.charger = "other" // Identified public network, no need to wait for the operator.
	read("time_to_full_charge", "5", 20)
	check(30, "start")
	check(31, "")
	p.Quiet = true
	if len(quiet.next(s, &p, n.Add(30*time.Second))) != 0 {
		t.Fatal("night start")
	}
	p.Quiet = false
	read("time_to_full_charge", "4.99", 74)
	check(75, "estimate")
	check(80, "")
	read("time_to_full_charge", "4", 210)
	check(211, "")
	read("time_to_full_charge", "3.99", 241)
	check(245, "change")
	read("time_to_full_charge", "0.08", 14000)
	read("time_to_full_charge", "0.07", 14030)
	check(14031, "soon")
	check(14045, "")
	read("battery_level", "80", 14200)
	read("charging_state", "Complete", 14201)
	check(14210, "complete")
	check(14221, "")
}
func TestNoticeScheduleAndLoss(t *testing.T) {
	n := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	p := chargeNoticePreferences{Zone: "America/Toronto", Unknown: "home", Home: chargeNoticeRules{Missed: true, Interruption: true}}
	var s noticeSample
	var h noticeHistory
	for k, v := range map[string]string{"plugged_in": "true", "scheduled_charging_start_time": n.Format(time.RFC3339), "charging_state": "Stopped", "battery_level": "30", "charge_limit_soc": "80"} {
		s.read(k, v, n, true)
	}
	n = n.Add(10 * time.Minute)
	if len(h.next(s, &p, n)) != 0 {
		t.Fatal("retained replay")
	}
	s.read("charger_power", "0", n, false)
	if a := h.next(s, &p, n); len(a) != 1 || a[0].kind != "missed" {
		t.Fatal(a)
	}
	s.read("charging_state", "Charging", n, false)
	s.read("charging_state", "NoPower", n.Add(time.Minute), false)
	p.Quiet = true
	p.Bypass = true
	if a := h.next(s, &p, n.Add(2*time.Minute)); len(a) != 1 || a[0].kind != "interruption" {
		t.Fatal(a)
	}
	s.read("plugged_in", "false", n, false)
	var second noticeHistory
	if len(second.next(s, &p, n.Add(2*time.Minute))) > 0 {
		t.Fatal("unplug")
	}
}

func TestNoticeDelayedNetwork(t *testing.T) {
	start := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	power := 100.0
	both := chargeNoticeRules{Start: true, Plug: true}
	base := noticeSample{start: start, plug: start, plugged: true, status: "charging", lastPower: start, power: &power, fresh: start}
	for _, tc := range []struct {
		name, kind, brand, fence, lateBrand, want string
		other                                     bool
		at                                        int
	}{
		{"unknown to Tesla, other disabled", "", "", "", "Tesla", "supercharger", false, 32},
		{"unknown to Tesla, both enabled", "", "", "", "Tesla", "supercharger", true, 32},
		{"generic DC to Tesla", "Combo", "", "", "Tesla", "supercharger", true, 32},
		{"named public", "Combo", "Ionity", "", "", "other", true, 12},
		{"confirmed home", "", "", "house", "", "home", true, 12},
		{"confirmed supercharger", "Combo", "Tesla", "", "", "supercharger", false, 12},
		{"generic fallback", "Combo", "", "", "", "other", true, 45},
		{"unknown fallback", "", "", "", "", "other", true, 45},
		{"fallback muted", "", "", "", "", "", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := chargeNoticePreferences{Enabled: true, Unknown: "other", Zone: "UTC", Supercharger: both, Home: both, Fences: []string{"house"}}
			if tc.other {
				p.Other = both
			}
			s := base
			s.fence = tc.fence
			var h noticeHistory
			for _, sec := range []int{12, 32, 44, 45, 52, 65} {
				now := start.Add(time.Duration(sec) * time.Second)
				brand := tc.brand
				if sec >= 32 && tc.lateBrand != "" {
					brand = tc.lateBrand
				}
				row := chargingDatabaseSnapshot{ProcessID: 1, StartedAt: start, CheckedAt: now, LastSampleAt: &now, kind: tc.kind, brand: brand}
				s.charger, s.provisionalPublic = noticeCharger(row, start, now)
				got := h.next(s, &p, now)
				if sec != tc.at {
					if len(got) != 0 {
						t.Fatalf("%ds unexpected events %+v", sec, got)
					}
					continue
				}
				if len(got) != 2 || got[0] != (noticeCandidate{"plug", tc.want, start}) || got[1] != (noticeCandidate{"start", tc.want, start}) {
					t.Fatalf("%ds got %+v", sec, got)
				}
			}
		})
	}
}
