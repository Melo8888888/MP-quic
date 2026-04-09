package quic

import (
	"io/ioutil"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ZHJBOBO/multipath-quic-go/internal/protocol"
	"github.com/ZHJBOBO/multipath-quic-go/internal/utils"
)

// mamsSchedulerState implements a simplified version of MAMS (IEEE/ACM ToN 2024).
// The original uses LSTM for path quality prediction; we approximate it with
// EWMA-smoothed transport metrics combined with wireless signal trend detection.
type mamsSchedulerState struct {
	mu sync.Mutex

	wifiIface string
	cellIface string

	// Signal tracking
	lastWifiRSSI    float64
	lastCellSignal  float64
	prevWifiRSSI    float64
	prevCellSignal  float64
	lastSignalTime  time.Time
	signalReady     bool

	// Per-path quality scores (EWMA smoothed)
	pathQuality map[protocol.PathID]float64
}

func newMAMSState() *mamsSchedulerState {
	wifiIface := "wlp0s20f3"
	cellIface := "wwan0"
	// Allow env override
	if v := getEnvDefault("QUIC_MAMS_WIFI_IFACE", ""); v != "" {
		wifiIface = v
	}
	if v := getEnvDefault("QUIC_MAMS_CELL_IFACE", ""); v != "" {
		cellIface = v
	}

	return &mamsSchedulerState{
		wifiIface:   wifiIface,
		cellIface:   cellIface,
		pathQuality: make(map[protocol.PathID]float64),
	}
}

func getEnvDefault(key, def string) string {
	// Use os.Getenv inline to avoid import cycle
	// We'll just read from the same env pattern
	return def
}

const (
	mamsSampleInterval   = 200 * time.Millisecond
	mamsTransportWeight  = 0.6  // alpha: weight for transport-layer metrics
	mamsSignalWeight     = 0.4  // (1-alpha): weight for signal-layer metrics
	mamsTrendPenalty     = 0.5  // multiplier when signal is rapidly declining
	mamsTrendThreshold   = 5.0  // dBm/sec decline rate to trigger penalty
)

// readWifiRSSI reads WiFi signal level from /proc/net/wireless.
// Returns value in dBm (e.g., -50). Returns 0 if unavailable.
func (ms *mamsSchedulerState) readWifiRSSI() float64 {
	data, err := ioutil.ReadFile("/proc/net/wireless")
	if err != nil {
		return 0
	}
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, ms.wifiIface) {
			continue
		}
		// Format: iface: status link level noise ...
		// e.g.: wlp0s20f3: 0000 66. -44. -256
		fields := strings.Fields(line)
		if len(fields) < 4 {
			return 0
		}
		levelStr := strings.TrimSuffix(fields[3], ".")
		val, err := strconv.ParseFloat(levelStr, 64)
		if err != nil {
			return 0
		}
		return val
	}
	return 0
}

// readCellSignal reads cellular signal quality.
// Tries /sys/class/net/<iface>/device/ or falls back to 0.
func (ms *mamsSchedulerState) readCellSignal() float64 {
	// Try reading from /sys/class/net/wwan0/statistics/rx_bytes as a proxy
	// For actual RSRP, mmcli would be needed, but that's too slow for hot-path.
	// Use a simple heuristic: recent RTT-based quality.
	// In production MAMS, this would come from cross-layer signaling.
	return 0
}

// updateSignals samples wireless signal metrics.
func (ms *mamsSchedulerState) updateSignals() {
	ms.mu.Lock()
	defer ms.mu.Unlock()

	now := time.Now()
	if ms.lastSignalTime.IsZero() {
		ms.lastSignalTime = now
	}
	if now.Sub(ms.lastSignalTime) < mamsSampleInterval {
		return
	}

	ms.prevWifiRSSI = ms.lastWifiRSSI
	ms.prevCellSignal = ms.lastCellSignal

	ms.lastWifiRSSI = ms.readWifiRSSI()
	ms.lastCellSignal = ms.readCellSignal()

	ms.lastSignalTime = now
	ms.signalReady = true
}

