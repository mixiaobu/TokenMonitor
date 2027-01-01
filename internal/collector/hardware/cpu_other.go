//go:build !windows

// Non-Windows stubs for the CPU glue (freeze §3.2). The hardware collector is
// Windows-native; these keep the package compiling and the collector alive on
// other platforms — every method reports ErrNotSupported and SysProviderImpl
// maps that to null fields (freeze §D6/§D7: CPU failure sets status.cpu_ok=
// false, memory keeps working).
package hardware

// cpuStaticPlatform is unsupported outside Windows.
func cpuStaticPlatform() (name string, sockets, cores, threads int, err error) {
	return "", 0, 0, 0, ErrNotSupported
}

// cpuTimesTotalPlatform is unsupported outside Windows.
func cpuTimesTotalPlatform() (busy, total float64, err error) {
	return 0, 0, ErrNotSupported
}
