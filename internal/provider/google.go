package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Google uses the Routes API computeRoutes with TRAFFIC_AWARE routing
// (billed as "Compute Routes Pro").
type Google struct {
	Key        string
	Endpoint   string // override for tests
	GeocodeURL string // override for tests
	Client     *http.Client
}

func NewGoogle(key string) *Google {
	return &Google{
		Key:        key,
		Endpoint:   "https://routes.googleapis.com/directions/v2:computeRoutes",
		GeocodeURL: "https://maps.googleapis.com/maps/api/geocode/json",
		Client:     &http.Client{Timeout: 30 * time.Second},
	}
}

func (g *Google) Name() string { return "google" }

type gWaypoint struct {
	Address  string     `json:"address,omitempty"`
	Location *gLocation `json:"location,omitempty"`
}
type gLocation struct {
	LatLng struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
	} `json:"latLng"`
}

func waypoint(s string) gWaypoint {
	if lat, lon, ok := ParseLatLon(s); ok {
		l := &gLocation{}
		l.LatLng.Latitude, l.LatLng.Longitude = lat, lon
		return gWaypoint{Location: l}
	}
	return gWaypoint{Address: s}
}

type gResponse struct {
	Routes []struct {
		DistanceMeters int    `json:"distanceMeters"`
		Duration       string `json:"duration"`
		StaticDuration string `json:"staticDuration"`
		Polyline       struct {
			EncodedPolyline string `json:"encodedPolyline"`
		} `json:"polyline"`
	} `json:"routes"`
}

func (g *Google) Route(ctx context.Context, r Request) (*Result, error) {
	body := map[string]any{
		"origin":            waypoint(r.Origin),
		"destination":       waypoint(r.Destination),
		"travelMode":        "DRIVE",
		"routingPreference": "TRAFFIC_AWARE",
		"languageCode":      "de-DE",
		"units":             "METRIC",
	}
	if !r.Departure.IsZero() {
		body["departureTime"] = r.Departure.UTC().Format(time.RFC3339)
	}
	buf, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.Endpoint, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Goog-Api-Key", g.Key)
	req.Header.Set("X-Goog-FieldMask", "routes.duration,routes.staticDuration,routes.distanceMeters,routes.polyline.encodedPolyline")
	raw, err := do(g.Client, req)
	if err != nil {
		return nil, fmt.Errorf("google: %w", err)
	}
	return parseGoogle(raw)
}

func parseGoogle(raw []byte) (*Result, error) {
	var resp gResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("google: decode: %w", err)
	}
	if len(resp.Routes) == 0 {
		return nil, fmt.Errorf("google: %w", ErrNoRoute)
	}
	rt := resp.Routes[0]
	d, err := parseSeconds(rt.Duration)
	if err != nil {
		return nil, fmt.Errorf("google: duration: %w", err)
	}
	sd, _ := parseSeconds(rt.StaticDuration)
	return &Result{
		DurationS:       d,
		StaticDurationS: sd,
		DistanceM:       rt.DistanceMeters,
		Polyline:        rt.Polyline.EncodedPolyline,
		Raw:             raw,
	}, nil
}

// parseSeconds parses protobuf Duration JSON such as "3725s" or "3725.5s".
func parseSeconds(s string) (int, error) {
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	f, err := strconv.ParseFloat(strings.TrimSuffix(s, "s"), 64)
	if err != nil {
		return 0, err
	}
	return int(f + 0.5), nil
}

// ParseLatLon accepts "lat,lon".
func ParseLatLon(s string) (float64, float64, bool) {
	a, b, ok := strings.Cut(s, ",")
	if !ok {
		return 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
	lon, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, 0, false
	}
	return lat, lon, true
}
