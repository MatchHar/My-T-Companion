package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/lib/pq"
)

const (
	parkingTemperatureCapability   = "parking_temperature_history_v1"
	parkingTemperatureMaxWindow    = 31 * 24 * time.Hour
	parkingTemperatureDefaultLimit = 1000
	parkingTemperatureMaxLimit     = 2000
	parkingTemperatureQueryTimeout = 8 * time.Second
)

var (
	errParkingTemperatureUnsupported   = errors.New("parking_temperature_history_unsupported")
	errParkingTemperatureCarNotFound   = errors.New("car_not_found")
	errParkingTemperatureInvalidCursor = errors.New("invalid_cursor")
	parkingTemperatureCursorKey        = func() []byte {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			panic("unable to initialize parking temperature history cursor signing")
		}
		return key
	}()
)

// Position timestamps are TeslaMate database record times, not independent
// sensor measurement times. Keep the source position identity and both raw
// nullable temperature values; zero and negative readings are valid.
type parkingTemperaturePoint struct {
	PositionID  int64     `json:"position_id"`
	CarID       int       `json:"car_id"`
	RecordedAt  time.Time `json:"recorded_at"`
	InsideTemp  *float64  `json:"inside_temp"`
	OutsideTemp *float64  `json:"outside_temp"`
}

type parkingTemperatureRequest struct {
	CarID    int
	From, To time.Time
	Limit    int
	Cursor   *tireHistoryCursor
}

type parkingTemperatureData struct {
	CarID         int                       `json:"car_id"`
	From          time.Time                 `json:"from"`
	To            time.Time                 `json:"to"`
	Points        []parkingTemperaturePoint `json:"points"`
	ReturnedCount int                       `json:"returned_count"`
	HasMore       bool                      `json:"has_more"`
	NextCursor    *string                   `json:"next_cursor"`
}

const parkingTemperatureColumns = `id, car_id, date, inside_temp, outside_temp`

const parkingTemperatureSchemaQuery = `SELECT ` + parkingTemperatureColumns + ` FROM positions LIMIT 0`

const parkingTemperatureQuery = `SELECT ` + parkingTemperatureColumns + `
	FROM positions
	WHERE car_id = $1 AND date >= $2 AND date < $3
	  AND ((inside_temp IS NOT NULL AND inside_temp::text NOT IN ('NaN', 'Infinity', '-Infinity'))
	       OR (outside_temp IS NOT NULL AND outside_temp::text NOT IN ('NaN', 'Infinity', '-Infinity')))`

func parseParkingTemperatureRequest(car string, values url.Values, key []byte) (parkingTemperatureRequest, error) {
	q := parkingTemperatureRequest{Limit: parkingTemperatureDefaultLimit}
	carID, err := strconv.ParseInt(car, 10, 32)
	if err != nil || carID <= 0 {
		return q, errors.New("Invalid car id")
	}
	q.CarID = int(carID)
	for name, entries := range values {
		if name != "from" && name != "to" && name != "limit" && name != "cursor" {
			return q, errors.New("Unknown query parameter")
		}
		if len(entries) != 1 || entries[0] == "" {
			return q, errors.New("Invalid query parameter")
		}
	}
	q.From, err = time.Parse(time.RFC3339Nano, values.Get("from"))
	if err != nil {
		return q, errors.New("Invalid from; expected RFC3339")
	}
	q.To, err = time.Parse(time.RFC3339Nano, values.Get("to"))
	if err != nil {
		return q, errors.New("Invalid to; expected RFC3339")
	}
	q.From, q.To = q.From.UTC(), q.To.UTC()
	if !q.To.After(q.From) || q.To.Sub(q.From) > parkingTemperatureMaxWindow {
		return q, errors.New("Window must be positive and at most 31 days")
	}
	if raw := values.Get("limit"); raw != "" {
		q.Limit, err = strconv.Atoi(raw)
		if err != nil || q.Limit < 1 || q.Limit > parkingTemperatureMaxLimit {
			return q, errors.New("limit must be between 1 and 2000")
		}
	}
	if raw := values.Get("cursor"); raw != "" {
		cursor, err := decodeTireHistoryCursor(raw, key)
		if err != nil || cursor.Version != 1 || cursor.CarID != q.CarID ||
			!cursor.From.Equal(q.From) || !cursor.To.Equal(q.To) || cursor.ID <= 0 ||
			cursor.Date.Before(q.From) || !cursor.Date.Before(q.To) {
			return q, errParkingTemperatureInvalidCursor
		}
		q.Cursor = &cursor
	}
	return q, nil
}

func parkingTemperatureSchemaError(err error) error {
	var pgErr *pq.Error
	if errors.As(err, &pgErr) && (pgErr.Code == "42703" || pgErr.Code == "42P01") {
		return errParkingTemperatureUnsupported
	}
	return err
}

