//go:build windows

// Windows CPU glue for SysProviderImpl (freeze §3.2). Processor-group notes:
// the reference box has 96 logical threads > 64, so Windows splits them into
// two processor groups (max 64 logical CPUs per group; affinity masks are
// per-group). Every source used here is group-aware:
//
//   - cpu.Info()      → one InfoStat per physical package via
//     GetLogicalProcessorInformationEx(RelationProcessorPackage); the package
//     affinity mask enumerates every logical CPU across all groups, so
//     len(entries) = sockets and Σ InfoStat.Cores = total logical threads.
//     NOTE: gopsutil sets InfoStat.Cores to the LOGICAL count per package
//     (verified on the reference box: 48 per entry, not 24), so Cores here is
//     NOT summed for the physical-core count.
//   - cpu.Counts(true)  → GetActiveProcessorCount(ALL_PROCESSOR_GROUPS) = 96.
//   - cpu.Counts(false) → len(GetLogicalProcessorInformationEx(
//     RelationProcessorCore)) = 48 physical cores, all groups included.
//   - cpu.Times(false) → NtQuerySystemInformationEx per active group
//     (GetActiveProcessorGroupCount), summed over all 96 CPUs, so the
//     cumulative counters stay monotonic even when the calling thread migrates
//     between groups (gopsutil issue #887 / #2110).
package hardware

import (
	"errors"
	"fmt"

	"github.com/shirou/gopsutil/v4/cpu"
)

// cpuStaticPlatform reads the static CPU identity on Windows.
//
// Sockets = number of physical packages from cpu.Info() (GetLogicalProcessor-
// InformationEx, RelationProcessorPackage). Cores/Threads come from
// cpu.Counts(false/true), which are the group-aware authoritative sources
// (RelationProcessorCore entries; GetActiveProcessorCount(ALL_PROCESSOR_
// GROUPS)). Sanity check: the per-package logical sums from cpu.Info() must
// agree with cpu.Counts(true); if they disagree we prefer cpu.Counts and keep
// going (the discrepancy would indicate a topology change or a gopsutil
// regression, and the Counts path is the documented group-aware one).
func cpuStaticPlatform() (name string, sockets, cores, threads int, err error) {
	infos, err := cpu.Info()
	if err != nil {
		return "", 0, 0, 0, err
	}
	if len(infos) == 0 {
		return "", 0, 0, 0, errors.New("cpu.Info returned no entries")
	}
	for _, in := range infos {
		if in.ModelName != "" {
			name = in.ModelName
			break
		}
	}
	sockets = len(infos)

	sumLogical := 0
	for _, in := range infos {
		sumLogical += int(in.Cores) // gopsutil: logical CPUs per package on Windows
	}

	// Threads: prefer GetActiveProcessorCount(ALL_PROCESSOR_GROUPS) via
	// cpu.Counts(true); fall back to Σ per-package logical counts if that API
	// is unavailable.
	threads, terr := cpu.Counts(true)
	if terr != nil || threads <= 0 {
		threads = sumLogical
	}
	if threads <= 0 {
		return "", 0, 0, 0, fmt.Errorf("logical processor count: %w", terr)
	}

	// Cores (physical): GetLogicalProcessorInformationEx(RelationProcessorCore)
	// via cpu.Counts(false) — enumerates core relationships in every group.
	cores, cerr := cpu.Counts(false)
	if cerr != nil {
		return "", 0, 0, 0, fmt.Errorf("physical core count: %w", cerr)
	}
	if cores <= 0 {
		return "", 0, 0, 0, errors.New("physical core count is zero")
	}
	if cores > threads {
		cores = threads // impossible topology guard
	}
	return name, sockets, cores, threads, nil
}

// cpuTimesTotalPlatform returns cumulative (busy, total) CPU seconds aggregated
// over ALL processor groups. gopsutil cpu.Times(false) sums User/System/Idle
// across every active group (its System field already excludes idle), so:
//
//	busy  = User + System
//	total = User + System + Idle
//
// percent = Δbusy/Δtotal is therefore the whole-machine utilization and stays
// correct with 96 logical threads in two groups. The package-global
// cpu.Percent is deliberately not used (freeze §3.2: stateful delta lives in
// SysProviderImpl).
func cpuTimesTotalPlatform() (busy, total float64, err error) {
	stats, err := cpu.Times(false)
	if err != nil {
		return 0, 0, err
	}
	if len(stats) == 0 {
		return 0, 0, errors.New("cpu.Times(false) returned no entries")
	}
	s := stats[0]
	busy = s.User + s.System
	total = busy + s.Idle
	if total <= 0 {
		return 0, 0, errors.New("cpu.Times(false) reported non-positive totals")
	}
	return busy, total, nil
}
