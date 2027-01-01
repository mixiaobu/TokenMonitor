// v105-aggregate-probe - one-off probe (Agent F, v1.0.5 stage 2): measure
// storage.Aggregate (SQL-side SUM) and TrendBuckets (rowsBetween + Go bucketing)
// on the seeded 100k DB, to attribute perf-harness alloc numbers to code.
// Usage: go run ./tests/v105-aggregate-probe [dbPath]
package main

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"time"

	"tokenmonitor/internal/storage"
)

func dayBoundsMS(dateStr string) (int64, int64) {
	loc := time.Local
	d, err := time.ParseInLocation("2006-01-02", dateStr, loc)
	if err != nil {
		panic(err)
	}
	return d.UnixMilli(), d.AddDate(0, 0, 1).UnixMilli()
}

func main() {
	dbPath := `tmp\v105-perf100k\monitor.db`
	if len(os.Args) > 1 {
		dbPath = os.Args[1]
	}
	db, err := storage.Open(dbPath)
	if err != nil {
		panic(err)
	}
	defer db.Close()

	now := time.Now()
	tFrom, tTo := storage.TodayBounds(now)
	d30From := now.AddDate(0, 0, -29).Format("2006-01-02")
	d30FromMS, d30ToMS := dayBoundsMS(d30From)

	probe := func(name string, fn func()) {
		for i := 0; i < 3; i++ {
			fn()
		}
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		durs := make([]time.Duration, 20)
		for i := 0; i < 20; i++ {
			t0 := time.Now()
			fn()
			durs[i] = time.Since(t0)
		}
		runtime.ReadMemStats(&m1)
		sort.Slice(durs, func(a, b int) bool { return durs[a] < durs[b] })
		fmt.Printf("%-18s p50=%7.1fms allocKB/op=%10.1f\n", name,
			float64(durs[10].Microseconds())/1000.0,
			float64(m1.TotalAlloc-m0.TotalAlloc)/20/1024)
	}

	probe("Aggregate(today)", func() { _, _ = db.Aggregate(tFrom, tTo) })
	probe("TrendBuckets(30d)", func() { _, _ = db.TrendBuckets(d30FromMS, d30ToMS, "day") })
}
