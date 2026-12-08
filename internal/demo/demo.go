// Package demo fills an empty database with made-up commutes, samples and roadworks, for trying the
// app without API keys and for screenshots. Nothing in it is anyone's real schedule.
package demo

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/samumatic/wannlos/internal/geo"
	"github.com/samumatic/wannlos/internal/slots"
	"github.com/samumatic/wannlos/internal/store"
)

// route is a 50 km drive along the A7, encoded like a provider's polyline.
// Geometry from OpenStreetMap data (© OpenStreetMap contributors, ODbL), routed with OSRM.
//
//go:embed route.txt
var route string

const (
	User     = "admin"
	Password = "demo-password"
	weeks    = 8
)

// Fill creates the demo account and its data in an empty database.
func Fill(ctx context.Context, st *store.Store, now time.Time, loc *time.Location) error {
	n, err := st.UserCount(ctx)
	if err != nil {
		return err
	}
	if n > 0 {
		return errors.New("the database already has accounts: demo data goes into an empty one")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(Password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	uid, err := st.CreateUser(ctx, store.User{Username: User, DisplayName: "Admin", Role: store.RoleAdmin}, string(hash), true)
	if err != nil {
		return err
	}
	if err := st.SaveSettings(ctx, map[string]string{"COMMUTE_TZ": loc.String(), "PUBLIC_REPORT": "off"}); err != nil {
		return err
	}

	out := geo.Decode(strings.TrimSpace(route))
	back := make([]geo.Point, len(out))
	for i, p := range out {
		back[len(out)-1-i] = p
	}
	weekdays := []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday}
	morning, _ := slots.ParseWindow("06:30-08:30")
	evening, _ := slots.ParseWindow("15:30-18:30")
	friday, _ := slots.ParseWindow("13:00-16:00")
	arrive, _ := slots.ParseClock("08:30")
	work := store.Commute{Name: "To work", Origin: pt(out[0]), OriginLabel: "Northtown", Destination: pt(out[len(out)-1]),
		DestinationLabel: "Southtown", Weekdays: weekdays, Window: morning, Target: arrive, HasTarget: true, Provider: "tomtom", Enabled: true, Public: true, UserID: uid}
	home := store.Commute{Name: "Home", Origin: work.Destination, OriginLabel: "Southtown", Destination: work.Origin,
		DestinationLabel: "Northtown", Weekdays: weekdays, Window: evening, Provider: "tomtom", Enabled: true, Public: true, UserID: uid,
		PerDay: map[time.Weekday]store.DayTimes{}}
	for _, d := range weekdays {
		home.PerDay[d] = store.DayTimes{Window: evening}
	}
	home.PerDay[time.Friday] = store.DayTimes{Window: friday}
	if work.ID, err = st.SaveCommute(ctx, work); err != nil {
		return err
	}
	if home.ID, err = st.SaveCommute(ctx, home); err != nil {
		return err
	}

	works := roadworks(out, back, now, loc)
	for _, w := range works {
		if err := st.UpsertRoadwork(ctx, w.Roadwork); err != nil {
			return err
		}
		on := map[int64]float64{}
		switch w.on {
		case "work":
			on[work.ID] = w.length
		case "home":
			on[home.ID] = w.length
		}
		if err := st.SetRoadworkRoutes(ctx, w.Identifier, on); err != nil {
			return err
		}
	}

	rng := rand.New(rand.NewPCG(7, 11))
	trips := []struct {
		c        store.Commute
		line     []geo.Point
		peak     float64 // minutes after midnight
		jamAt    float64 // km along the route where queues clear
		staticS  int
		distance int
	}{
		{work, out, 7*60 + 45, 31.5, 2580, 50190},
		{home, back, 16*60 + 50, 13.5, 2610, 50240},
	}
	start := now.In(loc).AddDate(0, 0, -7*weeks)
	for _, tr := range trips {
		poly := geo.Encode(tr.line)
		for day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc); day.Before(now); day = day.AddDate(0, 0, 1) {
			if !slots.HasDay(tr.c.Weekdays, day.Weekday()) {
				continue
			}
			bad := rng.Float64() < .08 // an accident somewhere: a much slower day
			win := tr.c.On(day.Weekday()).Window
			for _, clk := range win.Clocks(10 * time.Minute) {
				dep := clk.On(day, loc)
				if dep.After(now) {
					break
				}
				extra := rush(tr.peak, float64(clk), day.Weekday()) * (0.85 + .3*rng.Float64())
				if bad {
					extra += 8 + 10*rng.Float64()
				}
				extra += rng.NormFloat64() * 0.8
				extra = math.Max(0, extra)
				s := store.Sample{FetchedAt: dep, DepartureAt: dep, LocalDate: day.Format("2006-01-02"), Weekday: day.Weekday(),
					Slot: clk.String(), Kind: "observed", Provider: "tomtom", CommuteID: tr.c.ID, Origin: tr.c.Origin,
					Destination: tr.c.Destination, StaticDurationS: tr.staticS, DurationS: tr.staticS + int(extra*60),
					DistanceM: tr.distance, Polyline: poly}
				if now.Sub(dep) < 28*24*time.Hour {
					s.TrafficKnown = true
					if extra > 1.5 {
						s.Traffic = append(s.Traffic, store.Slowdown{Category: "JAM", DelayS: int(extra * 60 * .8),
							SpeedKmh: 20 + rng.IntN(25), Polyline: geo.Encode(queue(tr.line, tr.jamAt, 1.2+extra/4))})
					}
				}
				if err := st.InsertSample(ctx, s); err != nil {
					return err
				}
			}
		}
	}
	return demoTrips(ctx, st, now, loc, uid, home)
}

