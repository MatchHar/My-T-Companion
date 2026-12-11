package main

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

var parkingTemperatureTestKey = []byte("synthetic-parking-temperature-key")

func parkingTemperatureTestRequest(t *testing.T) parkingTemperatureRequest {
	t.Helper()
	q, err := parseParkingTemperatureRequest("1", url.Values{
		"from": {"2026-08-20T12:00:00Z"}, "to": {"2026-09-20T12:00:00Z"},
	}, parkingTemperatureTestKey)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func parkingTemperatureFakeDB(
	t *testing.T,
	schemaErr error,
	exists bool,
	query func(context.Context, string, []driver.NamedValue) (driver.Rows, error),
) *sql.DB {
	t.Helper()
	database := sql.OpenDB(friendSourceTestConnector{query: func(ctx context.Context, statement string, args []driver.NamedValue) (driver.Rows, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > parkingTemperatureQueryTimeout {
			t.Fatal("temperature query has no bounded deadline")
		}
		if !strings.HasPrefix(statement, "SELECT ") {
			t.Fatal("temperature history must remain read-only")
		}
		switch statement {
		case parkingTemperatureSchemaQuery:
			if len(args) != 0 {
				t.Fatal("schema query unexpectedly parameterized")
			}
			return &friendSourceTestRows{columns: []string{"id"}}, schemaErr
		case tireHistoryCarQuery:
			if len(args) != 1 || args[0].Value != int64(1) {
				t.Fatal("car-existence check lost selected car scope")
			}
			return &friendSourceTestRows{columns: []string{"exists"}, values: [][]driver.Value{{exists}}}, nil
		default:
			if query == nil {
				t.Fatalf("unexpected temperature query: %s", statement)
			}
			return query(ctx, statement, args)
		}
	}})
	t.Cleanup(func() { _ = database.Close() })
	return database
}

var parkingTemperatureTestColumns = []string{"id", "car_id", "date", "inside_temp", "outside_temp"}

func parkingTemperatureTestRow(id int64, car int64, at time.Time, inside, outside driver.Value) []driver.Value {
	return []driver.Value{id, car, at, inside, outside}
}

func TestParkingTemperatureRequestBoundsAndCursorScope(t *testing.T) {
	q := parkingTemperatureTestRequest(t)
	if q.To.Sub(q.From) != parkingTemperatureMaxWindow || q.Limit != parkingTemperatureDefaultLimit {
		t.Fatal("exact 31-day/default page bounds changed")
	}
	for _, tc := range []struct{ car, field, value string }{
		{"0", "", ""}, {"-1", "", ""}, {"2147483648", "", ""}, {"1 OR TRUE", "", ""},
		{"1", "from", "yesterday"}, {"1", "to", "2026-09-31T12:00:00Z"},
		{"1", "to", q.From.Format(time.RFC3339Nano)}, {"1", "latitude", "43"},
		{"1", "limit", "0"}, {"1", "limit", "2001"}, {"1", "cursor", "bad"},
	} {
		values := url.Values{"from": {q.From.Format(time.RFC3339Nano)}, "to": {q.To.Format(time.RFC3339Nano)}}
		if tc.field != "" {
			values.Set(tc.field, tc.value)
		}
		if _, err := parseParkingTemperatureRequest(tc.car, values, parkingTemperatureTestKey); err == nil {
			t.Errorf("accepted invalid car/query %q/%s=%q", tc.car, tc.field, tc.value)
		}
	}

	cursor := tireHistoryCursor{Version: 1, CarID: 1, From: q.From, To: q.To, Date: q.From.Add(time.Hour), ID: 42}
	raw, err := encodeTireHistoryCursor(cursor, parkingTemperatureTestKey)
	if err != nil {
		t.Fatal(err)
	}
	values := url.Values{"from": {q.From.Format(time.RFC3339Nano)}, "to": {q.To.Format(time.RFC3339Nano)}, "cursor": {raw}}
	parsed, err := parseParkingTemperatureRequest("1", values, parkingTemperatureTestKey)
	if err != nil || parsed.Cursor == nil || parsed.Cursor.ID != cursor.ID {
		t.Fatalf("valid cursor rejected or lost: %+v %v", parsed, err)
	}
	if _, err := parseParkingTemperatureRequest("2", values, parkingTemperatureTestKey); !errors.Is(err, errParkingTemperatureInvalidCursor) {
		t.Fatal("cursor crossed vehicle scope")
	}
}

func TestParkingTemperatureKeysetPaginationPreservesNullZeroAndNegative(t *testing.T) {
	q := parkingTemperatureTestRequest(t)
	q.Limit = 2
	at := q.From.Add(24 * time.Hour)
	fixture := [][]driver.Value{
		parkingTemperatureTestRow(4, 1, at, []byte("0"), []byte("-12.5")),
		parkingTemperatureTestRow(3, 1, at, nil, []byte("4.25")),
		parkingTemperatureTestRow(2, 1, at, []byte("21.0"), nil),
		parkingTemperatureTestRow(1, 1, q.From.Add(time.Hour), []byte("20.0"), []byte("3.5")),
		parkingTemperatureTestRow(5, 2, at, []byte("9"), []byte("9")),
	}
	queries := 0
	database := parkingTemperatureFakeDB(t, nil, true, func(_ context.Context, statement string, args []driver.NamedValue) (driver.Rows, error) {
		queries++
		want := parkingTemperatureQuery + " ORDER BY date DESC, id DESC LIMIT $4"
		if len(args) == 6 {
			want = parkingTemperatureQuery + " AND (date, id) < ($4, $5) ORDER BY date DESC, id DESC LIMIT $6"
		}
		if statement != want || len(args) != 4 && len(args) != 6 || args[0].Value != int64(1) ||
			!args[1].Value.(time.Time).Equal(q.From) || !args[2].Value.(time.Time).Equal(q.To) || args[len(args)-1].Value != int64(3) {
			t.Fatalf("query lost car/window/keyset/limit+1 scope: %s %#v", statement, args)
		}
		selected := make([][]driver.Value, 0, 3)
		for _, row := range fixture {
			date, id := row[2].(time.Time), row[0].(int64)
			if row[1].(int64) != 1 || date.Before(q.From) || !date.Before(q.To) {
				continue
			}
			if len(args) == 6 {
				cursorDate, cursorID := args[3].Value.(time.Time), args[4].Value.(int64)
				if date.After(cursorDate) || date.Equal(cursorDate) && id >= cursorID {
					continue
				}
			}
			selected = append(selected, row)
			if len(selected) == 3 {
				break
			}
		}
		return &friendSourceTestRows{columns: parkingTemperatureTestColumns, values: selected}, nil
	})

	var all []parkingTemperaturePoint
	for {
		data, err := fetchParkingTemperatureHistory(context.Background(), database, q, parkingTemperatureTestKey)
		if err != nil || data.ReturnedCount != len(data.Points) {
			t.Fatalf("fetch page: %+v %v", data, err)
		}
		all = append(all, data.Points...)
		if !data.HasMore {
			if data.NextCursor != nil {
				t.Fatal("terminal page must not expose a cursor")
			}
			break
		}
		if data.NextCursor == nil {
			t.Fatal("continuation cursor missing")
		}
		cursor, err := decodeTireHistoryCursor(*data.NextCursor, parkingTemperatureTestKey)
		if err != nil {
			t.Fatal(err)
		}
		q.Cursor = &cursor
		if queries > 2 {
			t.Fatal("pagination did not terminate")
		}
	}
	if len(all) != 4 || all[0].PositionID != 4 || all[1].PositionID != 3 || all[2].PositionID != 2 || all[3].PositionID != 1 {
		t.Fatalf("wrong scoped or ordered position IDs: %+v", all)
	}
	if all[0].InsideTemp == nil || *all[0].InsideTemp != 0 || all[0].OutsideTemp == nil || *all[0].OutsideTemp != -12.5 ||
		all[1].InsideTemp != nil || all[1].OutsideTemp == nil || *all[1].OutsideTemp != 4.25 ||
		all[2].InsideTemp == nil || *all[2].InsideTemp != 21 || all[2].OutsideTemp != nil {
		t.Fatalf("nullable/zero/negative readings were altered: %+v", all[:3])
	}
}

func TestParkingTemperatureUnsupportedSchemaAndUnknownCar(t *testing.T) {
	q := parkingTemperatureTestRequest(t)
	if _, err := fetchParkingTemperatureHistory(context.Background(), parkingTemperatureFakeDB(t, &pq.Error{Code: "42703"}, true, nil), q, parkingTemperatureTestKey); !errors.Is(err, errParkingTemperatureUnsupported) {
		t.Fatalf("missing source columns did not become an unsupported capability: %v", err)
	}
	if _, err := fetchParkingTemperatureHistory(context.Background(), parkingTemperatureFakeDB(t, nil, false, nil), q, parkingTemperatureTestKey); !errors.Is(err, errParkingTemperatureCarNotFound) {
		t.Fatalf("unknown car did not fail closed: %v", err)
	}
}

func TestParkingTemperatureHTTPRequiresOwnerAndDoesNotLeakCoordinates(t *testing.T) {
	oldDB, oldToken, oldProbe := db, apiToken, authProbeURL
	apiToken, authProbeURL = "parking-temperature-test-token", ""
	t.Cleanup(func() { db, apiToken, authProbeURL = oldDB, oldToken, oldProbe })
	q := parkingTemperatureTestRequest(t)
	db = parkingTemperatureFakeDB(t, nil, true, func(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
		return &friendSourceTestRows{columns: parkingTemperatureTestColumns, values: [][]driver.Value{
			parkingTemperatureTestRow(42, 1, q.From, []byte("0"), []byte("-3")),
		}}, nil
	})
	path := "/api/v1/cars/1/parking-temperature-history?from=2026-08-20T12:00:00Z&to=2026-09-20T12:00:00Z"
	for _, tc := range []struct {
		method, token string
		status        int
	}{{http.MethodGet, "", 401}, {http.MethodGet, "wrong", 401}, {http.MethodPost, "parking-temperature-test-token", 405}, {http.MethodGet, "parking-temperature-test-token", 200}} {
		req := httptest.NewRequest(tc.method, path, nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		rec := httptest.NewRecorder()
		handleStates(rec, req)
		if rec.Code != tc.status || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status/cache = %d/%q, want %d/no-store", rec.Code, rec.Header().Get("Cache-Control"), tc.status)
		}
		if tc.status == 200 {
			body := rec.Body.String()
			for _, want := range []string{`"position_id":42`, `"inside_temp":0`, `"outside_temp":-3`, `"timestamp_policy":"teslamate_position_recorded_at"`} {
				if !strings.Contains(body, want) {
					t.Errorf("response missing contract field %s: %s", want, body)
				}
			}
			for _, forbidden := range []string{"latitude", "longitude", "parking-temperature-test-token"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("response leaked %s", forbidden)
				}
			}
		}
	}
}

func TestParkingTemperatureRoutePresentInSupportedProxiesAndInstaller(t *testing.T) {
	for _, name := range []string{"Caddyfile.snippet", "Caddyfile.lan.example", "nginx.snippet.conf", "install.sh"} {
		t.Run(name, func(t *testing.T) {
			contents, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(contents), "parking-temperature-history") {
				t.Fatalf("%s does not forward the parking-temperature-history route", name)
			}
		})
	}
}
