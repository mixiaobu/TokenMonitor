// Command v106d-nvml-timing is Agent D's staged NVML timing probe (contract
// v1.0.6 §4: locate the >10min first-sample root cause by measurement).
//
// Modes:
//
//	-mode solo        single-process staged timing, one pass, human-readable
//	-mode solo-json   same, machine-readable JSON on stdout (child for -mode multi)
//	-mode multi       launch N solo-json children CONCURRENTLY, report the
//	                 per-process phase matrix (multi-instance contention)
//	-mode apprepro    launch K real TokenMonitor.exe instances concurrently
//	                 (isolated appdata + ports), poll /api/v1/system until
//	                 gpus>0, report per-instance first-GPU latency
//
// Staged phases (solo):
//
//	find      FindDLL (file search incl. DriverStore glob)
//	map       first syscall into nvml.dll → LazyDLL.Load (LoadLibrary) + proc Find
//	init      nvmlInit_v2
//	enumerate nvmlDeviceGetCount_v2 + GetHandleByIndex per device
//	static    per device: name/uuid/pci/driver-model + global driver version
//	dyn:<op>  per GPU per attribute, timed individually (5 iterations):
//	          utilization / memory / temperature / clock_core / clock_mem /
//	          fan / power / perfstate
//	fullsample provider-equivalent full Sample() sequence per GPU
//	lockwait  lifecycle-mutex contention: 8 concurrent queries vs solo latency
//	cycles    repeat Acquire(Init)/Release(Shutdown) 3× — re-init cost
//
// Usage:
//
//	go run ./tests/v106d-nvml-timing -mode solo
//	go run ./tests/v106d-nvml-timing -mode multi -procs 4
//	go run ./tests/v106d-nvml-timing -mode apprepro -exe tmp\v106d\TokenMonitor.exe -count 4
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"tokenmonitor/internal/collector/hardware/nvml"
)

func main() {
	mode := flag.String("mode", "solo", "solo|solo-json|multi|apprepro")
	procs := flag.Int("procs", 4, "multi: concurrent child processes")
	appExe := flag.String("exe", "", "apprepro: path to TokenMonitor.exe")
	appCount := flag.Int("count", 4, "apprepro: concurrent instances")
	appBasePort := flag.Int("port", 9210, "apprepro: first instance port")
	appWait := flag.Duration("wait", 15*time.Minute, "apprepro: max wait for first GPU sample")
	flag.Parse()

	switch *mode {
	case "solo":
		runSolo(false)
	case "solo-json":
		runSolo(true)
	case "multi":
		runMulti(*procs)
	case "apprepro":
		runAppRepro(*appExe, *appCount, *appBasePort, *appWait)
	default:
		fmt.Fprintln(os.Stderr, "unknown mode:", *mode)
		os.Exit(2)
	}
}

// ---------------------------------------------------------------------------
// solo: staged timing in one process
// ---------------------------------------------------------------------------

type phaseRec struct {
	Phase string  `json:"phase"`
	MS    float64 `json:"ms"`
	Note  string  `json:"note,omitempty"`
}

