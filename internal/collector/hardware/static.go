// static.go — static identity cache for the HardwareCollector (freeze §3.3:
// cache DeviceInfo[] / CPUStatic at enumeration; refresh on Reinit).
//
// GPU identity (name/UUID/PCI/driver) only changes on driver reload or hardware
// change, so the collector re-enumerates only when the device COUNT changes and
// on explicit Reinit (§D11) — per-tick StaticInfo calls are pure waste. CPU
// identity is cached at first successful read.
package hardware

import "sync"

// staticCache holds the immutable-ish identity data sampled from the providers.
type staticCache struct {
	mu    sync.Mutex
	gpus  []DeviceInfo // parallel to the CURRENT enumeration order (index = position)
	cpu   CPUStatic    // zero until the first successful CPUInfo
	cpuOK bool         // true once CPUInfo succeeded at least once
}

func newStaticCache() *staticCache { return &staticCache{} }

// setGPU replaces the whole GPU identity table (atomic swap — readers never
// observe a torn list).
func (c *staticCache) setGPU(g []DeviceInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gpus = g
}

// gpu returns the identity at idx and whether it is known.
func (c *staticCache) gpu(idx int) (DeviceInfo, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if idx < 0 || idx >= len(c.gpus) {
		return DeviceInfo{}, false
	}
	return c.gpus[idx], true
}

// gpuLen returns the number of cached identities.
func (c *staticCache) gpuLen() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.gpus)
}

// setCPU caches a successful CPUInfo read.
func (c *staticCache) setCPU(s CPUStatic) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cpu = s
	c.cpuOK = true
}

// cpu returns the cached CPU identity (zero value + false when never read).
func (c *staticCache) cpuInfo() (CPUStatic, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cpu, c.cpuOK
}
