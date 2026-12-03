package geo

import "math"

const earthRadiusM = 6_371_000.0

// pointTolerance is the inclusive edge/vertex tolerance in degrees (~1 mm).
const pointTolerance = 1e-8

// Point is a polygon vertex.
type Point struct {
	Lat float64
	Lon float64
}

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

// PointInPolygon reports whether a coordinate is inside a polygon using
// even-odd ray casting. Points on an edge or vertex count as inside.
func PointInPolygon(points []Point, lat, lon float64) bool {
	if len(points) < 3 {
		return false
	}

	inside := false
	j := len(points) - 1
	for i := range points {
		pi, pj := points[i], points[j]
		if pointOnSegment(pi, pj, lat, lon) {
			return true
		}
		if (pi.Lat > lat) != (pj.Lat > lat) {
			x := (pj.Lon-pi.Lon)*(lat-pi.Lat)/(pj.Lat-pi.Lat) + pi.Lon
			if lon < x {
				inside = !inside
			}
		}
		j = i
	}
	return inside
}

func pointOnSegment(a, b Point, lat, lon float64) bool {
	minLat, maxLat := math.Min(a.Lat, b.Lat), math.Max(a.Lat, b.Lat)
	minLon, maxLon := math.Min(a.Lon, b.Lon), math.Max(a.Lon, b.Lon)
	if lat < minLat-pointTolerance || lat > maxLat+pointTolerance ||
		lon < minLon-pointTolerance || lon > maxLon+pointTolerance {
		return false
	}

	dx, dy := b.Lon-a.Lon, b.Lat-a.Lat
	length := math.Hypot(dx, dy)
	if length <= pointTolerance {
		return math.Hypot(lon-a.Lon, lat-a.Lat) <= pointTolerance
	}
	cross := (lon-a.Lon)*dy - (lat-a.Lat)*dx
	return math.Abs(cross)/length <= pointTolerance
}