// demoTrips plans two Sunday drives home: one next Sunday, forecast twice so far, and one last
// Sunday, forecast three times and checked live on the day.
func demoTrips(ctx context.Context, st *store.Store, now time.Time, loc *time.Location, uid int64, c store.Commute) error {
	rng := rand.New(rand.NewPCG(3, 5))
	win, _ := slots.ParseWindow("12:00-21:00")
	bump := func(m, at, width float64) float64 { return math.Exp(-math.Pow((m-at)/width, 2)) }
	sunday := func(m float64) float64 { // return traffic mid-afternoon, a quiet road at dinner time
		return 51 + 37*bump(m, 16*60+20, 80) - 4*bump(m, 19*60+40, 50) + (21*60-m)/180
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	next := today.AddDate(0, 0, 2)
	for next.Weekday() != time.Sunday {
		next = next.AddDate(0, 0, 1)
	}
	last := today.AddDate(0, 0, -1)
	for last.Weekday() != time.Sunday {
		last = last.AddDate(0, 0, -1)
	}
	forecast := func(id int64, at time.Time, bias float64) error {
		asked := map[slots.Clock]bool{}
		ask := func(c slots.Clock) error {
			if asked[c] {
				return nil
			}
			asked[c] = true
			m := sunday(float64(c))*bias + rng.NormFloat64()*0.4
			return st.InsertTripSample(ctx, store.TripSample{TripID: id, CheckAt: at, Kind: "predicted", Provider: "tomtom",
				Slot: c, DurationS: int(m * 60), DistanceM: 50240})
		}
		for c := win.From; c <= win.To; c += 30 {
			if err := ask(c); err != nil {
				return err
			}
		}
		for _, c := range []slots.Clock{19*60 + 20, 19*60 + 40, 19*60 + 50, 20*60 + 10} {
			if err := ask(c); err != nil {
				return err
			}
		}
		return nil
	}
	at := func(d time.Time, days int, h, m int) time.Time {
		return time.Date(d.Year(), d.Month(), d.Day()+days, h, m, 0, 0, loc)
	}
	plan := func(day time.Time, created time.Time, checks []time.Time, biases []float64, live bool) error {
		id, err := st.CreateTrip(ctx, store.Trip{UserID: uid, CommuteID: c.ID, Name: c.Name, Origin: c.Origin,
			OriginLabel: c.OriginLabel, Destination: c.Destination, DestinationLabel: c.DestinationLabel,
			Day: day.Format("2006-01-02"), Window: win, Created: created})
		if err != nil {
			return err
		}
		for i, ch := range checks {
			if err := forecast(id, ch, biases[i]); err != nil {
				return err
			}
		}
		if live {
			for c := win.From; c <= win.To; c += 30 {
				m := sunday(float64(c))*1.06 + rng.NormFloat64()*2
				if err := st.InsertTripSample(ctx, store.TripSample{TripID: id, CheckAt: c.On(day, loc), Kind: "observed",
					Provider: "tomtom", Slot: c, DurationS: int(m * 60), DistanceM: 50240}); err != nil {
					return err
				}
			}
		}
		return st.SetTripCheck(ctx, id, checks[len(checks)-1], "")
	}
	created := at(next, -10, 21, 30)
	if err := plan(next, created, []time.Time{created, at(next, -7, 3, 0)}, []float64{1.05, 1}, false); err != nil {
		return err
	}
	created = at(last, -6, 20, 10)
	return plan(last, created, []time.Time{created, at(last, -1, 3, 0), at(last, 0, 3, 0)}, []float64{1.04, 1.01, 1}, true)
}

// rush is the extra drive time in minutes at a departure: a peak around the rush hour,
// heavier midweek.
func rush(peak, at float64, d time.Weekday) float64 {
	height := map[time.Weekday]float64{time.Monday: 11, time.Tuesday: 15, time.Wednesday: 14, time.Thursday: 15, time.Friday: 7}[d]
	x := (at - peak) / 28
	return height * math.Exp(-x*x/2)
}

func pt(p geo.Point) string { return fmt.Sprintf("%.5f,%.5f", p.Lat, p.Lon) }

// along returns the points of line between km a and km b.
func along(line []geo.Point, a, b float64) []geo.Point {
	var out []geo.Point
	d := 0.0
	for i, p := range line {
		if i > 0 {
			d += geo.Length(line[i-1:i+1]) / 1000
		}
		if d >= a && d <= b {
			out = append(out, p)
		}
	}
	return out
}

// queue is the stretch before km end, length km long.
func queue(line []geo.Point, end, length float64) []geo.Point {
	return along(line, math.Max(0, end-length), end)
}

type work struct {
	store.Roadwork
	on     string // work | home | "" (nearby)
	length float64
}

// roadworks makes five roadworks: two in place on the routes, one ending soon, planned night
// closures, and one on a crossing road.
func roadworks(out, back []geo.Point, now time.Time, loc *time.Location) []work {
	day := func(d int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, d)
	}
	date := func(t time.Time) string { return t.Format("02.01.06") }
	mk := func(id, title, sub string, line []geo.Point, desc []string, future bool, lanes []string, on string) work {
		coords := make([][2]float64, len(line))
		for i, p := range line {
			coords[i] = [2]float64{p.Lon, p.Lat}
		}
		raw, _ := json.Marshal(map[string]any{
			"title": title, "subtitle": sub, "future": future, "isBlocked": "false",
			"description": desc, "impact": map[string]any{"symbols": lanes},
			"geometry": map[string]any{"type": "LineString", "coordinates": coords},
		})
		mid := line[len(line)/2]
		return work{Roadwork: store.Roadwork{Identifier: "demo-" + id, Road: "A7", Title: title, Subtitle: sub,
			Description: strings.Join(desc, "\n"), Lat: mid.Lat, Lon: mid.Lon, FirstSeen: now.AddDate(0, 0, -40), LastSeen: now, Raw: raw},
			on: on, length: geo.Length(line)}
	}
	narrow := []string{"ARROW_DOWN", "ARROW_DOWN", "SEPARATE", "ARROW_UP", "ARROW_UP"}
	south, north := "Northtown -> Southtown", "Southtown -> Northtown"
	shifted := func(line []geo.Point) []geo.Point {
		o := make([]geo.Point, len(line))
		for i, p := range line {
			o[i] = geo.Point{Lat: p.Lat + .0025, Lon: p.Lon + .004}
		}
		return o
	}
	w := []work{
		mk("bridge", "A7 | Hillcrest - Southtown-Nord", south, along(out, 31.5, 34.2), []string{
			"Beginn: " + date(day(-60)) + " um 06:00 Uhr", "Ende: " + date(day(120)) + " um 18:00 Uhr",
			"Brückensanierung, Fahrstreifen verengt", "Länge: 2.7 km", "Max. 80 km/h", "Durchfahrtsbreite: 3.25 m",
			"Ende der Gesamtmaßnahme: " + date(day(300))}, false, narrow, "work"),
		mk("joints", "A7 | Southtown-Nord - Hillcrest", north, along(back, 13.5, 15.1), []string{
			"Beginn: " + date(day(-25)) + " um 09:00 Uhr", "Ende: " + date(day(45)) + " um 16:00 Uhr",
			"Fahrbahnübergänge werden erneuert", "Länge: 1.6 km", "Max. 60 km/h", "Durchfahrtsbreite: 3.00 m"}, false,
			[]string{"ARROW_UP", "CLOSED", "SEPARATE", "ARROW_DOWN", "ARROW_DOWN"}, "home"),
		mk("barrier", "A7 | Northtown-Süd - Elmbrook", south, along(out, 8, 8.9), []string{
			"Beginn: " + date(day(-12)) + " um 20:00 Uhr", "Ende: " + date(day(4)) + " um 05:00 Uhr",
			"Schutzplanke wird instand gesetzt", "Länge: 0.9 km", "Max. 100 km/h"}, false, narrow, "work"),
		mk("nights", "A7 | Elmbrook - Hillcrest", south, along(out, 40, 42.5), []string{
			"Die Baustelle ist zu folgenden Zeiträumen gültig:",
			date(day(5)) + " von 20:00 bis 23:59 Uhr", date(day(6)) + " von 20:00 bis 23:59 Uhr", date(day(7)) + " von 06:00 bis 09:00 Uhr",
			"Deckenerneuerung in Nachtarbeit", "Länge: 2.5 km"}, true, []string{"ARROW_DOWN", "CLOSED", "SEPARATE", "ARROW_UP", "ARROW_UP"}, "work"),
		mk("ramp", "A7 | Anschlussstelle Elmbrook", "Auffahrt Elmbrook", shifted(along(out, 22, 22.6)), []string{
			"Beginn: " + date(day(-3)) + " um 07:00 Uhr", "Ende: " + date(day(10)) + " um 17:00 Uhr",
			"Auffahrt gesperrt"}, false, nil, ""),
	}
	return w
}
