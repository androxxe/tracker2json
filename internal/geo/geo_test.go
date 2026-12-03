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

func TestPointInPolygonSquare(t *testing.T) {
	square := []Point{
		{Lat: -6.2280, Lon: 106.8270},
		{Lat: -6.2280, Lon: 106.8310},
		{Lat: -6.2320, Lon: 106.8310},
		{Lat: -6.2320, Lon: 106.8270},
	}

	tests := []struct {
		name       string
		lat, lon   float64
		wantInside bool
	}{
		{"center", -6.2300, 106.8290, true},
		{"outside north", -6.2270, 106.8290, false},
		{"outside east", -6.2300, 106.8320, false},
		{"edge west", -6.2300, 106.8270, true},
		{"edge north", -6.2280, 106.8290, true},
		{"vertex", -6.2280, 106.8270, true},
		{"just outside edge", -6.2300, 106.82699, false},
		{"within tolerance", -6.2300, 106.827000005, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PointInPolygon(square, tt.lat, tt.lon); got != tt.wantInside {
				t.Fatalf("inside = %v, want %v", got, tt.wantInside)
			}
		})
	}
}

func TestPointInPolygonConcave(t *testing.T) {
	// L-shape: the (3,3) corner is cut out.
	lShape := []Point{
		{Lat: 0, Lon: 0},
		{Lat: 0, Lon: 4},
		{Lat: 2, Lon: 4},
		{Lat: 2, Lon: 2},
		{Lat: 4, Lon: 2},
		{Lat: 4, Lon: 0},
	}
	if !PointInPolygon(lShape, 1, 1) {
		t.Fatal("point in lower arm should be inside")
	}
	if !PointInPolygon(lShape, 1, 3) {
		t.Fatal("point in upper arm should be inside")
	}
	if PointInPolygon(lShape, 3, 3) {
		t.Fatal("point in removed corner should be outside")
	}
}

func TestPointInPolygonDegenerate(t *testing.T) {
	if PointInPolygon(nil, 0, 0) {
		t.Fatal("empty polygon must be outside")
	}
	if PointInPolygon([]Point{{Lat: 0, Lon: 0}, {Lat: 1, Lon: 1}}, 0.5, 0.5) {
		t.Fatal("two-point polygon must be outside")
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
