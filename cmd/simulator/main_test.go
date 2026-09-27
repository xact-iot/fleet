package main

import (
	"math"
	"testing"
)

func TestOrientationCardinalDirections(t *testing.T) {
	center := point{15.3, -61.39}
	tests := []struct {
		next point
		want float64
	}{
		{point{15.31, -61.39}, 0},
		{point{15.3, -61.38}, 90},
		{point{15.29, -61.39}, 180},
		{point{15.3, -61.40}, 270},
	}
	for _, tc := range tests {
		if got := orientation(center, tc.next); math.Abs(got-tc.want) > 0.001 {
			t.Errorf("orientation to %+v = %f, want %f", tc.next, got, tc.want)
		}
	}
}
