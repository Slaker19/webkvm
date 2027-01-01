package libvirt

import (
	"context"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"webkvm/internal/events"
	"webkvm/internal/models"
	"webkvm/internal/safego"

	"libvirt.org/go/libvirt"
)

// ringBuffer is a fixed-size circular buffer of MetricsSample. When full,
// new samples overwrite the oldest. It is *not* safe for concurrent use;
// callers must hold the parent VM's lock.
type ringBuffer struct {
	data []models.MetricsSample
	head int  // next write index
	full bool // true once we've wrapped around
}

func newRingBuffer(capacity int) *ringBuffer {
	return &ringBuffer{data: make([]models.MetricsSample, 0, capacity)}
}

func (r *ringBuffer) push(s models.MetricsSample) {
	if len(r.data) < cap(r.data) {
		r.data = append(r.data, s)
		return
	}
	if !r.full {
		r.full = true
	}
	r.data[r.head] = s
	r.head = (r.head + 1) % cap(r.data)
}

func (r *ringBuffer) snapshot() []models.MetricsSample {
	if !r.full {
		// Return a copy so the caller can use it without racing.
		out := make([]models.MetricsSample, len(r.data))
		copy(out, r.data)
		return out
	}
	out := make([]models.MetricsSample, cap(r.data))
	for i := 0; i < cap(r.data); i++ {
		out[i] = r.data[(r.head+i)%cap(r.data)]
	}
	return out
}

// vmMetricsState holds the in-memory ring buffers and last-counter cache
// for one VM. lastCounters lets us compute per-second deltas for the
// cumulative disk/net counters.
type vmMetricsState struct {
	uuid string

	mu    sync.Mutex
	cpu   *ringBuffer
	ram   *ringBuffer
	diskR *ringBuffer
	diskW *ringBuffer
	netRx *ringBuffer
	netTx *ringBuffer

	// Last cumulative counters, used for delta-based metrics.
	lastDiskRdBytes int64
	lastDiskWrBytes int64
	lastNetRxBytes  int64
	lastNetTxBytes  int64
	lastCPUAbs      uint64 // nanoseconds of CPU consumed
	lastSampleTime  time.Time
	// See guestMemory.
	memUpdated           uint64
	memChanged, memAsked time.Time
	// lastIOSampleTime is the disk/net equivalent of lastSampleTime and
	// must stay separate from it. The CPU block updates lastSampleTime
	// to `now` before the I/O block runs, so the I/O rates used to be
	// divided by the handful of microseconds spent between the two
	// blocks instead of by the sampling interval — inflating every
	// throughput figure by 3-4 orders of magnitude.
	lastIOSampleTime time.Time
}

func newVMMetricsState(uuid string, capacity int) *vmMetricsState {
	return &vmMetricsState{
		uuid:  uuid,
		cpu:   newRingBuffer(capacity),
		ram:   newRingBuffer(capacity),
		diskR: newRingBuffer(capacity),
		diskW: newRingBuffer(capacity),
		netRx: newRingBuffer(capacity),
		netTx: newRingBuffer(capacity),
	}
}

