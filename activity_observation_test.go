package main

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func activityTestRows(car int, at time.Time, elevation any) driver.Rows {
	return &friendSourceTestRows{
		columns: []string{"id", "car_id", "date", "drive_id", "odometer", "speed", "elevation", "inside_temp", "outside_temp"},
		values:  [][]driver.Value{{int64(81), int64(car), at, int64(42), 1005.4, int64(85), elevation, 0.0, -5.0}},
	}
}

func TestActivityObservationHTTPPreservesRecordClockAndAtomicValues(t *testing.T) {
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Microsecond)
	useSQLTestDatabase(t, sqlTestDatabase(t, func(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
		if query != activityObservationQuery || len(args) != 2 || args[0].Value != int64(1) {
			t.Fatalf("not a selected-car parameterized observation read")
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing bounded query deadline")
		}
		return activityTestRows(1, at, -12.0), nil
	}))
	oldToken, oldProbe := apiToken, authProbeURL
	apiToken, authProbeURL = "fixture-owner", ""
	t.Cleanup(func() { apiToken, authProbeURL = oldToken, oldProbe })
	r := httptest.NewRequest(http.MethodGet, "/api/v1/cars/1/companion-status?include=activity_observation", nil)
	r.Header.Set("Authorization", "Bearer fixture-owner")
	w := httptest.NewRecorder()
	handleCompanionStatus(w, r, "1")
	var body struct {
		Data struct {
			Observation *activityObservation `json:"activity_observation"`
		} `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatal("HTTP contract failed")
	}
	p := body.Data.Observation
	if p == nil || !p.RecordedAt.Equal(at) || p.CarID != 1 || p.PositionID != 81 || p.Source != "teslamate_position" ||
		p.DriveID == nil || *p.DriveID != 42 || p.InsideTemp == nil || *p.InsideTemp != 0 ||
		p.OutsideTemp == nil || *p.OutsideTemp != -5 || p.Elevation == nil || *p.Elevation != -12 {
		t.Fatalf("lost coherent old/zero/negative sample: %+v", p)
	}
	if output := os.Getenv("MYT_ACTIVITY_WIRE_FIXTURE_PATH"); output != "" {
		if err := os.WriteFile(output, w.Body.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActivityObservationRejectsWrongCarFutureAndPreservesUnknown(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		car       int
		at        time.Time
		elevation any
		queryErr  error
		wantNil   bool
	}{
		{"wrong-car", 2, now, 0.0, nil, true},
		{"future", 1, now.Add(time.Minute), 0.0, nil, true},
		{"schema-or-network-failed", 1, now, nil, errors.New("unavailable"), true},
		{"missing", 1, now, nil, nil, false},
		{"invalid", 1, now, math.Inf(1), nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useSQLTestDatabase(t, sqlTestDatabase(t, func(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
				if tc.queryErr != nil {
					return nil, tc.queryErr
				}
				return activityTestRows(tc.car, tc.at, tc.elevation), nil
			}))
			p := fetchActivityObservation(context.Background(), 1, now)
			if tc.wantNil {
				if p != nil {
					t.Fatal("accepted invalid observation")
				}
				return
			}
			if p == nil || p.Elevation != nil {
				t.Fatal("unknown became zero or whole sample was lost")
			}
		})
	}
}

// An ongoing trip does not need to appear in the closed-drive history. Every
// explicit status read must return the latest recorded same-trip odometer.
func TestActivityObservationHTTPUpdatesDuringOngoingDrive(t *testing.T) {
	at := time.Now().UTC().Add(-30 * time.Second).Truncate(time.Microsecond)
	calls := 0
	useSQLTestDatabase(t, sqlTestDatabase(t, func(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
		if query != activityObservationQuery || len(args) != 2 || args[0].Value != int64(1) {
			t.Fatal("expected a selected-car latest-position read, independent of closed history")
		}
		calls++
		rows := activityTestRows(1, at.Add(time.Duration(calls-1)*8*time.Second), 0.0).(*friendSourceTestRows)
		rows.values[0][0] = int64(80 + calls)
		rows.values[0][4] = 1005.4 + float64(calls-1)*0.2
		return rows, nil
	}))
	oldToken, oldProbe := apiToken, authProbeURL
	apiToken, authProbeURL = "fixture-owner", ""
	t.Cleanup(func() { apiToken, authProbeURL = oldToken, oldProbe })
	for index := 0; index < 2; index++ {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/cars/1/companion-status?include=activity_observation", nil)
		r.Header.Set("Authorization", "Bearer fixture-owner")
		w := httptest.NewRecorder()
		handleCompanionStatus(w, r, "1")
		var body struct {
			Data struct {
				Observation *activityObservation `json:"activity_observation"`
			} `json:"data"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatal("authenticated ongoing observation failed")
		}
		p := body.Data.Observation
		if p == nil || p.DriveID == nil || *p.DriveID != 42 || p.CarID != 1 ||
			p.PositionID != int64(81+index) || !p.RecordedAt.Equal(at.Add(time.Duration(index)*8*time.Second)) ||
			p.Odometer == nil || math.Abs(*p.Odometer-(1005.4+float64(index)*0.2)) > 1e-8 {
			t.Fatal("new ongoing position was replaced by a cached or closed-drive value")
		}
	}
	if calls != 2 {
		t.Fatal("each explicit live status read must query its latest observation")
	}
}