func runSolo(jsonOut bool) {
	var recs []phaseRec
	note := func(phase string, d time.Duration, extra string) {
		recs = append(recs, phaseRec{Phase: phase, MS: float64(d.Microseconds()) / 1000.0, Note: extra})
	}

	// 1. FindDLL — pure file search (System32 → NVSMI → DriverStore glob).
	t0 := time.Now()
	dllPath, err := nvml.FindDLL()
	note("find", time.Since(t0), fmt.Sprintf("path=%s err=%v", dllPath, err))
	if err != nil {
		finish(jsonOut, recs)
		return
	}

	// 2. DLL map: New() binds LazyProcs WITHOUT mapping; the first call maps.
	//    Use DeviceCount as the trigger: it LoadLibrary's nvml.dll (the phase
	//    under measurement) and resolves nvmlDeviceGetCount_v2; before
	//    nvmlInit it returns UNINITIALIZED — the timing is still valid.
	lib, err := nvml.New()
	if err != nil {
		note("map", 0, "New failed: "+err.Error())
		finish(jsonOut, recs)
		return
	}
	t0 = time.Now()
	_, _ = lib.DeviceCount() // triggers LazyDLL.Load + proc Find
	note("map", time.Since(t0), "LoadLibrary+GetProcAddress")

	// 3. nvmlInit_v2.
	t0 = time.Now()
	err = lib.Init()
	note("init", time.Since(t0), fmt.Sprintf("err=%v", err))
	if err != nil {
		finish(jsonOut, recs)
		return
	}
	defer func() { _ = lib.Shutdown() }()

	// 4. Enumeration.
	t0 = time.Now()
	count, err := lib.DeviceCount()
	note("enumerate", time.Since(t0), fmt.Sprintf("count=%d err=%v", count, err))
	if err != nil || count <= 0 {
		finish(jsonOut, recs)
		return
	}
	handles := make([]nvml.DeviceHandle, 0, count)
	t0 = time.Now()
	for i := 0; i < count; i++ {
		h, err := lib.GetHandleByIndex(i)
		if err != nil {
			note("enumerate:handle", time.Since(t0), fmt.Sprintf("idx=%d err=%v", i, err))
			break
		}
		handles = append(handles, h)
	}
	note("enumerate:handle", time.Since(t0), fmt.Sprintf("handles=%d", len(handles)))

	// 5. Static identity (first-read cost; provider caches afterwards).
	t0 = time.Now()
	for _, h := range handles {
		_, _ = lib.GetName(h)
		_, _ = lib.GetUUID(h)
		_, _ = lib.GetPciInfo(h)
		_, _, _ = lib.GetDriverModel(h)
	}
	dv, _ := lib.DriverVersion()
	note("static", time.Since(t0), "name+uuid+pci+drivermodel ×"+fmt.Sprint(len(handles))+", driverversion="+dv)

	// 6. Per-attribute dynamic reads, individually timed, 5 iterations each.
	type attr struct {
		name string
		fn   func(h nvml.DeviceHandle) error
	}
	for gi, h := range handles {
		attrs := []attr{
			{"utilization", func(h nvml.DeviceHandle) error { _, e := lib.GetUtilization(h); return e }},
			{"memory", func(h nvml.DeviceHandle) error { _, e := lib.GetMemoryInfo(h); return e }},
			{"temperature", func(h nvml.DeviceHandle) error { _, e := lib.GetTemperature(h, nvml.TemperatureGPU); return e }},
			{"clock_core", func(h nvml.DeviceHandle) error { _, e := lib.GetClockInfo(h, nvml.ClockTypeCore); return e }},
			{"clock_mem", func(h nvml.DeviceHandle) error { _, e := lib.GetClockInfo(h, nvml.ClockTypeMem); return e }},
			{"fan", func(h nvml.DeviceHandle) error { _, e := lib.GetFanSpeed(h); return e }},
			{"power", func(h nvml.DeviceHandle) error { _, e := lib.GetPowerUsage(h); return e }},
			{"perfstate", func(h nvml.DeviceHandle) error { _, e := lib.GetPerformanceState(h); return e }},
		}
		for _, a := range attrs {
			var samples []float64
			t0 := time.Now()
			_ = a.fn(h)
			first := time.Since(t0) // cold read (first ever for this attribute)
			for i := 0; i < 4; i++ {
				t1 := time.Now()
				_ = a.fn(h)
				samples = append(samples, float64(time.Since(t1).Microseconds())/1000.0)
			}
			sort.Float64s(samples)
			note(fmt.Sprintf("dyn:gpu%d:%s", gi, a.name), first,
				fmt.Sprintf("warm_med=%.3fms warm_max=%.3fms", samples[len(samples)/2], samples[len(samples)-1]))
		}
	}

	// 7. Full provider-equivalent sample (the exact Tick sequence per GPU).
	for gi, h := range handles {
		t0 := time.Now()
		fullSample(lib, h)
		note(fmt.Sprintf("fullsample:gpu%d", gi), time.Since(t0), "")
	}

	// 8. Lifecycle-manager path: package-level Acquire + lock-wait measurement.
	t0 = time.Now()
	lib2, err := nvml.Acquire() // refs 0→1 (second Init in-process: ALREADY_INITIALIZED tolerated)
	acqErr := err
	note("lifecycle:acquire", time.Since(t0), fmt.Sprintf("err=%v", acqErr))
	if acqErr == nil {
		// Solo latency baseline: 20 sequential utilization queries.
		var solo []float64
		tSolo := time.Now()
		for i := 0; i < 20; i++ {
			t1 := time.Now()
			_, _ = lib2.GetUtilization(handles[0])
			solo = append(solo, float64(time.Since(t1).Microseconds())/1000.0)
		}
		soloTotal := time.Since(tSolo)
		sort.Float64s(solo)
		// Contention: 8 goroutines hammering the SAME lifecycle mutex.
		t2 := time.Now()
		var wg sync.WaitGroup
		var concMu sync.Mutex
		var conc []float64
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					t3 := time.Now()
					_, _ = nvml.GetUtilization(handles[0])
					d := float64(time.Since(t3).Microseconds()) / 1000.0
					concMu.Lock()
					conc = append(conc, d)
					concMu.Unlock()
				}
			}()
		}
		wg.Wait()
		concTotal := time.Since(t2)
		sort.Float64s(conc)
		note("lockwait:solo20", soloTotal, fmt.Sprintf("20 sequential queries: med=%.3fms max=%.3fms", solo[len(solo)/2], solo[len(solo)-1]))
		note("lockwait:concurrent", concTotal,
			fmt.Sprintf("8x20 queries under one mutex: med=%.3fms p95=%.3fms max=%.3fms",
				conc[len(conc)/2], conc[int(float64(len(conc))*0.95)], conc[len(conc)-1]))
		_ = nvml.Release()
	}

	// 9. Re-init cycles: Acquire/Release 3× — measures repeated nvmlInit cost
	//    (the retryNVMLInitLocked path pays this on every failed→success edge).
	for c := 1; c <= 3; c++ {
		t0 = time.Now()
		_, err := nvml.Acquire()
		note(fmt.Sprintf("cycle%d:acquire", c), time.Since(t0), fmt.Sprintf("err=%v", err))
		t0 = time.Now()
		err = nvml.Release()
		note(fmt.Sprintf("cycle%d:release", c), time.Since(t0), fmt.Sprintf("err=%v", err))
	}

	finish(jsonOut, recs)
}