// snapshot returns a fresh VMMetrics with the current ring contents.
// pushIORates turns the cumulative disk/net byte counters into
// per-second rates and appends them to the ring buffers.
//
// The elapsed time MUST come from lastIOSampleTime and not from
// lastSampleTime: the latter is the CPU block's clock, which
// collectOne already advanced to `now` before reaching here. Measuring
// against it meant dividing by the handful of microseconds spent
// between the two blocks instead of by the sampling interval, which
// inflated every throughput figure by three to four orders of
// magnitude — the charts, the SSE stream, the history store and the
// throughput alert rules all saw the same fiction.
//
// The first sample of a VM is skipped entirely: with no previous
// counters the delta would be the guest's lifetime byte count, which
// rendered as one enormous spike that rescaled the Y axis and flattened
// every real data point after it.
func (s *vmMetricsState) pushIORates(now time.Time, diskRd, diskWr, netRx, netTx int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	elapsed := 0.0
	if !s.lastIOSampleTime.IsZero() {
		elapsed = now.Sub(s.lastIOSampleTime).Seconds()
	}
	if elapsed > 0 {
		rate := func(cur, prev int64) float64 {
			// Counters reset when the guest reboots or a device is
			// hot-unplugged; a negative delta is not a rate.
			if v := float64(cur-prev) / elapsed; v > 0 {
				return v
			}
			return 0
		}
		if s.lastDiskRdBytes > 0 || diskRd > 0 {
			s.diskR.push(models.MetricsSample{T: now.Unix(), V: rate(diskRd, s.lastDiskRdBytes)})
			s.diskW.push(models.MetricsSample{T: now.Unix(), V: rate(diskWr, s.lastDiskWrBytes)})
		}
		if s.lastNetRxBytes > 0 || netRx > 0 {
			s.netRx.push(models.MetricsSample{T: now.Unix(), V: rate(netRx, s.lastNetRxBytes)})
			s.netTx.push(models.MetricsSample{T: now.Unix(), V: rate(netTx, s.lastNetTxBytes)})
		}
	}
	s.lastDiskRdBytes = diskRd
	s.lastDiskWrBytes = diskWr
	s.lastNetRxBytes = netRx
	s.lastNetTxBytes = netTx
	s.lastIOSampleTime = now
}

func (s *vmMetricsState) snapshot() models.VMMetrics {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	return models.VMMetrics{
		VMID:      s.uuid,
		SampledAt: now,
		CPU:       models.MetricsSeries{Kind: "cpu", Unit: "%", Window: 0, Points: s.cpu.snapshot()},
		RAM:       models.MetricsSeries{Kind: "ram", Unit: "%", Window: 0, Points: s.ram.snapshot()},
		DiskRead:  models.MetricsSeries{Kind: "disk_r", Unit: "B/s", Window: 0, Points: s.diskR.snapshot()},
		DiskWrite: models.MetricsSeries{Kind: "disk_w", Unit: "B/s", Window: 0, Points: s.diskW.snapshot()},
		NetRx:     models.MetricsSeries{Kind: "net_rx", Unit: "B/s", Window: 0, Points: s.netRx.snapshot()},
		NetTx:     models.MetricsSeries{Kind: "net_tx", Unit: "B/s", Window: 0, Points: s.netTx.snapshot()},
	}
}

// MetricsCollector holds per-VM ring buffers and runs a polling loop that
// samples CPU/RAM/Disk/Net stats and broadcasts them on the event hub.
type MetricsCollector struct {
	lv       *Connector
	hub      *events.Hub
	interval time.Duration
	capacity int

	mu  sync.Mutex
	vms map[string]*vmMetricsState
	// busy holds the domains being sampled; one that stays is stuck.
	busy map[string]bool
	// sink receives every sampled VM metrics set (V13-C-03/04) so the
	// history store and alert engine can consume them without coupling.
	sink SampleSink
}

// SampleSink is invoked with every sampled metric set (after the SSE
// broadcast). at is the sample time; m is the VM's full series.
type SampleSink func(vmID string, at time.Time, m models.VMMetrics)

// SetSink attaches the history/alert sink (V13-C-03/04).
func (m *MetricsCollector) SetSink(s SampleSink) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sink = s
}

func NewMetricsCollector(lv *Connector, hub *events.Hub) *MetricsCollector {
	return &MetricsCollector{
		lv:       lv,
		hub:      hub,
		interval: 5 * time.Second,
		capacity: 720, // 1h @ 5s
		vms:      map[string]*vmMetricsState{},
		busy:     map[string]bool{},
	}
}

// Get returns the current metrics snapshot for a single VM.
func (m *MetricsCollector) Get(uuid string) (models.VMMetrics, error) {
	m.mu.Lock()
	st, ok := m.vms[uuid]
	m.mu.Unlock()
	if !ok {
		// Lazily create so the GET endpoint works even before the loop
		// has ever sampled a running VM.
		st = newVMMetricsState(uuid, m.capacity)
		m.mu.Lock()
		if _, exists := m.vms[uuid]; !exists {
			m.vms[uuid] = st
		}
		m.mu.Unlock()
	}
	return st.snapshot(), nil
}

