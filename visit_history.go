package main

import (
	"context"
	"database/sql"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var visitPath = regexp.MustCompile(`^/api/v1/cars/([0-9]+)/visits$`)

// Cursor applies after lead: the first row on page two still knows the
// departure on page one. No location, navigation or labels are written to SQL.
const visitSQL = `WITH ordered AS (
 SELECT d.id,d.start_date,d.end_date,d.start_position_id,d.end_position_id,d.end_address_id,
 (to_jsonb(d)->>'end_km')::float8 end_km,lead((to_jsonb(d)->>'start_km')::float8) OVER w AS next_km,
 lead(d.id) OVER w AS next_id,lead(d.start_date) OVER w AS next_start,lead(d.start_position_id) OVER w AS next_position
 FROM drives d WHERE d.car_id=$1 WINDOW w AS (ORDER BY d.start_date,d.id)
)
SELECT d.id,d.start_date,d.end_date,d.next_id,d.next_start,
 p.latitude::float8,p.longitude::float8,n.latitude::float8,n.longitude::float8,
 s.latitude::float8,s.longitude::float8,
 coalesce(nullif(to_jsonb(a)->>'display_name',''),nullif(to_jsonb(a)->>'name',''),to_jsonb(a)->>'road',''),
 coalesce(abs(d.next_km-d.end_km)>0.100001,false),
 coalesce(meta.raw->>'type',''),coalesce(meta.raw->>'category',meta.raw->>'class',''),
 coalesce(nullif(to_jsonb(a)->>'name',''),meta.raw->>'name',meta.raw#>>'{namedetails,name}',meta.raw#>>'{address,shop}',meta.raw#>>'{address,amenity}',''),
 coalesce(nullif(meta.raw#>>'{extratags,brand}',''),meta.raw#>>'{namedetails,brand}',''),
 coalesce(meta.raw#>>'{extratags,operator}',''),coalesce(meta.raw#>>'{extratags,access}',''),
 coalesce(nullif(trim(to_jsonb(a)->>'city'),''),nullif(meta.raw#>>'{address,city}',''),nullif(meta.raw#>>'{address,town}',''),meta.raw#>>'{address,village}',''),
 coalesce(nullif(trim(to_jsonb(a)->>'road'),''),meta.raw#>>'{address,road}','')
 FROM ordered d
 LEFT JOIN positions p ON p.id=d.end_position_id AND p.car_id=$1
 LEFT JOIN positions n ON n.id=d.next_position AND n.car_id=$1
 LEFT JOIN positions s ON s.id=d.start_position_id AND s.car_id=$1
 LEFT JOIN addresses a ON a.id=d.end_address_id
 CROSS JOIN LATERAL (SELECT to_jsonb(a)->'raw' AS raw OFFSET 0) meta
 WHERE d.end_date>=d.start_date AND ($2::bigint=0 OR d.id<$2)
 ORDER BY d.id DESC LIMIT 501`

// Only expose bounded place labels, never the raw geocoding response.
type visitVenue struct {
	Kind     string `json:"kind"`
	Name     string `json:"name,omitempty"`
	Brand    string `json:"brand,omitempty"`
	Operator string `json:"operator,omitempty"`
}

func visitLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) > 160 || s == "-" || strings.EqualFold(s, "unknown") {
		return ""
	}
	return s
}
func visitVenueFor(kind, category, name, brand, operator, access string) *visitVenue {
	v := visitVenue{Name: visitLabel(name), Brand: visitLabel(brand)}
	switch {
	case kind == "parking":
		v.Kind = "parking"
		if access != "private" && access != "no" {
			v.Operator = visitLabel(operator)
		}
	case kind == "fuel" || kind == "gas_station":
		v.Kind = "fuel"
		v.Operator = visitLabel(operator)
	case category == "shop" || category == "office" || category == "tourism" || category == "leisure" || category == "amenity" || category == "healthcare" || kind == "mall":
		v.Kind = "place"
		v.Operator = visitLabel(operator)
	default:
		return nil
	}
	if v.Name == "" && v.Brand == "" && v.Operator == "" {
		return nil
	}
	return &v
}

type visitRecord struct {
	City       string      `json:"city,omitempty"`
	Road       string      `json:"road,omitempty"`
	Venue      *visitVenue `json:"venue,omitempty"`
	TravelGap  bool        `json:"travelGap,omitempty"`
	ID         int64       `json:"id"`
	Start      int64       `json:"start"`
	Arrival    int64       `json:"arrival"`
	Next       int64       `json:"next,omitempty"`
	Departure  int64       `json:"departure,omitempty"`
	Point      *[2]float64 `json:"point,omitempty"`
	Origin     *[2]float64 `json:"origin,omitempty"`
	Address    string      `json:"address"`
	Prior      []string    `json:"prior,omitempty"`
	Navigation *visitLeg   `json:"navigation,omitempty"`
	Matched    bool        `json:"matched"`
	Stop       string      `json:"stop"`
}

func visitPoint(x, y sql.NullFloat64) *[2]float64 {
	if !x.Valid || !y.Valid || !validRoadPoint(x.Float64, y.Float64) {
		return nil
	}
	return &[2]float64{x.Float64, y.Float64}
}

