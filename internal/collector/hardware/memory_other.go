//go:build !windows

// Non-Windows stubs for the memory glue (freeze §3.2). The hardware collector
// is Windows-native; these keep the package compiling elsewhere — every method
// reports ErrNotSupported and SysProviderImpl maps that to null fields
// (freeze §D6/§D7: memory failure sets status.mem_ok=false, CPU keeps
// working).
package hardware

// memInfoPlatform is unsupported outside Windows.
func memInfoPlatform() (total, available int64, err error) {
	return 0, 0, ErrNotSupported
}

// swapInfoPlatform is unsupported outside Windows.
func swapInfoPlatform() (total, used int64, err error) {
	return 0, 0, ErrNotSupported
}
