package geo

import "math"

const earthRadiusM = 6_371_000.0

// DistanceM returns the great-circle distance between two coordinates in
// metres using the haversine formula.
func DistanceM(lat1, lon1, lat2, lon2 float64) float64 {
	phi1 := lat1 * math.Pi / 180
	phi2 := lat2 * math.Pi / 180
	dPhi := (lat2 - lat1) * math.Pi / 180
	dLambda := (lon2 - lon1) * math.Pi / 180

	a := math.Sin(dPhi/2)*math.Sin(dPhi/2) +
		math.Cos(phi1)*math.Cos(phi2)*math.Sin(dLambda/2)*math.Sin(dLambda/2)
	return earthRadiusM * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}

// FenceFact is the geometric truth the gateway reports to the backend.
type FenceFact struct {
	FenceID   string  `json:"fence_id"`
	Inside    bool    `json:"inside"`
	DistanceM float64 `json:"distance_m"`
}

// Evaluate compares a position against a circular fence. The gateway only
// reports geometry; the backend decides what the fact means.
func Evaluate(centerLat, centerLon, radiusM, lat, lon float64) FenceFact {
	d := DistanceM(centerLat, centerLon, lat, lon)
	return FenceFact{
		Inside:    d <= radiusM,
		DistanceM: math.Round(d*10) / 10,
	}
}