func (v *visitRecord) qualify(now time.Time, departure sql.NullTime, next *[2]float64, doors []time.Time) {
	at := time.Unix(v.Arrival, 0)
	until := now
	if departure.Valid {
		until = departure.Time
		if !until.After(at) {
			return
		}
		if v.Point == nil || next == nil {
			return
		}
		distance := haversineM(v.Point[0], v.Point[1], next[0], next[1])
		if distance > 100 || until.Sub(at) < 5*time.Minute && distance > 35 {
			return
		}
		v.Departure = until.Unix()
	}
	gap := until.Sub(at)
	k := sort.Search(len(doors), func(i int) bool { return !doors[i].Before(at) })
	switch {
	case gap <= 0:
		return
	case k < len(doors) && doors[k].Before(until):
		v.Stop = "door"
	case gap >= 5*time.Minute:
		v.Stop = "parked"
	case gap >= time.Minute && departure.Valid:
		v.Stop = "brief"
	case v.Matched && departure.Valid:
		v.Stop = "arrival"
	}
}
func visitPage(ctx context.Context, database *sql.DB, id int, before int64, legs []visitLeg, doors []time.Time) ([]visitRecord, int64, error) {
	rows, err := database.QueryContext(ctx, visitSQL, id, before)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	records := make([]visitRecord, 0, 500)
	now := time.Now().UTC()
	for rows.Next() {
		if len(records) == 500 {
			return records, records[499].ID, nil
		}
		var v visitRecord
		var start, end time.Time
		var departure sql.NullTime
		var following sql.NullInt64
		var x, y, nx, ny, sx, sy sql.NullFloat64
		var kind, category, name, brand, operator, access string
		if err = rows.Scan(&v.ID, &start, &end, &following, &departure, &x, &y, &nx, &ny, &sx, &sy, &v.Address, &v.TravelGap, &kind, &category, &name, &brand, &operator, &access, &v.City, &v.Road); err != nil {
			return nil, 0, err
		}
		v.City, v.Road = visitLabel(v.City), visitLabel(v.Road)
		v.Venue = visitVenueFor(kind, category, name, brand, operator, access)
		v.Start = start.Unix()
		v.Arrival = end.Unix()
		v.Next = following.Int64
		v.Origin = visitPoint(sx, sy)
		v.Point = visitPoint(x, y)
		v.Navigation, v.Matched = visitEvidence(legs, start, end, v.Point)
		// Prior legs remain searchable as navigation, never as proof of a visit.
		first := sort.Search(len(legs), func(i int) bool { return !legs[i].First.Before(start) })
		for j := first; j < len(legs) && !legs[j].First.After(end); j++ {
			if v.Navigation != nil && legs[j].First.Equal(v.Navigation.First) {
				continue
			}
			if len(v.Prior) < 24 {
				v.Prior = append(v.Prior, legs[j].Name)
			}
		}
		v.qualify(now, departure, visitPoint(nx, ny), doors)
		records = append(records, v)
	}
	return records, 0, rows.Err()
}

func handleVisits(w http.ResponseWriter, r *http.Request, car string) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	if verified, _ := r.Context().Value(ownerAuthenticationContextKey{}).(bool); !verified {
		http.Error(w, "owner required", 401)
		return
	}
	id, err := strconv.Atoi(car)
	if err != nil || id < 1 {
		http.Error(w, "invalid car", 400)
		return
	}
	var before int64
	if r.URL.RawQuery != "" {
		q := r.URL.Query()
		before, err = strconv.ParseInt(q.Get("before"), 10, 64)
		if err != nil || before <= 0 || len(q) != 1 || len(q["before"]) != 1 {
			http.Error(w, "invalid cursor", 400)
			return
		}
	}
	if parkingEvents != nil && parkingEvents.visits == nil {
		http.NotFound(w, r)
		return
	}
	if db == nil || parkingEvents == nil {
		http.Error(w, "unavailable", 503)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var exists bool
	if err = db.QueryRowContext(ctx, tireHistoryCarQuery, id).Scan(&exists); err != nil {
		http.Error(w, "unavailable", 503)
		return
	}
	if !exists {
		http.NotFound(w, r)
		return
	}
	legs, healthy := parkingEvents.visits.snapshot(id)
	// Older push entries are intent only. They never have a destination pin.
	if navigationPush != nil {
		oldest := time.Now().UTC()
		if len(legs) > 0 {
			oldest = legs[0].First
		}
		days := parkingEvents.visits.days
		for _, old := range navigationPush.historyForCar(id, navigationPushHistoryLimit) {
			at, err := time.Parse(time.RFC3339Nano, old.StartedAt)
			if err != nil || old.Destination == "" || !at.Before(oldest) || days > 0 && at.Before(time.Now().UTC().AddDate(0, 0, -days)) {
				continue
			}
			leg := visitLeg{Name: old.Destination, First: at, Last: at, Reason: "legacy"}
			if ended, e := time.Parse(time.RFC3339Nano, old.EndedAt); e == nil && ended.After(at) {
				leg.End = &ended
				leg.Last = ended
			}
			legs = append([]visitLeg{leg}, legs...)
		}
	}
	sort.SliceStable(legs, func(i, j int) bool { return legs[i].First.Before(legs[j].First) })
	var doors []time.Time
	for _, e := range parkingEvents.events(id, time.Time{}, time.Now()) {
		if e.Value == "true" && (e.Field == "doors_open" || isNamedDoorField(e.Field)) {
			if d, err := time.Parse(time.RFC3339Nano, e.ObservedAt); err == nil {
				doors = append(doors, d)
			}
		}
	}
	sort.Slice(doors, func(i, j int) bool { return doors[i].Before(doors[j]) })
	records, cursor, err := visitPage(ctx, db, id, before, legs, doors)
	if err != nil {
		http.Error(w, "history unavailable", 503)
		return
	}
	writeJSON(w, 200, map[string]any{"version": 1, "car": id, "healthy": healthy, "records": records, "before": cursor})
}
