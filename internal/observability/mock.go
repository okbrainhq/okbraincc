package observability

import (
	"context"
	"math"
	"time"
)

// In-memory only. Shift a repeatable synthetic hour with the clock so that
// changing ranges, missing rates, traffic spikes and log filters are testable.
func demo(context.Context, string) (*snapshot, error) {
	end := time.Now().UTC().Truncate(10 * time.Second)
	start := end.Add(-3590 * time.Second)
	s := snapshot{Version: 1, Interval: 10, State: "running", Started: start, Generated: end}
	num := func(n float64) *float64 { return &n }
	for i := 0; i < 360; i++ {
		at := start.Add(time.Duration(i) * 10 * time.Second)
		n := float64(at.Unix() / 10)
		busy := math.Pow((1+math.Sin(n/5))/2, 4) * (0.65 + 0.35*math.Sin(n/17))
		load := 0.34 + busy*1.8
		host := metrics{"cpu_count": num(4), "load1": num(load), "mem_used_bytes": num(math.Round(3.3e9 + load*4e8)), "mem_total_bytes": num(8e9), "disk_total_bytes": num(5e10), "disk_free_bytes": num(2e10)}
		app := metrics{"rss_bytes": num(math.Round(1e8 + load*6e7)), "heap_bytes": num(math.Round(4e7 + load*4e7)), "goroutines": num(math.Round(30 + load*10)), "gc_total": num(float64(i * 2)), "requests_total": num(float64(i * 8)), "errors_total": num(float64(i / 40)), "in_flight": num(math.Floor(load * 2))}
		if i > 0 {
			host["cpu_pct"], host["rx_bps"], host["tx_bps"] = num(load*29), num(load*4e5), num(load*load*3e5)
			app["cpu_pct"], app["rx_bps"], app["tx_bps"] = num(5+busy*145), num(load*8e4), num(load*load*2e5)
		}
		jobs := metrics{"running": num(math.Floor(load * 3)), "queued": num(math.Floor(busy * 3)), "scheduled": num(5), "active_runs": num(math.Floor(load)), "pending_wakes": num(1)}
		s.Samples = append(s.Samples, sample{at, host, app, jobs})
		if i%10 == 0 || i == 359 {
			status := 200
			e := event{At: at, Level: "info", Code: "http_request", Method: "POST", Route: "chat", Status: &status, Duration: num(math.Round(load * 200))}
			switch i % 40 {
			case 0:
				e = event{At: at, Level: "info", Code: "job_started", Job: "memory"}
			case 10:
				e.Level, status = "error", 500
			case 20:
				e.Level, e.Route, status = "warn", "auth", 401
			}
			s.Events = append(s.Events, e)
		}
	}
	return &s, nil
}
