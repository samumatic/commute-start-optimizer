package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/geo"
)

func TestGoogleRoute(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Goog-Api-Key") != "k" || !strings.Contains(r.Header.Get("X-Goog-FieldMask"), "routes.duration") {
			http.Error(w, "bad headers", 400)
			return
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &got)
		io.WriteString(w, `{"routes":[{"distanceMeters":101500,"duration":"4321s","staticDuration":"3900.4s","polyline":{"encodedPolyline":"_p~iF~ps|U"}}]}`)
	}))
	defer srv.Close()
	g := NewGoogle("k")
	g.Endpoint = srv.URL
	dep := time.Date(2026, 12, 2, 7, 0, 0, 0, time.UTC)
	res, err := g.Route(context.Background(), Request{Origin: "A street 1", Destination: "51.0,7.0", Departure: dep})
	if err != nil {
		t.Fatal(err)
	}
	if res.DurationS != 4321 || res.StaticDurationS != 3900 || res.DistanceM != 101500 || res.Polyline == "" || len(res.Raw) == 0 {
		t.Fatalf("got %+v", res)
	}
	if got["departureTime"] != "2026-12-02T07:00:00Z" || got["routingPreference"] != "TRAFFIC_AWARE" {
		t.Fatalf("request body %v", got)
	}
	if o := got["origin"].(map[string]any); o["address"] != "A street 1" {
		t.Fatalf("origin %v", o)
	}
	if d := got["destination"].(map[string]any); d["location"] == nil {
		t.Fatalf("destination should be latLng: %v", d)
	}
}

func TestGoogleLiveOmitsDeparture(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "departureTime") {
			http.Error(w, "unexpected departureTime", 400)
			return
		}
		io.WriteString(w, `{"routes":[{"distanceMeters":1,"duration":"60s"}]}`)
	}))
	defer srv.Close()
	g := NewGoogle("k")
	g.Endpoint = srv.URL
	if _, err := g.Route(context.Background(), Request{Origin: "a", Destination: "b"}); err != nil {
		t.Fatal(err)
	}
}

func TestGoogleErrors(t *testing.T) {
	if _, err := parseGoogle([]byte(`{}`)); err == nil {
		t.Fatal("want ErrNoRoute")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"quota"}}`, 429)
	}))
	defer srv.Close()
	g := NewGoogle("secret")
	g.Endpoint = srv.URL
	_, err := g.Route(context.Background(), Request{Origin: "a", Destination: "b"})
	if err == nil || !strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("got %v", err)
	}
}

func TestTomTomRoute(t *testing.T) {
	geocodes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/search/2/geocode/"):
			geocodes++
			io.WriteString(w, `{"results":[{"position":{"lat":52.5,"lon":13.4}}]}`)
		case strings.HasPrefix(r.URL.Path, "/routing/1/calculateRoute/52.500000,13.400000:48.150000,11.600000/json"):
			q := r.URL.Query()
			if q.Get("traffic") != "true" || q.Get("departAt") == "" || q.Get("key") != "k" || q.Get("sectionType") != "traffic" {
				http.Error(w, "bad query "+r.URL.RawQuery, 400)
				return
			}
			io.WriteString(w, `{"routes":[{"summary":{"lengthInMeters":99000,"travelTimeInSeconds":4000,"noTrafficTravelTimeInSeconds":3600},
				"legs":[{"points":[{"latitude":52.5,"longitude":13.4},{"latitude":50,"longitude":12},{"latitude":48.15,"longitude":11.6}]}],
				"sections":[{"startPointIndex":0,"endPointIndex":2,"sectionType":"TRAVEL_MODE","travelMode":"car"},
				 {"startPointIndex":1,"endPointIndex":2,"sectionType":"TRAFFIC","simpleCategory":"ROAD_WORK","effectiveSpeedInKmh":40,"delayInSeconds":250}]}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	tt := NewTomTom("k")
	tt.BaseURL = srv.URL
	req := Request{Origin: "Some Str. 1, Town", Destination: "48.15,11.6", Departure: time.Now().Add(time.Hour)}
	for i := 0; i < 2; i++ {
		res, err := tt.Route(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if res.DurationS != 4000 || res.StaticDurationS != 3600 || res.DistanceM != 99000 || res.Polyline == "" {
			t.Fatalf("got %+v", res)
		}
		if !res.TrafficKnown || len(res.Traffic) != 1 || res.Traffic[0].Category != "ROAD_WORK" || res.Traffic[0].DelayS != 250 ||
			res.Traffic[0].SpeedKmh != 40 || len(geo.Decode(res.Traffic[0].Polyline)) != 2 {
			t.Fatalf("traffic: %+v", res.Traffic)
		}
	}
	if geocodes != 1 {
		t.Fatalf("geocode should be cached, called %d times", geocodes)
	}
}
