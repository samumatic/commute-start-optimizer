package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
)

// TomTom uses the Routing API calculateRoute with live + historic traffic.
// Addresses are geocoded once via the Search API and cached in memory.
type TomTom struct {
	Key     string
	BaseURL string // override for tests
	Client  *http.Client

	mu    sync.Mutex
	cache map[string][2]float64
}

func NewTomTom(key string) *TomTom {
	return &TomTom{
		Key:     key,
		BaseURL: "https://api.tomtom.com",
		Client:  &http.Client{Timeout: 30 * time.Second},
		cache:   map[string][2]float64{},
	}
}

func (t *TomTom) Name() string { return "tomtom" }

func (t *TomTom) geocode(ctx context.Context, q string) (float64, float64, error) {
	if lat, lon, ok := ParseLatLon(q); ok {
		return lat, lon, nil
	}
	t.mu.Lock()
	if p, ok := t.cache[q]; ok {
		t.mu.Unlock()
		return p[0], p[1], nil
	}
	t.mu.Unlock()

	u := fmt.Sprintf("%s/search/2/geocode/%s.json?limit=1&countrySet=DE&key=%s",
		t.BaseURL, url.PathEscape(q), url.QueryEscape(t.Key))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, 0, err
	}
	raw, err := do(t.Client, req)
	if err != nil {
		return 0, 0, fmt.Errorf("tomtom geocode: %w", err)
	}
	var resp struct {
		Results []struct {
			Position struct {
				Lat float64 `json:"lat"`
				Lon float64 `json:"lon"`
			} `json:"position"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return 0, 0, fmt.Errorf("tomtom geocode: decode: %w", err)
	}
	if len(resp.Results) == 0 {
		return 0, 0, fmt.Errorf("tomtom geocode: no result for address")
	}
	p := resp.Results[0].Position
	t.mu.Lock()
	t.cache[q] = [2]float64{p.Lat, p.Lon}
	t.mu.Unlock()
	return p.Lat, p.Lon, nil
}

func (t *TomTom) Route(ctx context.Context, r Request) (*Result, error) {
	olat, olon, err := t.geocode(ctx, r.Origin)
	if err != nil {
		return nil, err
	}
	dlat, dlon, err := t.geocode(ctx, r.Destination)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("key", t.Key)
	q.Set("traffic", "true")
	q.Set("travelMode", "car")
	q.Set("routeType", "fastest")
	q.Set("computeTravelTimeFor", "all")
	q.Set("sectionType", "traffic") // slowdowns along the route, for the roadworks page
	if !r.Departure.IsZero() {
		q.Set("departAt", r.Departure.Format(time.RFC3339))
	}
	u := fmt.Sprintf("%s/routing/1/calculateRoute/%f,%f:%f,%f/json?%s",
		t.BaseURL, olat, olon, dlat, dlon, q.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	raw, err := do(t.Client, req)
	if err != nil {
		return nil, fmt.Errorf("tomtom: %w", err)
	}
	return parseTomTom(raw)
}

func parseTomTom(raw []byte) (*Result, error) {
	var resp struct {
		Routes []struct {
			Summary struct {
				LengthInMeters               int `json:"lengthInMeters"`
				TravelTimeInSeconds          int `json:"travelTimeInSeconds"`
				NoTrafficTravelTimeInSeconds int `json:"noTrafficTravelTimeInSeconds"`
			} `json:"summary"`
			Legs []struct {
				Points []struct {
					Latitude  float64 `json:"latitude"`
					Longitude float64 `json:"longitude"`
				} `json:"points"`
			} `json:"legs"`
			Sections []struct {
				SectionType      string `json:"sectionType"`
				StartPointIndex  int    `json:"startPointIndex"`
				EndPointIndex    int    `json:"endPointIndex"`
				SimpleCategory   string `json:"simpleCategory"`
				DelayInSeconds   int    `json:"delayInSeconds"`
				EffectiveSpeedKm int    `json:"effectiveSpeedInKmh"`
			} `json:"sections"`
		} `json:"routes"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("tomtom: decode: %w", err)
	}
	if len(resp.Routes) == 0 {
		return nil, fmt.Errorf("tomtom: %w", ErrNoRoute)
	}
	rt := resp.Routes[0]
	var pts []geo.Point
	for _, leg := range rt.Legs {
		for _, p := range leg.Points {
			pts = append(pts, geo.Point{Lat: p.Latitude, Lon: p.Longitude})
		}
	}
	res := &Result{
		DurationS:       rt.Summary.TravelTimeInSeconds,
		StaticDurationS: rt.Summary.NoTrafficTravelTimeInSeconds,
		DistanceM:       rt.Summary.LengthInMeters,
		Polyline:        geo.Encode(pts),
		Raw:             raw,
		TrafficKnown:    true,
	}
	for _, s := range rt.Sections {
		if s.SectionType != "TRAFFIC" || s.StartPointIndex < 0 || s.EndPointIndex >= len(pts) || s.EndPointIndex <= s.StartPointIndex {
			continue
		}
		res.Traffic = append(res.Traffic, Slowdown{Category: s.SimpleCategory, DelayS: s.DelayInSeconds,
			SpeedKmh: s.EffectiveSpeedKm, Polyline: geo.Encode(pts[s.StartPointIndex : s.EndPointIndex+1])})
	}
	return res, nil
}