// fullSample mirrors nvmlProvider.Sample's exact call sequence.
func fullSample(lib *nvml.Library, h nvml.DeviceHandle) {
	_, _ = lib.GetUtilization(h)
	_, _ = lib.GetMemoryInfo(h)
	_, _ = lib.GetTemperature(h, nvml.TemperatureGPU)
	_, _ = lib.GetClockInfo(h, nvml.ClockTypeCore)
	_, _ = lib.GetClockInfo(h, nvml.ClockTypeMem)
	_, _ = lib.GetFanSpeed(h)
	_, _ = lib.GetPowerUsage(h)
	_, _ = lib.GetPerformanceState(h)
}

func finish(jsonOut bool, recs []phaseRec) {
	if jsonOut {
		b, _ := json.Marshal(recs)
		fmt.Println(string(b))
		return
	}
	fmt.Println("phase                 elapsed        note")
	for _, r := range recs {
		fmt.Printf("%-20s %10.3f ms   %s\n", r.Phase, r.MS, r.Note)
	}
}

// ---------------------------------------------------------------------------
// multi: concurrent child processes (multi-instance NVML contention)
// ---------------------------------------------------------------------------

func runMulti(procs int) {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("launching %d concurrent solo-json children...\n", procs)
	start := time.Now()
	var wg sync.WaitGroup
	results := make([][]phaseRec, procs)
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := exec.Command(self, "-mode", "solo-json")
			out, err := cmd.Output()
			if err != nil {
				fmt.Fprintf(os.Stderr, "child %d failed: %v\n", i, err)
				return
			}
			var recs []phaseRec
			if err := json.Unmarshal(out, &recs); err != nil {
				fmt.Fprintf(os.Stderr, "child %d: bad json: %v\n", i, err)
				return
			}
			results[i] = recs
		}(i)
	}
	wg.Wait()
	fmt.Printf("all children done in %.1fs\n\n", time.Since(start).Seconds())

	// Per-phase matrix: show the WORST child per phase (contention signal).
	byPhase := map[string][]float64{}
	var order []string
	for _, recs := range results {
		for _, r := range recs {
			if _, ok := byPhase[r.Phase]; !ok {
				order = append(order, r.Phase)
			}
			byPhase[r.Phase] = append(byPhase[r.Phase], r.MS)
		}
	}
	fmt.Printf("%-24s %12s %12s %12s\n", "phase", "min_ms", "med_ms", "max_ms")
	for _, p := range order {
		v := byPhase[p]
		sort.Float64s(v)
		fmt.Printf("%-24s %12.3f %12.3f %12.3f\n", p, v[0], v[len(v)/2], v[len(v)-1])
	}
}

