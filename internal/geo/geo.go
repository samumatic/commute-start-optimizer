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

// Length is the length of the polyline in metres.
func Length(pts []Point) float64 {
	var sum float64
	for i := 1; i < len(pts); i++ {
		sum += dist(pts[i-1], pts[i])
	}
	return sum
}

func dist(a, b Point) float64 {
	cos := math.Cos((a.Lat + b.Lat) / 2 * math.Pi / 180)
	return math.Hypot((b.Lon-a.Lon)*math.Pi/180*earthR*cos, (b.Lat-a.Lat)*math.Pi/180*earthR)
}

// Overlap returns how many metres of line run along route in the same direction: within tol
// metres of it and heading within 45° of the route's heading there. Two carriageways of one
// motorway lie only metres apart, so the heading is what tells them apart.
func Overlap(line, route []Point, tol float64) float64 {
	if len(line) < 2 || len(route) < 2 {
		return 0
	}
	// Only route segments near the line's bounding box can match.
	minLat, maxLat, minLon, maxLon := line[0].Lat, line[0].Lat, line[0].Lon, line[0].Lon
	for _, p := range line {
		minLat, maxLat = math.Min(minLat, p.Lat), math.Max(maxLat, p.Lat)
		minLon, maxLon = math.Min(minLon, p.Lon), math.Max(maxLon, p.Lon)
	}
	pad := (tol + 50) / earthR * 180 / math.Pi
	padLon := pad / math.Cos(minLat*math.Pi/180)
	var segs [][2]Point
	for i := 1; i < len(route); i++ {
		a, b := route[i-1], route[i]
		if math.Max(a.Lat, b.Lat) < minLat-pad || math.Min(a.Lat, b.Lat) > maxLat+pad ||
			math.Max(a.Lon, b.Lon) < minLon-padLon || math.Min(a.Lon, b.Lon) > maxLon+padLon {
			continue
		}
		segs = append(segs, [2]Point{a, b})
	}
	if len(segs) == 0 {
		return 0
	}
	const step = 20.0 // metres between checked points
	var sum float64
	for i := 1; i < len(line); i++ {
		a, b := line[i-1], line[i]
		l := dist(a, b)
		if l == 0 {
			continue
		}
		h := heading(a, b)
		n := int(math.Ceil(l / step))
		for k := 0; k < n; k++ {
			f := (float64(k) + 0.5) / float64(n)
			p := Point{Lat: a.Lat + (b.Lat-a.Lat)*f, Lon: a.Lon + (b.Lon-a.Lon)*f}
			best, bestH := math.Inf(1), 0.0
			for _, s := range segs {
				if d := DistanceToRoute(p, s[:]); d < best {
					best, bestH = d, heading(s[0], s[1])
				}
			}
			if best <= tol && angleDiff(h, bestH) <= 45 {
				sum += l / float64(n)
			}
		}
	}
	return sum
}

// heading is the compass bearing from a to b in degrees, on a local flat projection.
func heading(a, b Point) float64 {
	cos := math.Cos((a.Lat + b.Lat) / 2 * math.Pi / 180)
	return math.Mod(math.Atan2((b.Lon-a.Lon)*cos, b.Lat-a.Lat)*180/math.Pi+360, 360)
}

func angleDiff(a, b float64) float64 {
	return math.Abs(math.Mod(a-b+540, 360) - 180)
}

// Along returns how far along route, in metres from its start, the point of route nearest to p
// lies, and how far p is from it.
func Along(p Point, route []Point) (along, off float64) {
	if len(route) == 0 {
		return 0, math.Inf(1)
	}
	cos := math.Cos(p.Lat * math.Pi / 180)
	proj := func(q Point) (float64, float64) {
		return (q.Lon - p.Lon) * math.Pi / 180 * earthR * cos, (q.Lat - p.Lat) * math.Pi / 180 * earthR
	}
	ax, ay := proj(route[0])
	off = math.Hypot(ax, ay)
	var sum float64
	for i, q := range route[1:] {
		bx, by := proj(q)
		seg := dist(route[i], q) // true segment length; the projection is only for finding the nearest spot
		dx, dy := bx-ax, by-ay
		l2 := dx*dx + dy*dy
		t := 0.0
		if l2 > 0 {
			t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l2))
		}
		if d := math.Hypot(ax+t*dx, ay+t*dy); d < off {
			off, along = d, sum+t*seg
		}
		sum += seg
		ax, ay = bx, by
	}
	return along, off
}
