package report

import (
	"strings"
	"testing"
)

func TestLineChartBridgesNewSlots(t *testing.T) {
	// The step went from 10 to 5 minutes: history exists only on the 10-minute times.
	xs := []string{"05:00", "05:05", "05:10", "05:15", "05:20", "05:25", "05:30", "05:35", "05:40", "05:45", "05:50", "05:55", "06:00", "06:30"}
	s := Series{Class: "c1", Values: map[string]float64{"05:00": 50, "05:10": 52, "05:20": 55, "05:30": 54, "06:30": 60}}
	out := string(LineChart(Size{W: 600, H: 300}, "t", xs, []Series{s}))
	path := out[strings.Index(out, `class="line c1" d="`):]
	path = path[:strings.Index(path, `" style`)]
	if strings.Count(path, "M") != 2 { // 05:00-05:30 joined; 06:30 is too far and starts a new run
		t.Fatalf("path %s", path)
	}
	if strings.Count(out, `class="lone`) != 1 {
		t.Fatal("06:30 should be a lone dot")
	}
	for _, want := range []string{">05:00<", ">05:30<", ">06:00<", ">06:30<"} {
		if !strings.Contains(out, want) {
			t.Fatalf("tick %s missing", want)
		}
	}
	if strings.Contains(out, `text-anchor="middle">05:25<`) {
		t.Fatal("odd tick 05:25")
	}
}