// Run starts the polling loop. Returns when ctx is cancelled.
func (m *MetricsCollector) Run(ctx context.Context) {
	t := time.NewTicker(m.interval)
	defer t.Stop()
	// Take an initial sample immediately so the first UI request gets data.
	m.sampleOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.sampleOnce()
		}
	}
}

func (m *MetricsCollector) sampleOnce() {
	if err := m.lv.EnsureConnected(); err != nil {
		return
	}
	doms, err := m.lv.conn.ListAllDomains(libvirt.CONNECT_LIST_DOMAINS_RUNNING)
	if err != nil {
		return
	}
	now := time.Now()
	for i := range doms {
		uuid, _ := doms[i].GetUUIDString()
		dom, state := doms[i], m.upsertState(uuid)
		if !m.sample(uuid, sampleWait, func() {
			defer dom.Free()
			m.collectOne(&dom, uuid, state, now)
		}) {
			dom.Free()
		}
	}
}

const (
	sampleWait = 2 * time.Second
	// maxStuckSamples leaves room for other calls: libvirt attends five at a
	// time per connection and closes the ones that go over it for long.
	maxStuckSamples = 3
)

// sample runs fn and waits for it, but not for ever: a domain that does not
// answer is left behind and not asked again until that call returns. It
// reports whether fn was run.
func (m *MetricsCollector) sample(uuid string, wait time.Duration, fn func()) bool {
	m.mu.Lock()
	if m.busy[uuid] || len(m.busy) >= maxStuckSamples {
		m.mu.Unlock()
		return false
	}
	m.busy[uuid] = true
	m.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			m.mu.Lock()
			delete(m.busy, uuid)
			m.mu.Unlock()
		}()
		defer safego.Recover("vm_metrics_sample")
		fn()
	}()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		slog.Warn("vm_metrics_not_answering", "id", uuid)
	}
	return true
}

// upsertState gets-or-creates the per-VM state, cleaning up VMs that no
// longer exist after the call.
func (m *MetricsCollector) upsertState(uuid string) *vmMetricsState {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.vms[uuid]
	if !ok {
		st = newVMMetricsState(uuid, m.capacity)
		m.vms[uuid] = st
	}
	return st
}

