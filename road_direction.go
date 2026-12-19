package main

import "math"

// A directional sample is evidence for a small area, not a matched street.
// Limit memory independently from the existing grid and polyline budgets.
type directionKey struct {
	roadCellKey
	heading int
}
type directionCounter struct {
	last  int64
	count int
}
type directionIndex struct {
	counts   map[directionKey]directionCounter
	overflow bool
}

func directedSamples(a, b roadCoveragePoint, visit func(directionKey)) {
	d := haversineM(a.Lat, a.Lon, b.Lat, b.Lon)
	if d < 3 || d > 300 || math.Abs(a.Lon-b.Lon) > 180 {
		return
	}
	bearing := math.Atan2((b.Lon-a.Lon)*math.Cos((a.Lat+b.Lat)*math.Pi/360), b.Lat-a.Lat)
	heading := (int(math.Round(bearing*4/math.Pi)) + 8) % 8
	n := int(math.Ceil(d / 20))
	for i := 0; i < n; i++ {
		t := (float64(i) + 0.5) / float64(n)
		visit(directionKey{roadCellFor(a.Lat+(b.Lat-a.Lat)*t, a.Lon+(b.Lon-a.Lon)*t, 50), heading})
	}
}
func (x *directionIndex) add(a, b roadCoveragePoint) {
	if x.overflow {
		return
	}
	if x.counts == nil {
		x.counts = make(map[directionKey]directionCounter)
	}
	directedSamples(a, b, func(k directionKey) {
		if x.overflow {
			return
		}
		v, ok := x.counts[k]
		if ok && v.last == b.DriveID {
			return
		}
		if !ok && len(x.counts) >= 320000 {
			x.overflow = true
			x.counts = nil
			return
		}
		x.counts[k] = directionCounter{b.DriveID, v.count + 1}
	})
}
func (x *directionIndex) annotate(t *roadCoverageTrail) {
	if x.overflow || len(x.counts) == 0 {
		return
	}
	// Zero marks insufficient evidence. Do not replace the legacy heat field.
	heat := make([]int, len(t.Points))
	any := false
	for i := 1; i < len(t.Points); i++ {
		a, b := t.Points[i-1], t.Points[i]
		n := -1
		directedSamples(roadCoveragePoint{t.DriveID, a[0], a[1]}, roadCoveragePoint{t.DriveID, b[0], b[1]}, func(k directionKey) {
			if v := x.counts[k].count; n < 0 || v < n {
				n = v
			}
		})
		if n > 0 {
			heat[i] = n
			any = true
		}
	}
	if any {
		t.DirectionHeat = heat
	}
}