func checkParkingTemperatureSchema(ctx context.Context, database *sql.DB) error {
	if database == nil {
		return errors.New("database unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rows, err := database.QueryContext(ctx, parkingTemperatureSchemaQuery)
	if err != nil {
		return parkingTemperatureSchemaError(err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	return rows.Err()
}

func addParkingTemperatureCapability(ctx context.Context, payload map[string]any) {
	if payload == nil {
		return
	}
	err := checkParkingTemperatureSchema(ctx, db)
	status := "available"
	if err != nil {
		status = "unavailable"
		if errors.Is(err, errParkingTemperatureUnsupported) {
			status = "unsupported_schema"
		}
	} else if capabilities, ok := payload["capabilities"].([]string); ok || payload["capabilities"] == nil {
		payload["capabilities"] = append(capabilities, parkingTemperatureCapability)
	}
	payload["parking_temperature_history"] = map[string]any{
		"supported": err == nil, "status": status, "max_window_days": 31,
		"max_page_limit": parkingTemperatureMaxLimit, "temperature_unit": "C",
		"source_table": "positions", "timestamp_policy": "teslamate_position_recorded_at",
		"sensor_measurement_timestamps_available": false,
	}
}

func handleParkingTemperatureHistory(w http.ResponseWriter, r *http.Request, car string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !authorized(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized"})
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid query"})
		return
	}
	q, err := parseParkingTemperatureRequest(car, values, parkingTemperatureCursorKey)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	data, err := fetchParkingTemperatureHistory(r.Context(), db, q, parkingTemperatureCursorKey)
	if err != nil {
		status, code := http.StatusServiceUnavailable, "parking_temperature_history_unavailable"
		if errors.Is(err, errParkingTemperatureUnsupported) {
			status, code = http.StatusNotImplemented, "parking_temperature_history_unsupported"
		}
		if errors.Is(err, errParkingTemperatureCarNotFound) {
			status, code = http.StatusNotFound, "car_not_found"
		}
		writeJSON(w, status, map[string]string{"error": code})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"data": data,
		"meta": map[string]any{
			"generated_at": time.Now().UTC().Format(time.RFC3339Nano),
			"storage_mode": "teslamate_source_of_truth", "retention": "follows_teslamate_database",
			"source_table": "positions", "timestamp_policy": "teslamate_position_recorded_at",
			"temperature_unit": "C", "order": "recorded_at_desc_position_id_desc",
			"window": "from_inclusive_to_exclusive", "sensor_measurement_timestamps_available": false,
		},
	})
}

func fetchParkingTemperatureHistory(ctx context.Context, database *sql.DB, q parkingTemperatureRequest, key []byte) (parkingTemperatureData, error) {
	data := parkingTemperatureData{CarID: q.CarID, From: q.From, To: q.To, Points: []parkingTemperaturePoint{}}
	ctx, cancel := context.WithTimeout(ctx, parkingTemperatureQueryTimeout)
	defer cancel()
	if err := checkParkingTemperatureSchema(ctx, database); err != nil {
		return data, err
	}
	var exists bool
	if err := database.QueryRowContext(ctx, tireHistoryCarQuery, q.CarID).Scan(&exists); err != nil {
		return data, parkingTemperatureSchemaError(err)
	}
	if !exists {
		return data, errParkingTemperatureCarNotFound
	}
	query := parkingTemperatureQuery
	args := []any{q.CarID, q.From, q.To}
	if q.Cursor != nil {
		query += ` AND (date, id) < ($4, $5)`
		args = append(args, q.Cursor.Date.UTC(), q.Cursor.ID)
	}
	args = append(args, q.Limit+1)
	query += fmt.Sprintf(` ORDER BY date DESC, id DESC LIMIT $%d`, len(args))
	rows, err := database.QueryContext(ctx, query, args...)
	if err != nil {
		return data, parkingTemperatureSchemaError(err)
	}
	defer rows.Close()
	for rows.Next() {
		point, err := scanParkingTemperaturePoint(rows)
		if err != nil {
			return data, err
		}
		if len(data.Points) == q.Limit {
			data.HasMore = true
			break
		}
		data.Points = append(data.Points, point)
	}
	if err := rows.Err(); err != nil {
		return data, err
	}
	data.ReturnedCount = len(data.Points)
	if data.HasMore {
		last := data.Points[len(data.Points)-1]
		next, err := encodeTireHistoryCursor(tireHistoryCursor{
			Version: 1, CarID: q.CarID, From: q.From, To: q.To, Date: last.RecordedAt, ID: last.PositionID,
		}, key)
		if err != nil {
			return data, err
		}
		data.NextCursor = &next
	}
	return data, nil
}

func scanParkingTemperaturePoint(row rowScanner) (parkingTemperaturePoint, error) {
	var point parkingTemperaturePoint
	var inside, outside sql.NullFloat64
	if err := row.Scan(&point.PositionID, &point.CarID, &point.RecordedAt, &inside, &outside); err != nil {
		return point, err
	}
	point.RecordedAt = point.RecordedAt.UTC()
	point.InsideTemp = finiteParkingTemperature(inside)
	point.OutsideTemp = finiteParkingTemperature(outside)
	return point, nil
}

func finiteParkingTemperature(value sql.NullFloat64) *float64 {
	if !value.Valid || math.IsNaN(value.Float64) || math.IsInf(value.Float64, 0) {
		return nil
	}
	return &value.Float64
}
