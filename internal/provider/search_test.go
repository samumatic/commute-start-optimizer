package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTomTomSearch(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.Write([]byte(`{"results":[
			{"type":"POI","poi":{"name":"Some Arena"},"address":{"freeformAddress":"Arenastr. 1, 12345 Town"},"position":{"lat":50.1,"lon":6.9}},
			{"type":"Point Address","address":{"freeformAddress":"Main St 5, 12345 Town"},"position":{"lat":52.2,"lon":13.1}}]}`))
	}))
	defer srv.Close()
	tt := NewTomTom("k")
	tt.BaseURL = srv.URL
	ps, err := tt.Search(context.Background(), "Main St 5/b", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "Main%20St%205%2Fb.json") {
		t.Fatalf("query not path-escaped: %s", path)
	}
	if len(ps) != 2 || ps[0].Label != "Some Arena, Arenastr. 1, 12345 Town" || ps[1].Coords() != "52.200000,13.100000" {
		t.Fatalf("got %+v", ps)
	}
}

func TestGoogleGeocode(t *testing.T) {
	body := `{"status":"OK","results":[{"formatted_address":"Main St 5, Town","geometry":{"location":{"lat":51.2,"lng":7.1}}}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("address") != "Main St 5" || r.URL.Query().Get("key") != "k" {
			t.Errorf("query %v", r.URL.Query())
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	g := NewGoogle("k")
	g.GeocodeURL = srv.URL
	ps, err := g.Search(context.Background(), "Main St 5", 5)
	if err != nil || len(ps) != 1 || ps[0].Lon != 7.1 {
		t.Fatalf("got %+v %v", ps, err)
	}
	body = `{"status":"ZERO_RESULTS","results":[]}`
	if ps, err := g.Search(context.Background(), "Main St 5", 5); err != nil || len(ps) != 0 {
		t.Fatalf("zero: %+v %v", ps, err)
	}
	body = `{"status":"REQUEST_DENIED","error_message":"API not enabled"}`
	if _, err := g.Search(context.Background(), "Main St 5", 5); err == nil || !strings.Contains(err.Error(), "REQUEST_DENIED") {
		t.Fatalf("denied: %v", err)
	}
}
