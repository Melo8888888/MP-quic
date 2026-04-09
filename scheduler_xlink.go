package quic

import (
	"sync"
	"time"

	"github.com/ZHJBOBO/multipath-quic-go/internal/protocol"
	"github.com/ZHJBOBO/multipath-quic-go/internal/utils"
)

// xlinkSchedulerState tracks QoE-like throughput signals for XLINK scheduling.
// XLINK (SIGCOMM 2021) uses application QoE feedback to drive scheduling.
// We approximate QoE with transport-layer throughput monitoring.
type xlinkSchedulerState struct {
	mu sync.Mutex

	// Per-path byte counters and throughput estimation
	pathBytes     map[protocol.PathID]protocol.ByteCount
	pathThroughput map[protocol.PathID]float64 // bytes/sec smoothed

	// Global throughput tracking for QoE approximation
	totalBytesACKed protocol.ByteCount
	lastSampleTime  time.Time
	currentThroughput float64 // bytes/sec
	ewmaThroughput    float64 // EWMA of throughput (the "baseline")
	ewmaAlpha         float64

	// Reinjection state
	reinjectActive bool
	reinjectStart  time.Time
	degradeRatio   float64 // current / ewma
}

func newXLINKState() *xlinkSchedulerState {
	return &xlinkSchedulerState{
		pathBytes:      make(map[protocol.PathID]protocol.ByteCount),
		pathThroughput: make(map[protocol.PathID]float64),
		lastSampleTime: time.Now(),
		ewmaAlpha:      0.3,
		degradeRatio:   1.0,
	}
}

const (
	xlinkSampleInterval = 500 * time.Millisecond
	xlinkDegradeThresh  = 0.7 // activate reinjection when throughput < 70% of EWMA
	xlinkRecoverThresh  = 0.9 // deactivate when throughput recovers to 90%
)

// updateThroughput is called from selectPath to periodically recompute throughput.
func (xs *xlinkSchedulerState) updateThroughput(paths map[protocol.PathID]*path) {
	xs.mu.Lock()
	defer xs.mu.Unlock()

	now := time.Now()
	elapsed := now.Sub(xs.lastSampleTime)
	if elapsed < xlinkSampleInterval {
		return
	}

	var totalACKed protocol.ByteCount
	for pathID, pth := range paths {
		if pathID == protocol.InitialPathID {
			continue
		}
		sntPkts, _, _ := pth.sentPacketHandler.GetStatistics()
		inflight := pth.sentPacketHandler.GetBytesInFlight()
		cwnd := pth.sentPacketHandler.GetCongestionWindow()
		// Estimate delivered bytes as cwnd utilization heuristic
		delivered := protocol.ByteCount(sntPkts) * protocol.DefaultTCPMSS
		_ = inflight
		_ = cwnd
		totalACKed += delivered
	}

	deltaBytes := totalACKed - xs.totalBytesACKed
	xs.totalBytesACKed = totalACKed
	xs.currentThroughput = float64(deltaBytes) / elapsed.Seconds()

	if xs.ewmaThroughput == 0 {
		xs.ewmaThroughput = xs.currentThroughput
	} else {
		xs.ewmaThroughput = xs.ewmaAlpha*xs.currentThroughput + (1-xs.ewmaAlpha)*xs.ewmaThroughput
	}

	xs.lastSampleTime = now

	if xs.ewmaThroughput > 0 {
		xs.degradeRatio = xs.currentThroughput / xs.ewmaThroughput
	}

	// State transitions
	if !xs.reinjectActive && xs.degradeRatio < xlinkDegradeThresh {
		xs.reinjectActive = true
		xs.reinjectStart = now
		utils.Infof("[XLINK] QoE degraded (ratio=%.2f), activating redundant scheduling", xs.degradeRatio)
	} else if xs.reinjectActive && xs.degradeRatio > xlinkRecoverThresh {
		xs.reinjectActive = false
		utils.Infof("[XLINK] QoE recovered (ratio=%.2f), back to single-best-path", xs.degradeRatio)
	}
}

// selectPathXLINK implements simplified XLINK scheduling.
// Normal: select the path with lowest RTT (like minRTT).
// Degraded: allow sending on ALL available paths (redundant scheduling).
func (sch *scheduler) selectPathXLINK(s *session, hasRetransmission bool, hasStreamRetransmission bool, fromPth *path) *path {
	if sch.quotas == nil {
		sch.setup()
	}
	if sch.xlinkState == nil {
		sch.xlinkState = newXLINKState()
	}

	if len(s.paths) <= 1 {
		if !hasRetransmission && !s.paths[protocol.InitialPathID].SendingAllowed() {
			return nil
		}
		return s.paths[protocol.InitialPathID]
	}

	// Update throughput estimation
	sch.xlinkState.updateThroughput(s.paths)

	sch.xlinkState.mu.Lock()
	reinjectActive := sch.xlinkState.reinjectActive
	sch.xlinkState.mu.Unlock()

	if reinjectActive {
		// Redundant mode: pick the path with the most available window space
		// to spread traffic across all paths (XLINK's redundant scheduling)
		var bestPath *path
		var bestSpace protocol.ByteCount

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
			cwnd := pth.sentPacketHandler.GetCongestionWindow()
			inflight := pth.sentPacketHandler.GetBytesInFlight()
			space := protocol.ByteCount(0)
			if cwnd > inflight {
				space = cwnd - inflight
			}
			if bestPath == nil || space > bestSpace {
				bestPath = pth
				bestSpace = space
			}
		}
		if bestPath != nil {
			return bestPath
		}
	}

	// Normal mode: MinRTT selection
	return sch.selectPathLowLatency(s, hasRetransmission, hasStreamRetransmission, fromPth)
}