func (m *MetricsCollector) collectOne(dom *libvirt.Domain, uuid string, st *vmMetricsState, now time.Time) {
	// --- CPU ---
	// nCpus=0 means "all vCPUs" in libvirt. We sum them up to get a single
	// "total CPU time" counter, then compute a delta-vs-elapsed percentage.
	if cpuStats, err := dom.GetCPUStats(-1, 0, 0); err == nil && len(cpuStats) > 0 {
		var abs uint64
		for _, s := range cpuStats {
			abs += s.CpuTime
		}
		st.mu.Lock()
		if !st.lastSampleTime.IsZero() {
			elapsed := now.Sub(st.lastSampleTime).Seconds()
			if elapsed > 0 {
				delta := float64(int64(abs) - int64(st.lastCPUAbs))
				// nanoseconds -> fraction of 1 CPU; divide by vCPUs for [0, 100]% range
				vcpus := 1
				if info, ierr := dom.GetInfo(); ierr == nil && info.NrVirtCpu > 0 {
					vcpus = int(info.NrVirtCpu)
				}
				pct := ((delta / 1e9) / elapsed * 100) / float64(vcpus)
				if pct < 0 {
					pct = 0
				}
				if pct > 100 {
					pct = 100
				}
				st.cpu.push(models.MetricsSample{T: now.Unix(), V: pct})
			}
		}
		st.lastCPUAbs = abs
		st.lastSampleTime = now
		st.mu.Unlock()
	}

	// --- RAM (real guest usage) ---
	// info.Memory / info.MaxMem is the configured-vs-allocated ratio,
	// which sits at 100% once the guest has been told it can have its
	// full max memory — meaningless as a usage chart. Use MemoryStats
	// to read RSS (resident set size) which the KVM hypervisor tracks
	// directly without needing the QEMU guest agent.
	//
	// The balloon driver of the guest tells how much it could still use, which
	// is better: RSS also counts what the guest used once and freed.
	if info, err := dom.GetInfo(); err == nil && info.Memory > 0 {
		var pct float64
		if stats, mErr := dom.MemoryStats(uint32(libvirt.DOMAIN_MEMORY_STAT_NR), 0); mErr == nil {
			var total, rss, unused, usable, updated uint64
			for _, s := range stats {
				switch libvirt.DomainMemoryStatTags(s.Tag) {
				case libvirt.DOMAIN_MEMORY_STAT_ACTUAL_BALLOON:
					total = s.Val
				case libvirt.DOMAIN_MEMORY_STAT_RSS:
					rss = s.Val
				case libvirt.DOMAIN_MEMORY_STAT_UNUSED:
					unused = s.Val
				case libvirt.DOMAIN_MEMORY_STAT_USABLE:
					usable = s.Val
				case libvirt.DOMAIN_MEMORY_STAT_LAST_UPDATE:
					updated = s.Val
				}
			}
			if ask, stale := st.guestMemory(updated, now); stale {
				usable, unused = 0, 0
				if ask {
					// QEMU only asks the guest if it is told how often.
					_ = dom.SetMemoryStatsPeriod(memoryStatsPeriod, libvirt.DOMAIN_MEM_LIVE)
				}
			}
			pct = memoryUsedPct(total, usable, unused, rss)
		}
		if pct > 0 {
			m.lv.ramUsed.Store(uuid, int64(float64(info.Memory)*min(pct, 100)/100)/1024)
		}
		// Last-resort fallback: configured-vs-allocated ratio.
		if pct == 0 && info.MaxMem > 0 {
			pct = float64(info.Memory) / float64(info.MaxMem) * 100
		}
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		st.mu.Lock()
		st.ram.push(models.MetricsSample{T: now.Unix(), V: pct})
		st.mu.Unlock()
	}

	// --- Disk + Net (per-target/per-iface stats) ---
	xmlDesc, err := dom.GetXMLDesc(0)
	if err != nil {
		return
	}
	disks := extractDiskTargets(xmlDesc)
	ifaces := extractIfaceMACs(xmlDesc)

	var totalDiskRd, totalDiskWr int64
	for _, dev := range disks {
		if bs, err := dom.BlockStats(dev); err == nil {
			if bs.RdBytes > 0 {
				totalDiskRd += bs.RdBytes
			}
			if bs.WrBytes > 0 {
				totalDiskWr += bs.WrBytes
			}
		}
	}
	var totalNetRx, totalNetTx int64
	for _, mac := range ifaces {
		if is, err := dom.InterfaceStats(mac); err == nil {
			if is.RxBytes > 0 {
				totalNetRx += is.RxBytes
			}
			if is.TxBytes > 0 {
				totalNetTx += is.TxBytes
			}
		}
	}

	st.pushIORates(now, totalDiskRd, totalDiskWr, totalNetRx, totalNetTx)

	// Broadcast to SSE subscribers.
	if m.hub != nil {
		m.hub.Broadcast(events.Event{
			Type:      "vm.metrics",
			VmID:      uuid,
			Timestamp: now.Unix(),
			Data:      st.snapshot(),
		})
	}
	// Feed the history store / alert engine (V13-C-03/04).
	m.mu.Lock()
	sink := m.sink
	m.mu.Unlock()
	if sink != nil {
		sink(uuid, now, st.snapshot())
	}
}