// ---------------------------------------------------------------------------
// apprepro: concurrent REAL TokenMonitor instances, time-to-first-GPU
// ---------------------------------------------------------------------------

type appInstance struct {
	idx        int
	port       int
	healthMS   float64
	firstGpuMS float64 // -1 = never within wait
	nvmlAvail  bool
	gpuCount   int
	lastErr    string
	samples    int64

	// transitions records every state CHANGE (gpus count / nvml flag / error
	// text) with the elapsed seconds — the forensic timeline for the >10min
	// first-sample investigation (E R3: gpus=0 persisted 10+ min).
	transitions []string
	lastState   string // dedup key of the previous observation
}

func (in *appInstance) observe(elapsedS float64, gpus int, nvml bool, samples int64, lastErr string) {
	state := fmt.Sprintf("gpus=%d nvml=%v samples=%d err=%q", gpus, nvml, samples, lastErr)
	if state == in.lastState {
		return
	}
	in.lastState = state
	in.transitions = append(in.transitions, fmt.Sprintf("[%.1fs] %s", elapsedS, state))
}

func runAppRepro(exe string, count, basePort int, wait time.Duration) {
	if exe == "" {
		fmt.Fprintln(os.Stderr, "-exe required (path to TokenMonitor.exe)")
		os.Exit(2)
	}
	abs, err := filepath.Abs(exe)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	repo := filepath.Dir(filepath.Dir(abs)) // tests/v106d-nvml-timing → repo root
	tmpRoot := filepath.Join(repo, "tmp", "v106d-apprepro")
	_ = os.MkdirAll(tmpRoot, 0o755)

	insts := make([]*appInstance, count)
	procs := make([]*exec.Cmd, count)
	tLaunch := time.Now()
	for i := 0; i < count; i++ {
		appdata := filepath.Join(tmpRoot, fmt.Sprintf("inst%d", i))
		_ = os.MkdirAll(filepath.Join(appdata, "TokenMonitor"), 0o755)
		port := basePort + i
		cfg := fmt.Sprintf(`{
  "demo_mode": false,
  "engine": { "type": "basalt", "base_url": "http://127.0.0.1:9091" },
  "collection": { "engine_interval_ms": 1000, "hardware_interval_ms": 2000, "slots_interval_ms": 1000, "request_retention_days": 30, "history_retention_days": 366 },
  "network": { "lan_enabled": false, "port": %d, "bind_address": "127.0.0.1" },
  "appearance": { "theme": "light" },
  "desktop": { "close_to_tray": false, "start_minimized": true }
}`, port)
		_ = os.WriteFile(filepath.Join(appdata, "TokenMonitor", "config.json"), []byte(cfg), 0o644)

		cmd := exec.Command(abs)
		cmd.Dir = filepath.Dir(abs)
		cmd.Env = append(os.Environ(),
			"TM_INSTANCE=v106d-"+fmt.Sprint(i),
			"APPDATA="+appdata,
		)
		logF, _ := os.Create(filepath.Join(appdata, "stdout.log"))
		cmd.Stdout = logF
		cmd.Stderr = logF
		insts[i] = &appInstance{idx: i, port: port, firstGpuMS: -1}
		procs[i] = cmd
	}
	// Launch ALL concurrently — this is the reproduction condition.
	for i := 0; i < count; i++ {
		if err := procs[i].Start(); err != nil {
			fmt.Fprintf(os.Stderr, "instance %d start failed: %v\n", i, err)
			insts[i].firstGpuMS = -2
		}
	}

	deadline := time.Now().Add(wait)
	client := &http.Client{Timeout: 2 * time.Second}
	// observe polls one instance and records state transitions.
	observe := func(in *appInstance) bool {
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/system", in.port))
		if err != nil {
			return in.firstGpuMS < 0 // not up yet → still pending
		}
		var st struct {
			System struct {
				GPUs   []struct{} `json:"gpus"`
				Status struct {
					NVMLAvailable bool    `json:"nvml_available"`
					LastError     *string `json:"last_error"`
					Samples       int64   `json:"samples"`
				} `json:"status"`
			} `json:"system"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&st)
		resp.Body.Close()
		elapsedS := time.Since(tLaunch).Seconds()
		if in.healthMS == 0 {
			in.healthMS = float64(time.Since(tLaunch).Microseconds()) / 1000.0
			fmt.Printf("[inst %d] health at %.1fs\n", in.idx, in.healthMS/1000)
		}
		in.nvmlAvail = st.System.Status.NVMLAvailable
		in.gpuCount = len(st.System.GPUs)
		in.samples = st.System.Status.Samples
		if st.System.Status.LastError != nil {
			in.lastErr = *st.System.Status.LastError
		}
		in.observe(elapsedS, in.gpuCount, in.nvmlAvail, in.samples, in.lastErr)
		if in.firstGpuMS < 0 && in.gpuCount > 0 {
			in.firstGpuMS = float64(time.Since(tLaunch).Microseconds()) / 1000.0
			fmt.Printf("[inst %d] FIRST GPU at %.1fs (gpus=%d nvml=%v)\n",
				in.idx, in.firstGpuMS/1000, in.gpuCount, in.nvmlAvail)
		}
		return in.firstGpuMS < 0
	}
	for time.Now().Before(deadline) {
		pending := 0
		for _, in := range insts {
			if observe(in) {
				pending++
			}
		}
		if pending == 0 {
			break // all first-GPUs landed; enter the regression tail
		}
		time.Sleep(500 * time.Millisecond)
	}
	// Regression tail: keep watching for another 60s even after every
	// instance has its first GPU (E R3 saw gpus drop back to 0 minutes into
	// a run — the loss is not purely a startup-delay phenomenon).
	tailDeadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(tailDeadline) {
		for _, in := range insts {
			observe(in)
		}
		time.Sleep(1 * time.Second)
	}
	for _, in := range insts {
		if in.firstGpuMS < 0 {
			fmt.Printf("[inst %d] NO GPU sample within %.0fs (last: gpus=%d nvml=%v err=%q)\n",
				in.idx, wait.Seconds(), in.gpuCount, in.nvmlAvail, in.lastErr)
		}
	}
	for _, p := range procs {
		if p.Process != nil {
			_ = p.Process.Kill()
		}
	}
	fmt.Println()
	fmt.Printf("%-6s %12s %12s %12s %8s %8s %10s\n", "inst", "health_s", "firstgpu_s", "waited_s", "nvml", "gpus", "samples")
	for _, in := range insts {
		fg := in.firstGpuMS
		if fg < 0 {
			fg = float64(wait.Milliseconds())
		}
		fmt.Printf("%-6d %12.1f %12.1f %12.1f %8v %8d %10d  err=%s\n",
			in.idx, in.healthMS/1000, in.firstGpuMS/1000, fg/1000, in.nvmlAvail, in.gpuCount, in.samples,
			strings.Join([]string{in.lastErr}, ""))
		for _, t := range in.transitions {
			fmt.Printf("       %s\n", t)
		}
	}
}