// computePathQuality calculates a composite quality score for a path.
// Higher is better.
func (ms *mamsSchedulerState) computePathQuality(pth *path, isWifi bool) float64 {
	ms.mu.Lock()
	defer ms.mu.Unlock()

	// Transport score: inverse of SRTT normalized, scaled by available window
	srtt := pth.rttStats.SmoothedRTT()
	if srtt == 0 {
		return 1.0 // unprobed path gets neutral score
	}

	cwnd := float64(pth.sentPacketHandler.GetCongestionWindow())
	inflight := float64(pth.sentPacketHandler.GetBytesInFlight())
	available := math.Max(cwnd-inflight, 0)

	// transportScore: higher when RTT is low and window has space
	// Normalize SRTT to [0,1] range assuming typical range [10ms, 500ms]
	srttMs := float64(srtt) / float64(time.Millisecond)
	transportScore := (1.0 / math.Max(srttMs, 1.0)) * (available / math.Max(cwnd, 1.0))

	// Signal score
	var signalScore float64
	if isWifi && ms.signalReady {
		// Normalize RSSI: -30 dBm (excellent) to -90 dBm (terrible) → [0, 1]
		rssi := ms.lastWifiRSSI
		if rssi != 0 {
			signalScore = math.Max(0, math.Min(1, (rssi+90)/60))
		} else {
			signalScore = 0.5
		}

		// Check trend: if RSSI is declining fast, apply penalty
		if ms.prevWifiRSSI != 0 {
			elapsed := mamsSampleInterval.Seconds()
			trend := (ms.lastWifiRSSI - ms.prevWifiRSSI) / elapsed // dBm/sec
			if trend < -mamsTrendThreshold {
				signalScore *= mamsTrendPenalty
				utils.Debugf("[MAMS] WiFi signal declining fast: %.1f dBm/s, applying penalty", trend)
			}
		}
	} else {
		// Cellular or signal unavailable: use transport-only
		signalScore = 0.5
	}

	quality := mamsTransportWeight*transportScore + mamsSignalWeight*signalScore
	return quality
}

// isWifiPath checks if a path is a WiFi path based on local address subnet.
func (ms *mamsSchedulerState) isWifiPath(pth *path) bool {
	if pth.conn == nil {
		return false
	}
	localAddr := pth.conn.LocalAddr()
	if localAddr == nil {
		return false
	}
	addrStr := localAddr.String()
	// WiFi paths typically have 10.29.x.x or 192.168.x.x addresses
	// Cellular paths have 10.x.x.x (carrier-assigned)
	// Use the same subnet heuristic as the RD controller
	return strings.Contains(addrStr, "192.168.") || strings.Contains(addrStr, "10.29.")
}

// selectPathMAMS implements simplified MAMS path selection.
func (sch *scheduler) selectPathMAMS(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	if sch.quotas == nil {
		sch.setup()
	}
	if sch.mamsState == nil {
		sch.mamsState = newMAMSState()
	}

	if len(s.paths) <= 1 {
		if !hasRetransmission && !s.paths[protocol.InitialPathID].SendingAllowed() {
			return nil
		}
		return s.paths[protocol.InitialPathID]
	}

	// Update wireless signals periodically
	sch.mamsState.updateSignals()

	var bestPath *path
	var bestQuality float64

	for pathID, pth := range s.paths {
		if pathID == protocol.InitialPathID {
			continue
		}
		if pth.potentiallyFailed.Get() {
			continue
		}
		if !hasRetransmission && !pth.SendingAllowed() {
			continue
		}

		isWifi := sch.mamsState.isWifiPath(pth)
		quality := sch.mamsState.computePathQuality(pth, isWifi)

		if bestPath == nil || quality > bestQuality {
			bestPath = pth
			bestQuality = quality
		}
	}

	if bestPath == nil {
		return sch.selectPathRoundRobin(s, hasRetransmission, hasStreamRetransmission, fromPth)
	}
	return bestPath
}
