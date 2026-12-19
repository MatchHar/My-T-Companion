package main

import "testing"

func TestDirectionalVisits(t *testing.T) {
	var x directionIndex
	for _, id := range []int64{1, 1, 2} {
		x.add(roadCoveragePoint{id, 43, -79}, roadCoveragePoint{id, 43.0005, -79})
	}
	x.add(roadCoveragePoint{3, 43.0005, -79}, roadCoveragePoint{3, 43, -79})
	x.add(roadCoveragePoint{4, 43, -79.001}, roadCoveragePoint{4, 43.0005, -79.001})
	trail := roadCoverageTrail{Points: [][2]float64{{43, -79}, {43.0005, -79}, {43, -79}, {43.01, -79}}}
	x.annotate(&trail)
	for i, n := range []int{0, 2, 1, 0} {
		if trail.DirectionHeat[i] != n {
			t.Fatal(trail.DirectionHeat)
		}
	}
}