// extractDiskTargets returns the disk target dev names (vda, sda, ...) from
// the domain XML. Used to feed BlockStats().
func extractDiskTargets(xml string) []string {
	re := regexp.MustCompile(`<disk[^>]*>[\s\S]*?<target\s+dev='([^']+)'[\s\S]*?</disk>`)
	matches := re.FindAllStringSubmatch(xml, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

// extractIfaceMACs returns the MAC addresses of all <interface>s in the
// domain XML. InterfaceStats uses the MAC as the path argument.
func extractIfaceMACs(xml string) []string {
	re := regexp.MustCompile(`<mac\s+address='([^']+)'`)
	matches := re.FindAllStringSubmatch(xml, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		out = append(out, m[1])
	}
	return out
}

const (
	memoryStatsPeriod = 10 // seconds
	memoryStatsStale  = 3 * memoryStatsPeriod * time.Second
)

// guestMemory reports whether the figures of the guest are old, and if so
// whether to ask for them: not at every sample, as it can have no balloon
// driver. updated is when QEMU got them. They are good once it is seen to
// change: a VM that nobody asks keeps for ever those of its boot.
func (s *vmMetricsState) guestMemory(updated uint64, now time.Time) (ask, stale bool) {
	if updated != s.memUpdated {
		if s.memUpdated != 0 {
			s.memChanged = now
		}
		s.memUpdated = updated
	}
	stale = now.Sub(s.memChanged) > memoryStatsStale
	if stale && now.Sub(s.memAsked) >= time.Minute {
		s.memAsked, ask = now, true
	}
	return ask, stale
}

// memoryUsedPct turns libvirt's memory stats into a 0-100 percentage.
//
// Extracted as a pure function because the arithmetic here had a bug that
// no amount of staring at the call site would surface: the previous code
// did `used := total - usable` on two uint64 values and then checked
// `if used < 0`, which a uint64 can never be. When usable exceeded
// total the subtraction wrapped to ~1.8e19 instead of going negative, the
// dead guard never fired, the (total - unused) fallback never ran, and the
// clamp turned the overflow into a permanent 100%.
//
// usable > total is a normal transient, not corruption: ACTUAL_BALLOON is the
// memory currently granted to the balloon, while the guest reports USABLE
// including reclaimable cache, so a deflating balloon leaves the two figures
// inconsistent for several seconds.
//
// USABLE is what `free` calls "available". libvirt's AVAILABLE is another thing,
// all the memory the guest sees: with it every VM seemed to use some 6%.
//
// Returns 0 when no stat is usable, so the caller can apply its own
// last-resort fallback rather than publish a made-up number.
func memoryUsedPct(total, usable, unused, rss uint64) float64 {
	if total == 0 {
		return 0
	}
	// Compared before subtracting: with unsigned values the comparison is
	// the guard. Order matches the original intent — usable first
	// (most accurate, counts reclaimable cache as free), then unused.
	for _, free := range []uint64{usable, unused} {
		if free > 0 && free <= total {
			return float64(total-free) / float64(total) * 100
		}
	}
	if rss > 0 {
		pct := float64(rss) / float64(total) * 100
		if pct > 100 {
			return 100
		}
		return pct
	}
	return 0
}

// calculateCPUUsage intentionally reports nothing.
//
// info.CpuTime is the domain's CUMULATIVE CPU nanoseconds since boot,
// not a delta. The previous implementation divided it by a hardcoded
// 1 second, i.e. it computed "seconds of CPU burned since boot, as a
// percentage", and clamped the result with math.Min(usage, 100). Any
// VM that had ever accumulated NrVirtCpu seconds of CPU — that is,
// every VM up for more than a few seconds — therefore reported a
// constant 100%. An idle 4-vCPU guest with 60s of lifetime CPU showed
// "100.0% used" on its detail page.
//
// A correct instantaneous figure needs two samples over a known
// interval, which is exactly what MetricsCollector.collectOne already
// does: the SSE "vm.metrics" stream and GET /api/vms/{id}/metrics
// carry the real series. models.VM.CPUUsage is `omitempty` and the
// UI guards with `!= null`, so returning 0 here omits the field and
// the detail page falls back to the live metrics instead of rendering
// a fabricated number.
func calculateCPUUsage(dom *libvirt.Domain, info *libvirt.DomainInfo) float64 {
	return 0
}
