package report

import (
	"fmt"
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

func TestHeatmapCapsColumnsAndKeepsEmptyDays(t *testing.T) {
	// 5-minute sampling over four hours: 49 slots, Thursday only on the 10-minute times
	var xs []string
	thu, fri := map[string]float64{}, map[string]float64{}
	for m := 5 * 60; m <= 9*60; m += 5 {
		x := fmt.Sprintf("%02d:%02d", m/60, m%60)
		xs = append(xs, x)
		fri[x] = 60 + float64(m%60)/10
		if m%10 == 0 {
			thu[x] = 60
		}
	}
	h := newHeatmap([]Series{{Name: "Thursday", Values: thu}, {Name: "Friday", Values: fri}}, xs,
		[]string{"Monday", "Tuesday", "Wednesday", "Thursday", "Friday"})
	if len(h.Cols) > maxHeatCols || len(h.Cols) < maxHeatCols/2 {
		t.Fatalf("%d columns", len(h.Cols))
	}
	if len(h.Rows) != 5 || h.Rows[0].Name != "Mon" || h.Rows[0].Cells[0].Has || h.Rows[0].Cells[0].Title != "Monday: no drives yet" {
		t.Fatalf("rows %+v", h.Rows[0])
	}
	for _, c := range h.Rows[3].Cells { // merged columns leave no holes in Thursday's row
		if !c.Has {
			t.Fatalf("Thursday hole: %+v", c)
		}
	}
	if !strings.Contains(string(h.GridStyle()), "minmax(0, 1fr)") {
		t.Fatal("cells must be able to shrink")
	}
}

func TestLineChartAltTicks(t *testing.T) {
	xs := []string{"05:00", "05:30", "06:00", "06:30", "07:00"}
	out := string(LineChart(Size{W: 600, H: 300}, "t", xs, []Series{{Class: "c1", Values: map[string]float64{"05:00": 50, "07:00": 55}}}))
	if !strings.Contains(out, `class="tick tick--alt" x="52.0" y="286" text-anchor="middle">05:00<`) || !strings.Contains(out, `class="tick" x="`) {
		t.Fatal(out)
	}
}

func TestFmtMinKeepsUnit(t *testing.T) {
	if got := fmtMin(76.2); got != "76 min" {
		t.Fatalf("%q", got)
	}
	if got := fmtMin(125); got != "2:05 h" {
		t.Fatalf("%q", got)
	}
}
