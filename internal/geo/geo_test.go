package geo

import (
	"math"
	"testing"
)

func TestDistanceJakartaBandung(t *testing.T) {
	// Monas (-6.175392, 106.827153) to Gedung Sate (-6.902481, 107.618810).
	got := DistanceM(-6.175392, 106.827153, -6.902481, 107.618810)
	want := 119_700.0
	if math.Abs(got-want) > 1_000 {
		t.Fatalf("distance = %.0f m, want ~%.0f m", got, want)
	}
}

func TestEvaluateInsideOutside(t *testing.T) {
	inside := Evaluate(-6.2297, 106.8290, 500, -6.229745, 106.829034)
	if !inside.Inside {
		t.Fatalf("expected inside, got %+v", inside)
	}
	if inside.DistanceM >= 500 {
		t.Fatalf("distance = %v", inside.DistanceM)
	}

	outside := Evaluate(-6.2297, 106.8290, 500, -6.2399, 106.8290)
	if outside.Inside {
		t.Fatalf("expected outside, got %+v", outside)
	}
	if outside.DistanceM <= 500 {
		t.Fatalf("distance = %v", outside.DistanceM)
	}
}

func TestEvaluateBoundary(t *testing.T) {
	// A point exactly on the radius is inside (<=), matching the contract's
	// "distance_m <= radius_m" reading.
	got := Evaluate(0, 0, 0, 0, 0)
	if !got.Inside || got.DistanceM != 0 {
		t.Fatalf("zero-radius fence = %+v", got)
	}
}
