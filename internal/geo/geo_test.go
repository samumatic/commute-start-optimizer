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
