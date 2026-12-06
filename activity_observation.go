package main

import (
	"context"
	"database/sql"
	"math"
	"time"
)

// One atomic TeslaMate position record, independent of the retained MQTT state.
// recorded_at is the database observation time, never HTTP receipt or sleep time.
// No coordinates or commands are needed by the overview activity card.
type activityObservation struct {
	Source      string    `json:"source"`
	CarID       int       `json:"car_id"`
	PositionID  int64     `json:"position_id"`
	RecordedAt  time.Time `json:"recorded_at"`
	DriveID     *int64    `json:"drive_id"`
	Odometer    *float64  `json:"odometer"`
	Speed       *float64  `json:"speed"`
	Elevation   *float64  `json:"elevation"`
	InsideTemp  *float64  `json:"inside_temp"`
	OutsideTemp *float64  `json:"outside_temp"`
}

const activityObservationQuery = `SELECT id, car_id, date, drive_id, odometer,
	speed, elevation, inside_temp, outside_temp FROM positions
	WHERE car_id = $1 AND date <= $2 ORDER BY date DESC, id DESC LIMIT 1`

func fetchActivityObservation(ctx context.Context, carID int, now time.Time) *activityObservation {
	if db == nil || carID <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	observation, err := scanActivityObservation(db.QueryRowContext(ctx,
		activityObservationQuery, carID, now.Add(5*time.Second)), carID, now)
	// Optional enrichment: missing/older schema, timeout and no data must not
	// take down the existing doors/software status or substitute a fresh clock.
	if err != nil {
		return nil
	}
	return observation
}

func scanActivityObservation(row rowScanner, carID int, now time.Time) (*activityObservation, error) {
	value := activityObservation{Source: "teslamate_position"}
	var drive sql.NullInt64
	var odometer, speed, elevation, inside, outside sql.NullFloat64
	if err := row.Scan(&value.PositionID, &value.CarID, &value.RecordedAt, &drive,
		&odometer, &speed, &elevation, &inside, &outside); err != nil {
		return nil, err
	}
	if value.CarID != carID || value.PositionID <= 0 || value.RecordedAt.Unix() <= 0 ||
		value.RecordedAt.After(now.Add(5*time.Second)) {
		return nil, nil
	}
	value.RecordedAt = value.RecordedAt.UTC()
	if drive.Valid && drive.Int64 > 0 {
		value.DriveID = &drive.Int64
	}
	finite := func(input sql.NullFloat64, nonnegative bool) *float64 {
		if !input.Valid || math.IsNaN(input.Float64) || math.IsInf(input.Float64, 0) ||
			(nonnegative && input.Float64 < 0) {
			return nil
		}
		return &input.Float64
	}
	value.Odometer, value.Speed = finite(odometer, true), finite(speed, true)
	value.Elevation, value.InsideTemp, value.OutsideTemp = finite(elevation, false), finite(inside, false), finite(outside, false)
	return &value, nil
}
