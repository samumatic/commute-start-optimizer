// Package geo has polyline coding and point-to-route distance.
package geo

import (
	"math"
	"strings"
)

type Point struct{ Lat, Lon float64 }

// Encode writes Google's encoded polyline format (precision 1e5).
func Encode(pts []Point) string {
	var b strings.Builder
	var pLat, pLon int
	for _, p := range pts {
		lat := int(math.Round(p.Lat * 1e5))
		lon := int(math.Round(p.Lon * 1e5))
		encodeValue(&b, lat-pLat)
		encodeValue(&b, lon-pLon)
		pLat, pLon = lat, lon
	}
	return b.String()
}

func encodeValue(b *strings.Builder, v int) {
	u := v << 1
	if v < 0 {
		u = ^u
	}
	for u >= 0x20 {
		b.WriteByte(byte((0x20 | (u & 0x1f)) + 63))
		u >>= 5
	}
	b.WriteByte(byte(u + 63))
}

// Decode reads Google's encoded polyline format. Malformed tails are dropped.
func Decode(s string) []Point {
	var pts []Point
	var lat, lon int
	i := 0
	next := func() (int, bool) {
		var result, shift int
		for {
			if i >= len(s) {
				return 0, false
			}
			c := int(s[i]) - 63
			i++
			result |= (c & 0x1f) << shift
			shift += 5
			if c < 0x20 {
				break
			}
		}
		if result&1 != 0 {
			return ^(result >> 1), true
		}
		return result >> 1, true
	}
	for i < len(s) {
		dlat, ok1 := next()
		dlon, ok2 := next()
		if !ok1 || !ok2 {
			break
		}
		lat += dlat
		lon += dlon
		pts = append(pts, Point{float64(lat) / 1e5, float64(lon) / 1e5})
	}
	return pts
}

const earthR = 6371000.0

// DistanceToRoute returns the shortest distance in metres from p to the polyline.
// Uses a local equirectangular projection, accurate enough at sub-km scale.
func DistanceToRoute(p Point, route []Point) float64 {
	if len(route) == 0 {
		return math.Inf(1)
	}
	cos := math.Cos(p.Lat * math.Pi / 180)
	proj := func(q Point) (float64, float64) {
		return (q.Lon - p.Lon) * math.Pi / 180 * earthR * cos, (q.Lat - p.Lat) * math.Pi / 180 * earthR
	}
	best := math.Inf(1)
	ax, ay := proj(route[0])
	if len(route) == 1 {
		return math.Hypot(ax, ay)
	}
	for _, q := range route[1:] {
		bx, by := proj(q)
		best = math.Min(best, segDist(ax, ay, bx, by))
		ax, ay = bx, by
	}
	return best
}

// segDist is the distance from the origin to segment a-b.
func segDist(ax, ay, bx, by float64) float64 {
	dx, dy := bx-ax, by-ay
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l2))
	}
	return math.Hypot(ax+t*dx, ay+t*dy)
}
