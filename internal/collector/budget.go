package collector

import (
	"time"

	"github.com/samumatic/commute-start-optimizer/internal/config"
	"github.com/samumatic/commute-start-optimizer/internal/slots"
	"github.com/samumatic/commute-start-optimizer/internal/store"
)

// Calls is how many route requests one commute makes per provider on one weekday:
// a live sample at every slot plus the day's predicted curve (slots after the predict time).
func Calls(cfg *config.Config, cm store.Commute, wd time.Weekday) int {
	if !cm.Enabled || !cm.Ready() || !slots.HasDay(cm.Weekdays, wd) {
		return 0
	}
	n := 0
	for _, s := range cm.On(wd).Window.Clocks(cfg.Step) {
		n++
		if s > cfg.PredictAt {
			n++
		}
	}
	return n
}

// Budget is the projected daily request use of one provider across all commutes.
type Budget struct {
	Provider string
	Cap      int
	PerDay   [7]int // by time.Weekday
	Peak     int    // busiest weekday
	PeakDay  time.Weekday
}

// Over reports whether the busiest day needs more requests than the cap allows.
func (b Budget) Over() bool { return b.Peak > b.Cap }

// Budgets projects request use for each provider that has an API key. Caps are global:
// every commute draws from the same daily allowance.
func Budgets(cfg *config.Config, commutes []store.Commute) []Budget {
	var out []Budget
	for _, p := range Providers(cfg) {
		b := Budget{Provider: p.Name(), Cap: Cap(cfg, p.Name())}
		for _, cm := range commutes {
			if cm.Provider != "" && cm.Provider != p.Name() {
				continue
			}
			for wd := time.Sunday; wd <= time.Saturday; wd++ {
				b.PerDay[wd] += Calls(cfg, cm, wd)
			}
		}
		for wd := time.Sunday; wd <= time.Saturday; wd++ {
			if b.PerDay[wd] > b.Peak {
				b.Peak, b.PeakDay = b.PerDay[wd], wd
			}
		}
		out = append(out, b)
	}
	return out
}
