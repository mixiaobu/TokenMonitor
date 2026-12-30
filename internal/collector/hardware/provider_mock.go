// MockProvider: an injectable, deterministic GPUProvider for tests (freeze
// §3.1, ownership: Agent A). It never touches NVML — every response comes
// from a MockBehavior value the test constructs, so all 35 abnormal scenarios
// (Agent F) are reproducible: Init denial, per-index Sample errors, missing
// sensors (nil fields), device disappear/reappear, TCC/WDDM driver modes.
//
// All methods are goroutine-safe; behavior can be swapped mid-test via
// SetBehavior/SetDevice (device-disappear/reappear scenarios).
package hardware

import "sync"

// MockDevice describes one synthetic GPU's responses inside a MockBehavior.
// The Devices slice in MockBehavior is indexed by GPU index; an index beyond
// the slice (or Present=false) behaves like a vanished device.
type MockDevice struct {
	// Info is returned by StaticInfo when InfoErr is nil. Index is forced to
	// the queried index on return.
	Info DeviceInfo
	// InfoErr, when non-nil, is returned verbatim by StaticInfo.
	InfoErr error
	// Sample is returned by Sample when SampleErr is nil. Leave fields nil
	// to simulate absent sensors (freeze §D6: nil, never 0).
	Sample GPUSample
	// SampleErr, when non-nil, is returned verbatim by Sample (fault-
	// isolation tests: only this index fails).
	SampleErr error
	// Present: nil or true → device present; false → StaticInfo and Sample
	// return ErrUnknownDevice for this index even though DeviceCount still
	// includes it (device-disappear scenario).
	Present *bool
}

// present reports whether the device slot is usable.
func (d MockDevice) present() bool { return d.Present == nil || *d.Present }

// MockBehavior fully describes a MockProvider's responses. The zero value is
// an empty, fully-successful system (DeviceCount 0). Set fields to inject
// failures; everything is read under the provider's lock, so tests may mutate
// the behavior (via SetBehavior/SetDevice) between calls.
type MockBehavior struct {
	// InitErr, when non-nil, is returned verbatim by Init (e.g.
	// hardware.ErrNoPermission) and leaves the provider uninitialized.
	InitErr error
	// ShutdownErr, when non-nil, is returned verbatim by Shutdown.
	ShutdownErr error
	// DeviceCount is the number of GPUs reported by DeviceCount (when
	// CountErr is nil).
	DeviceCount int
	// CountErr, when non-nil, is returned verbatim by DeviceCount.
	CountErr error
	// Devices holds per-index responses. An index >= len(Devices), or one
	// with Present=false, yields ErrUnknownDevice from StaticInfo/Sample.
	Devices []MockDevice
}

// MockCallStats records how often each provider method was called, for
// test assertions (e.g. Init called exactly once across a reinit cycle).
type MockCallStats struct {
	Init        int
	Shutdown    int
	DeviceCount int
	StaticInfo  map[int]int // calls per device index
	SampleByIdx map[int]int // calls per device index
}

// MockProvider is a GPUProvider whose every response is injected. Construct
// with NewMockProvider; drive scenarios by swapping behavior.
type MockProvider struct {
	mu       sync.Mutex
	behavior MockBehavior
	ready    bool

	initCalls       int
	shutdownCalls   int
	deviceCountCall int
	staticCalls     map[int]int
	sampleCalls     map[int]int
}

var _ GPUProvider = (*MockProvider)(nil) // compile-time interface conformance

// NewMockProvider returns a MockProvider driven by b (copied at construction).
// Use SetBehavior/SetDevice to mutate the scenario mid-test.
func NewMockProvider(b MockBehavior) *MockProvider {
	return &MockProvider{
		behavior:    b,
		staticCalls: map[int]int{},
		sampleCalls: map[int]int{},
	}
}

// SetBehavior replaces the whole scenario (goroutine-safe).
func (m *MockProvider) SetBehavior(b MockBehavior) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.behavior = b
}

// SetDevice replaces one device slot (goroutine-safe). Growing the Devices
// slice as needed; idx < 0 is ignored. Used for disappear/reappear scenarios:
// SetDevice(idx, MockDevice{Present: boolPtr(false)}) then back.
func (m *MockProvider) SetDevice(idx int, d MockDevice) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if idx < 0 {
		return
	}
	for len(m.behavior.Devices) <= idx {
		m.behavior.Devices = append(m.behavior.Devices, MockDevice{})
	}
	m.behavior.Devices[idx] = d
	if idx < m.behavior.DeviceCount {
		m.behavior.DeviceCount = idx + 1
	}
}

// Calls returns a snapshot of per-method call counts (goroutine-safe).
func (m *MockProvider) Calls() MockCallStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := MockCallStats{
		Init:        m.initCalls,
		Shutdown:    m.shutdownCalls,
		DeviceCount: m.deviceCountCall,
		StaticInfo:  map[int]int{},
		SampleByIdx: map[int]int{},
	}
	for k, v := range m.staticCalls {
		st.StaticInfo[k] = v
	}
	for k, v := range m.sampleCalls {
		st.SampleByIdx[k] = v
	}
	return st
}

// Init marks the provider ready (or returns the injected InitErr). Double
// Init without Shutdown is a success no-op, mirroring the real provider.
func (m *MockProvider) Init() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.initCalls++
	if m.ready {
		return nil
	}
	if m.behavior.InitErr != nil {
		return m.behavior.InitErr
	}
	m.ready = true
	return nil
}

// Shutdown marks the provider uninitialized again and returns the injected
// ShutdownErr (if any). Idempotent, mirroring the real provider.
func (m *MockProvider) Shutdown() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.shutdownCalls++
	m.ready = false
	return m.behavior.ShutdownErr
}

// DeviceCount returns the injected count (or CountErr).
func (m *MockProvider) DeviceCount() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.deviceCountCall++
	if !m.ready {
		return 0, ErrUninitialized
	}
	if m.behavior.CountErr != nil {
		return 0, m.behavior.CountErr
	}
	return m.behavior.DeviceCount, nil
}

// StaticInfo returns the injected per-device identity (or its InfoErr).
// Out-of-range or Present=false indices yield ErrUnknownDevice.
func (m *MockProvider) StaticInfo(idx int) (DeviceInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staticCalls[idx]++
	if !m.ready {
		return DeviceInfo{}, ErrUninitialized
	}
	if idx < 0 || idx >= len(m.behavior.Devices) {
		return DeviceInfo{}, ErrUnknownDevice
	}
	d := m.behavior.Devices[idx]
	if !d.present() {
		return DeviceInfo{}, ErrUnknownDevice
	}
	if d.InfoErr != nil {
		return DeviceInfo{}, d.InfoErr
	}
	info := d.Info
	info.Index = idx // identity field always matches the query
	return info, nil
}

// Sample returns the injected per-device sample (or its SampleErr). Errors
// are isolated to the queried index (freeze §D7).
func (m *MockProvider) Sample(idx int) (GPUSample, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sampleCalls[idx]++
	if !m.ready {
		return GPUSample{}, ErrUninitialized
	}
	if idx < 0 || idx >= len(m.behavior.Devices) {
		return GPUSample{}, ErrUnknownDevice
	}
	d := m.behavior.Devices[idx]
	if !d.present() {
		return GPUSample{}, ErrUnknownDevice
	}
	if d.SampleErr != nil {
		return GPUSample{}, d.SampleErr
	}
	return d.Sample, nil
}

// BoolPtr is a test helper: returns a *bool for building MockDevice.Present
// (and optional GPUSample/DeviceInfo fields) without local variable noise.
func BoolPtr(v bool) *bool { return &v }
