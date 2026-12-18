package main

import (
	"net/http/httptest"
	"testing"
)

func TestLocationRadius(t *testing.T) {
	lat, lon := 43.0012, -79.0
	s := noticeSample{lat: &lat, lon: &lon}
	p := chargeNoticePreferences{Zone: "UTC", Unknown: "off", Places: []chargePoint{{ID: "00000000-0000-0000-0000-000000000000", Latitude: 43, Longitude: lon}}}
	if p.location(s) == "home" {
		t.Fatal("legacy radius")
	}
	p.Places[0].Radius = 150
	if !p.valid() || p.location(s) != "home" {
		t.Fatal("custom radius")
	}
	s.charger = "supercharger"
	if p.location(s) != "supercharger" {
		t.Fatal("supercharger priority")
	}
	p.Places[0].Radius = 501
	if p.valid() {
		t.Fatal("oversized")
	}
}
func TestHomeLocationsRequiresAuth(t *testing.T) {
	w := httptest.NewRecorder()
	handleHomeLocations(w, httptest.NewRequest("GET", "/api/v1/home-locations", nil))
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}
