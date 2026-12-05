package geo

import (
	"math"
	"testing"
)

// Example from Google's polyline algorithm documentation.
const docPoly = "_p~iF~ps|U_ulLnnqC_mqNvxq`@"

func TestDecodeEncode(t *testing.T) {
	pts := Decode(docPoly)
	want := []Point{{38.5, -120.2}, {40.7, -120.95}, {43.252, -126.453}}
	if len(pts) != len(want) {
		t.Fatalf("got %v", pts)
	}
	for i := range want {
		if math.Abs(pts[i].Lat-want[i].Lat) > 1e-9 || math.Abs(pts[i].Lon-want[i].Lon) > 1e-9 {
			t.Fatalf("point %d: got %v want %v", i, pts[i], want[i])
		}
	}
	if got := Encode(want); got != docPoly {
		t.Fatalf("encode: got %q", got)
	}
	if got := Decode("_p~iF~ps|U_ul"); len(got) != 1 {
		t.Fatalf("truncated input: got %v", got)
	}
}

func TestDistanceToRoute(t *testing.T) {
	// east-west segment along latitude 51; a point ~0.0045 deg north is ~500 m away
	route := []Point{{51, 7}, {51, 7.1}}
	d := DistanceToRoute(Point{51.0045, 7.05}, route)
	if d < 480 || d > 520 {
		t.Fatalf("got %.0f m", d)
	}
	// beyond the end: distance to the endpoint
	d = DistanceToRoute(Point{51, 7.2}, route)
	if d < 6900 || d > 7100 {
		t.Fatalf("got %.0f m", d)
	}
}

func TestOverlap(t *testing.T) {
	// A route heading north, and a 1 km roadwork on it.
	route := []Point{{51.00, 7.0}, {51.05, 7.0}}
	work := []Point{{51.01, 7.0}, {51.019, 7.0}}
	if got := Overlap(work, route, 30); got < 950 || got > 1050 {
		t.Fatalf("same direction: got %.0f m", got)
	}
	// The other carriageway: same line, driven south.
	back := []Point{work[1], work[0]}
	if got := Overlap(back, route, 30); got != 0 {
		t.Fatalf("opposite direction: got %.0f m", got)
	}
	// A parallel road 200 m east.
	east := []Point{{51.01, 7.00286}, {51.019, 7.00286}}
	if got := Overlap(east, route, 30); got != 0 {
		t.Fatalf("parallel road: got %.0f m", got)
	}
	if l := Length(work); l < 990 || l > 1010 {
		t.Fatalf("length: got %.0f m", l)
	}
}

func TestAlong(t *testing.T) {
	route := []Point{{Lat: 51.0, Lon: 7.0}, {Lat: 51.01, Lon: 7.0}, {Lat: 51.02, Lon: 7.0}}
	along, off := Along(Point{Lat: 51.015, Lon: 7.0001}, route)
	if along < 1650 || along > 1690 || off > 10 {
		t.Fatalf("along %.0f off %.1f", along, off)
	}
	if a, _ := Along(Point{Lat: 50.99, Lon: 7.0}, route); a != 0 {
		t.Fatalf("before start: %.0f", a)
	}
}
