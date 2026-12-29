package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

const visitSample = `{"destination":"Costco","miles_to_arrival":0.09,"minutes_to_arrival":2,"location":{"latitude":43.1,"longitude":-79.1}}`

func TestVisitDurable(t *testing.T) {
	dir := t.TempDir()
	a := openVisitArchive(dir, 0)
	now := time.Now().UTC().Truncate(time.Second)
	a.observe(1, "active_route", visitSample, now, true)
	if len(a.cars) != 0 {
		t.Fatal("retained")
	}
	a.observe(1, "active_route", visitSample, now, false)
	a.observe(1, "active_route", "{}", now.Add(time.Minute), false)
	a = openVisitArchive(dir, 0)
	legs, ok := a.snapshot(1)
	if !ok || len(legs) != 1 || legs[0].End == nil || legs[0].ETA == nil {
		t.Fatal(legs)
	}
	if other, _ := a.snapshot(2); len(other) > 0 {
		t.Fatal("cross car")
	}
	p := &[2]float64{43.1017, -79.1}
	for _, c := range []struct {
		delta int
		point *[2]float64
		want  bool
	}{{4, p, true}, {11, p, false}, {4, nil, false}, {3, &[2]float64{43.3, -79}, false}} {
		_, ok = visitEvidence(legs, now.Add(-time.Hour), now.Add(time.Duration(c.delta)*time.Minute), c.point)
		if ok != c.want {
			t.Fatal(c)
		}
	}
	a.observe(1, "active_route", `{"destination":"Other"}`, now.Add(2*time.Minute), false)
	legs, _ = a.snapshot(1)
	if l, m := visitEvidence(legs, now, now.Add(3*time.Minute), p); m || l.Name != "Other" {
		t.Fatal("fallback after reroute")
	}
	a.days = 30
	if !a.prune(now.AddDate(0, 0, 35)) {
		t.Fatal("retention")
	}
	if err := os.WriteFile(a.path, []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	a = openVisitArchive(dir, 0)
	a.observe(1, "active_route", visitSample, now, false)
	if b, _ := os.ReadFile(a.path); string(b) != "bad" {
		t.Fatal("overwrote archive")
	}
}
func TestVisitSQLFixture(t *testing.T) {
	dsn := os.Getenv("MYT_VISIT_TEST_DSN")
	if dsn == "" {
		t.Skip("requires temporary postgres")
	}
	d, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.SetMaxOpenConns(1)
	_, err = d.Exec(`CREATE TEMP TABLE drives(id int,car_id int,start_date timestamp,end_date timestamp,start_position_id int,end_position_id int,end_address_id int);
 CREATE TEMP TABLE positions(id int,car_id int,latitude real,longitude real);
 CREATE TEMP TABLE cars(id int); INSERT INTO cars VALUES(1),(2); CREATE TEMP TABLE addresses(id int,road text,city text,state text,country text);
 INSERT INTO positions VALUES (1,1,43.101,-79.1),(2,2,43,-79);
 INSERT INTO addresses VALUES(1,'West lot','Toronto','ON','CA');
 INSERT INTO drives SELECT i,1,'2026-01-01'::timestamp+i*interval '20 minutes','2026-01-01'::timestamp+i*interval '20 minutes'+interval '17 minutes',1,1,1 FROM generate_series(1,502)i;
 INSERT INTO drives VALUES (503,2,now()-interval '1 hour',now(),2,2,1);`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		before int64
		count  int
		cursor int64
	}{{0, 500, 3}, {3, 2, 0}} {
		rows, next, e := visitPage(context.Background(), d, 1, c.before, nil, nil)
		if e != nil || len(rows) != c.count || next != c.cursor {
			t.Fatal(e, len(rows), next)
		}
		last := rows[len(rows)-1]
		if last.Next != last.ID+1 || last.Departure-last.Arrival != 180 || last.Stop != "brief" || last.Address != "West lot" || last.City != "Toronto" || last.Road != "West lot" {
			t.Fatal(last)
		}
	}
	// First pass covers the old schema without raw data or odometer columns.
	if _, err := d.Exec(`ALTER TABLE addresses ADD COLUMN raw jsonb;
 ALTER TABLE drives ADD COLUMN start_km float8, ADD COLUMN end_km float8;
 UPDATE drives SET end_km=10 WHERE id=1;
 UPDATE drives SET start_km=10.2 WHERE id=2;
 UPDATE addresses SET city=NULL,raw='{"address":{"town":"Markham"},"type":"parking","category":"amenity","extratags":{"operator":"Costco","parking":"surface","secret":"not-for-owner"}}';`); err != nil {
		t.Fatal(err)
	}
	spots, _, err := visitPage(context.Background(), d, 1, 3, nil, nil)
	if err != nil || len(spots) != 2 || spots[1].Venue == nil || spots[1].City != "Markham" || spots[1].Venue.Operator != "Costco" || spots[1].Venue.Kind != "parking" || spots[1].Address != "West lot" || !spots[1].TravelGap || spots[0].TravelGap {
		t.Fatal(err, spots)
	}
	encoded, _ := json.Marshal(spots[1].Venue)
	if string(encoded) != `{"kind":"parking","operator":"Costco"}` {
		t.Fatal(string(encoded))
	}
	defer setParkingFixtureDatabase(d)()
	old, token, probe := parkingEvents, apiToken, authProbeURL
	defer func() { parkingEvents, apiToken, authProbeURL = old, token, probe }()
	parkingEvents = &parkingEventMonitor{visits: openVisitArchive(t.TempDir(), 0)}
	apiToken, authProbeURL = "fixture-owner", ""
	handler := withOwnerAPI(http.HandlerFunc(handleStates))
	for _, tc := range []struct {
		path       string
		code, size int
	}{{"1/visits", 200, 500}, {"1/visits?before=3", 200, 2}, {"1/visits?before=-1", 400, 0}, {"2/visits", 200, 1}, {"3/visits", 404, 0}} {
		r := httptest.NewRequest("GET", ownerAPIPrefix+"cars/"+tc.path, nil)
		r.Header.Set("Authorization", "Bearer fixture-owner")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Fatalf("%s %d %s", tc.path, w.Code, w.Body.String()[:min(80, w.Body.Len())])
		}
		if tc.size > 0 {
			var result struct {
				Records []visitRecord
				Healthy bool
				Version int
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || len(result.Records) != tc.size || !result.Healthy || result.Version != 1 {
				t.Fatal(tc, err, len(result.Records))
			}
		}
	}
	parking, err := fetchRoadParking(context.Background(), d, roadCoverageRequest{CarID: 1, ShortStops: true})
	if err != nil || len(parking.Places) != 1 || parking.Places[0].Arrivals < 501 {
		t.Fatal("footprint", err, len(parking.Places))
	}
}
func TestVisitDoorAndAuth(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	v := visitRecord{Point: &[2]float64{43, -79}, Arrival: at.Unix()}
	dep := sql.NullTime{Time: at.Add(20 * time.Second), Valid: true}
	v.qualify(at, dep, v.Point, nil)
	if v.Stop != "" {
		t.Fatal(v)
	}
	v.qualify(at, dep, v.Point, []time.Time{at.Add(time.Second)})
	if v.Stop != "door" {
		t.Fatal(v)
	}
	r := httptest.NewRequest("GET", "/api/v1/cars/1/visits", nil)
	w := httptest.NewRecorder()
	handleStates(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
}

func TestVisitPrivacySwitch(t *testing.T) {
	t.Setenv("PARKING_EVENT_STATE_PATH", t.TempDir()+"/parking-events.json")
	t.Setenv("VISIT_HISTORY_ENABLED", "false")
	if newParkingEventMonitorFromEnvironment().visits != nil {
		t.Fatal("archiving while disabled")
	}
}

func TestVisitVenueMetadata(t *testing.T) {
	if v := visitVenueFor("fuel", "amenity", "Costco Gasoline", "Costco", "", ""); v == nil || v.Kind != "fuel" || v.Brand != "Costco" {
		t.Fatal(v)
	}
	if v := visitVenueFor("supermarket", "shop", "Grocery", "Brand", "", ""); v == nil || v.Kind != "place" || v.Name != "Grocery" {
		t.Fatal(v)
	}
	if visitVenueFor("road", "highway", "", "", "Costco", "") != nil || visitVenueFor("parking", "amenity", "", "", "Costco", "private") != nil {
		t.Fatal("invalid parking inference")
	}
}
