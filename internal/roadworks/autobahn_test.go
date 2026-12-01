package roadworks

import "testing"

func TestParse(t *testing.T) {
	body := []byte(`{"roadworks":[
		{"identifier":"abc","title":" A1 | Bremen - Hamburg ","subtitle":"Kreuz X","description":["line 1","line 2"],
		 "startTimestamp":"2026-11-30T06:00:00.000+0100","coordinate":{"lat":"51.123","long":"7.456"}},
		{"identifier":"","title":"skipped, no id"},
		{"identifier":"num","coordinate":{"lat":50.5,"long":6.5}}
	]}`)
	items, err := Parse("A1", body)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items", len(items))
	}
	a := items[0]
	if a.Title != "A1 | Bremen - Hamburg" || a.Point.Lat != 51.123 || a.Point.Lon != 7.456 || a.Description != "line 1\nline 2" {
		t.Fatalf("got %+v", a)
	}
	if items[1].Point.Lat != 50.5 {
		t.Fatalf("numeric coords: got %+v", items[1].Point)
	}
}
