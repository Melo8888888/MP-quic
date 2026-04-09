package rhw

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type EventType int

const (
	EventDegrading EventType = iota
	EventRecovered
	EventStable
)

func (e EventType) String() string {
	switch e {
	case EventDegrading:
		return "DEGRADING"
	case EventRecovered:
		return "RECOVERED"
	case EventStable:
		return "STABLE"
	default:
		return "UNKNOWN"
	}
}

type RhwEvent struct {
	Type      EventType
	Timestamp time.Time
	Rhw       float64 // current R_hw in bytes/sec
	RTarget   float64 // smoothed stable-period R_hw (= application demand rate)
	DeltaPct  float64 // percentage change from R_target
}

type Config struct {
	WifiIface      string        // e.g. "wlp0s20f3"
	CellularIface  string        // e.g. "wwan0"
	SampleInterval time.Duration // sampling period, e.g. 50ms
	WindowSize     int           // sliding window size for smoothing
	DegradeThresh  float64       // R_hw drop ratio to trigger degradation (e.g. 0.3 = 30% drop)
	RecoverThresh  float64       // R_hw recovery ratio relative to R_target (e.g. 0.8 = 80% of R_target)
	StableCount    int           // consecutive stable samples before updating R_target
}

func DefaultConfig() Config {
	return Config{
		WifiIface:      "wlp0s20f3",
		CellularIface:  "wwan0",
		SampleInterval: 50 * time.Millisecond,
		WindowSize:     20,
		DegradeThresh:  0.3,
		RecoverThresh:  0.8,
		StableCount:    10,
	}
}

type Monitor struct {
	cfg Config

	mu             sync.RWMutex
	running        bool
	stopCh         chan struct{}
	eventCallbacks []func(RhwEvent)

	lastRxBytes uint64
	lastSampleT time.Time

	rhwSamples []float64 // circular buffer of R_hw samples
	sampleIdx  int
	sampleFull bool

	rTarget     float64
	stableRun   int  // consecutive stable samples
	isDegrading bool // current state
	
	wifiRxPath     string
	cellularRxPath string
}

func NewMonitor(cfg Config) *Monitor {
	return &Monitor{
		cfg:            cfg,
		stopCh:         make(chan struct{}),
		rhwSamples:     make([]float64, cfg.WindowSize),
		wifiRxPath:     fmt.Sprintf("/sys/class/net/%s/statistics/rx_bytes", cfg.WifiIface),
		cellularRxPath: fmt.Sprintf("/sys/class/net/%s/statistics/rx_bytes", cfg.CellularIface),
	}
}

func (m *Monitor) OnEvent(cb func(RhwEvent)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.eventCallbacks = append(m.eventCallbacks, cb)
}

func (m *Monitor) Start() error {
	rxBytes, err := readRxBytes(m.wifiRxPath)
	if err != nil {
		return fmt.Errorf("cannot read WiFi rx_bytes: %w", err)
	}

	m.mu.Lock()
	m.lastRxBytes = rxBytes
	m.lastSampleT = time.Now()
	m.running = true
	m.mu.Unlock()

	go m.sampleLoop()
	return nil
}

func (m *Monitor) Stop() {
	m.mu.Lock()
	if m.running {
		m.running = false
		close(m.stopCh)
	}
	m.mu.Unlock()
}

func (m *Monitor) GetRhw() float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.windowAvg()
}

func (m *Monitor) GetRTarget() float64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rTarget
}

func (m *Monitor) IsDegrading() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.isDegrading
}

func (m *Monitor) GetCellularRxRate() (float64, error) {
	return m.readIfaceRate(m.cellularRxPath)
}

func (m *Monitor) sampleLoop() {
	ticker := time.NewTicker(m.cfg.SampleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.takeSample()
		}
	}
}

func (m *Monitor) takeSample() {
	now := time.Now()
	rxBytes, err := readRxBytes(m.wifiRxPath)
	if err != nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	dt := now.Sub(m.lastSampleT).Seconds()
	if dt <= 0 {
		return
	}
	deltaBytes := rxBytes - m.lastRxBytes
	rhw := float64(deltaBytes) / dt // bytes/sec

	m.lastRxBytes = rxBytes
	m.lastSampleT = now

	m.rhwSamples[m.sampleIdx] = rhw
	m.sampleIdx = (m.sampleIdx + 1) % m.cfg.WindowSize
	if m.sampleIdx == 0 {
		m.sampleFull = true
	}

	avgRhw := m.windowAvg()

	if avgRhw <= 0 {
		return
	}

	wasDegrading := m.isDegrading

	if m.rTarget > 0 {
		dropRatio := 1.0 - (avgRhw / m.rTarget)

		if !m.isDegrading && dropRatio >= m.cfg.DegradeThresh {
			m.isDegrading = true
			m.stableRun = 0
			m.emitEvent(RhwEvent{
				Type:      EventDegrading,
				Timestamp: now,
				Rhw:       avgRhw,
				RTarget:   m.rTarget,
				DeltaPct:  -dropRatio * 100,
			})
		} else if m.isDegrading && avgRhw >= m.rTarget*m.cfg.RecoverThresh {
			m.isDegrading = false
			m.stableRun = 0
			m.emitEvent(RhwEvent{
				Type:      EventRecovered,
				Timestamp: now,
				Rhw:       avgRhw,
				RTarget:   m.rTarget,
				DeltaPct:  (avgRhw/m.rTarget - 1.0) * 100,
			})
		}
	}

	if !m.isDegrading {
		m.stableRun++
		if m.stableRun >= m.cfg.StableCount {
			alpha := 0.2
			if m.rTarget == 0 {
				m.rTarget = avgRhw
			} else {
				m.rTarget = alpha*avgRhw + (1-alpha)*m.rTarget
			}
		}
	} else {
		m.stableRun = 0
	}

	_ = wasDegrading
}

func (m *Monitor) windowAvg() float64 {
	count := m.sampleIdx
	if m.sampleFull {
		count = m.cfg.WindowSize
	}
	if count == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < count; i++ {
		sum += m.rhwSamples[i]
	}
	return sum / float64(count)
}

func (m *Monitor) emitEvent(evt RhwEvent) {
	for _, cb := range m.eventCallbacks {
		go cb(evt)
	}
}

func (m *Monitor) readIfaceRate(path string) (float64, error) {
	rxBytes, err := readRxBytes(path)
	if err != nil {
		return 0, err
	}
	time.Sleep(m.cfg.SampleInterval)
	rxBytes2, err := readRxBytes(path)
	if err != nil {
		return 0, err
	}
	dt := m.cfg.SampleInterval.Seconds()
	return float64(rxBytes2-rxBytes) / dt, nil
}

func readRxBytes(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(data))
	return strconv.ParseUint(s, 10, 64)
}
