package quic

import (
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/ZHJBOBO/multipath-quic-go/congestion"
	"github.com/ZHJBOBO/multipath-quic-go/internal/protocol"
	"github.com/ZHJBOBO/multipath-quic-go/internal/utils"
)

// --- State Machine ---

type RDState int

const (
	RDStateWifiOnly    RDState = iota // WiFi path only, normal operation
	RDStateDegrading                  // R_hw dropping, ACK routing to cellular activated
	RDStateProbing                    // Sender is probing cellular with small batch
	RDStateCellActive                 // Cellular confirmed usable, traffic switched
	RDStateRecovering                 // R_hw recovering, preparing to switch back to WiFi
)

func (s RDState) String() string {
	switch s {
	case RDStateWifiOnly:
		return "WIFI_ONLY"
	case RDStateDegrading:
		return "DEGRADING"
	case RDStateProbing:
		return "PROBING"
	case RDStateCellActive:
		return "CELL_ACTIVE"
	case RDStateRecovering:
		return "RECOVERING"
	default:
		return "UNKNOWN"
	}
}

// --- Configuration ---

type RDConfig struct {
	Enabled bool

	// R_hw thresholds
	DegradeDropRatio  float64       // R_hw drop ratio to trigger (e.g., 0.3 = 30%)
	RecoverRatio      float64       // R_hw recovery ratio vs R_target (e.g., 0.8 = 80%)
	SampleInterval    time.Duration // R_hw sampling interval
	WindowSize        int           // sliding window for smoothing

	// Probe parameters
	ProbeBatchSize    int           // number of probe packets (default 4)
	ProbeTimeout      time.Duration // max wait for probe result
	QueueDelayFactor  float64       // D_measured / D_min threshold (e.g., 1.5)

	// Interface identification
	WifiInterfaceSubnet    string // e.g., "10.29." to identify WiFi paths
	CellularInterfaceSubnet string // e.g., "10.108." to identify cellular paths
}

func DefaultRDConfig() RDConfig {
	return RDConfig{
		Enabled:                 false,
		DegradeDropRatio:        0.3,
		RecoverRatio:            0.8,
		SampleInterval:          50 * time.Millisecond,
		WindowSize:              20,
		ProbeBatchSize:          4,
		ProbeTimeout:            500 * time.Millisecond,
		QueueDelayFactor:        1.5,
		WifiInterfaceSubnet:     "10.29.",
		CellularInterfaceSubnet: "10.108.",
	}
}

// --- Receiver-Driven Controller ---
// Embedded in session, coordinates all four mechanisms.

type ReceiverDrivenController struct {
	mu     sync.RWMutex
	config RDConfig
	state  RDState

	// Path classification (populated after handshake)
	wifiPathID     protocol.PathID
	cellularPathID protocol.PathID
	pathsClassified bool

	// Mechanism 1: R_hw tracking (receiver side)
	rhwCurrent float64 // bytes/sec, latest smoothed R_hw
	rTarget    float64 // bytes/sec, stable-period smoothed average
	lastRhwUpdate time.Time

	// Mechanism 2: ACK routing state (receiver side)
	ackRoutingActive bool      // when true, route WiFi ACKs through cellular
	ackRoutingStart  time.Time // when ACK routing was activated
	cellularDmin     time.Duration // minimum observed cellular RTT

	// Mechanism 3: Probe state (sender side)
	probeActive     bool
	probeSentCount  int
	probeSentTime   time.Time
	probeFirstAckTime time.Time
	probeRTT        time.Duration

	// Mechanism 4: Coordination signals
	cellularAckReceived   bool // sender: received ACK via cellular = implicit signal
	cellularAckTime       time.Time
	switchCompletedTime   time.Time

	// Logging
	stateLog []rdLogEntry
}

type rdLogEntry struct {
	Time      time.Time
	FromState RDState
	ToState   RDState
	Reason    string
}

func NewReceiverDrivenController(cfg RDConfig) *ReceiverDrivenController {
	return &ReceiverDrivenController{
		config:      cfg,
		state:       RDStateWifiOnly,
		wifiPathID:  protocol.InitialPathID,
		cellularDmin: time.Duration(0),
	}
}

// --- Path Classification ---

// ClassifyPaths identifies which path is WiFi and which is cellular based on local IP address.
func (rdc *ReceiverDrivenController) ClassifyPaths(paths map[protocol.PathID]*path) {
	rdc.mu.Lock()
	defer rdc.mu.Unlock()

	for pid, pth := range paths {
		if pth.conn == nil {
			continue
		}
		localAddr := pth.conn.LocalAddr()
		if localAddr == nil {
			continue
		}

		addrStr := localAddr.String()
		host, _, _ := net.SplitHostPort(addrStr)

		if containsSubnet(host, rdc.config.WifiInterfaceSubnet) {
			rdc.wifiPathID = pid
			utils.Infof("[RD] Path %d classified as WiFi (local=%s)", pid, host)
		} else if containsSubnet(host, rdc.config.CellularInterfaceSubnet) {
			rdc.cellularPathID = pid
			utils.Infof("[RD] Path %d classified as Cellular (local=%s)", pid, host)
		}
	}
	rdc.pathsClassified = true
}

func containsSubnet(host, subnet string) bool {
	if subnet == "" {
		return false
	}
	return len(host) >= len(subnet) && host[:len(subnet)] == subnet
}

// --- State Accessors ---

func (rdc *ReceiverDrivenController) GetState() RDState {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.state
}

func (rdc *ReceiverDrivenController) IsACKRoutingActive() bool {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.ackRoutingActive
}

func (rdc *ReceiverDrivenController) GetWifiPathID() protocol.PathID {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.wifiPathID
}

func (rdc *ReceiverDrivenController) GetCellularPathID() protocol.PathID {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.cellularPathID
}

func (rdc *ReceiverDrivenController) IsProbeActive() bool {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.probeActive
}

func (rdc *ReceiverDrivenController) GetCellularDmin() time.Duration {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.cellularDmin
}

func (rdc *ReceiverDrivenController) PathsClassified() bool {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	return rdc.pathsClassified
}

// --- Mechanism 1: R_hw Update (Receiver Side) ---

// UpdateRhw is called by the receiver with the latest R_hw measurement.
func (rdc *ReceiverDrivenController) UpdateRhw(rhwBytesPerSec float64) {
	rdc.mu.Lock()
	defer rdc.mu.Unlock()

	rdc.rhwCurrent = rhwBytesPerSec
	rdc.lastRhwUpdate = time.Now()

	// Update R_target during stable periods (EWMA α=0.2)
	if rdc.state == RDStateWifiOnly || rdc.state == RDStateRecovering {
		alpha := 0.2
		if rdc.rTarget == 0 {
			rdc.rTarget = rhwBytesPerSec
		} else {
			rdc.rTarget = alpha*rhwBytesPerSec + (1-alpha)*rdc.rTarget
		}
	}

	rdc.evaluateStateTransition()
}

// evaluateStateTransition checks if a state transition should occur.
// Must be called with rdc.mu held.
func (rdc *ReceiverDrivenController) evaluateStateTransition() {
	if rdc.rTarget <= 0 {
		return
	}

	dropRatio := 1.0 - (rdc.rhwCurrent / rdc.rTarget)

	switch rdc.state {
	case RDStateWifiOnly:
		if dropRatio >= rdc.config.DegradeDropRatio {
			rdc.transitionTo(RDStateDegrading,
				fmt.Sprintf("R_hw dropped %.1f%% (%.0f → %.0f B/s)", dropRatio*100, rdc.rTarget, rdc.rhwCurrent))
			rdc.ackRoutingActive = true
			rdc.ackRoutingStart = time.Now()
		}

	case RDStateDegrading:
		// If R_hw recovers before probe starts, go back
		if rdc.rhwCurrent >= rdc.rTarget*rdc.config.RecoverRatio {
			rdc.transitionTo(RDStateWifiOnly,
				fmt.Sprintf("R_hw recovered to %.0f B/s (%.0f%% of R_target)", rdc.rhwCurrent, rdc.rhwCurrent/rdc.rTarget*100))
			rdc.ackRoutingActive = false
		}

	case RDStateCellActive:
		// Check if WiFi has recovered → switch back
		if rdc.rhwCurrent >= rdc.rTarget*rdc.config.RecoverRatio {
			rdc.transitionTo(RDStateRecovering,
				fmt.Sprintf("R_hw recovering: %.0f B/s", rdc.rhwCurrent))
		}

	case RDStateRecovering:
		if rdc.rhwCurrent >= rdc.rTarget*rdc.config.RecoverRatio {
			rdc.transitionTo(RDStateWifiOnly,
				fmt.Sprintf("WiFi fully recovered: R_hw=%.0f B/s", rdc.rhwCurrent))
			rdc.ackRoutingActive = false
		} else {
			// WiFi degrading again
			rdc.transitionTo(RDStateDegrading, "WiFi degrading again during recovery")
			rdc.ackRoutingActive = true
		}
	}
}

// --- Mechanism 2: ACK Routing Decision (Receiver Side) ---

// ShouldRouteACKViaCellular determines if an ACK for wifiPathID should be sent
// through the cellular path instead. Called by the scheduler/ACK sender.
func (rdc *ReceiverDrivenController) ShouldRouteACKViaCellular(ackPathID protocol.PathID) bool {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()

	if !rdc.ackRoutingActive {
		return false
	}
	// Only reroute ACKs that would normally go on WiFi
	return ackPathID == rdc.wifiPathID && rdc.cellularPathID != 0
}

// --- Mechanism 3: Sender-Side Probe Logic ---

// OnCellularACKReceived is called on the sender when an ACK arrives via the cellular path.
// This is the implicit signal that the receiver detected WiFi degradation.
func (rdc *ReceiverDrivenController) OnCellularACKReceived(cellRTT time.Duration) {
	rdc.mu.Lock()
	defer rdc.mu.Unlock()

	now := time.Now()
	rdc.cellularAckReceived = true
	rdc.cellularAckTime = now

	// Track D_min (minimum cellular RTT)
	if rdc.cellularDmin == 0 || cellRTT < rdc.cellularDmin {
		rdc.cellularDmin = cellRTT
	}

	if rdc.state == RDStateWifiOnly || rdc.state == RDStateDegrading {
		rdc.transitionTo(RDStateProbing, fmt.Sprintf("cellular ACK received, RTT=%v", cellRTT))
		rdc.probeActive = true
		rdc.probeSentCount = 0
		rdc.probeSentTime = now
	}
}

// OnProbeSent is called when a probe packet is sent on the cellular path.
func (rdc *ReceiverDrivenController) OnProbeSent() {
	rdc.mu.Lock()
	defer rdc.mu.Unlock()
	rdc.probeSentCount++
	if rdc.probeSentCount == 1 {
		rdc.probeSentTime = time.Now()
	}
}

// OnProbeACKReceived is called when the sender receives an ACK for probe packets.
// measuredRTT is the round-trip time measured for the probe.
func (rdc *ReceiverDrivenController) OnProbeACKReceived(measuredRTT time.Duration) {
	rdc.mu.Lock()
	defer rdc.mu.Unlock()

	if !rdc.probeActive {
		return
	}

	rdc.probeRTT = measuredRTT

	// Queuing delay validation: D_measured vs D_min
	queueDelay := measuredRTT - rdc.cellularDmin
	threshold := time.Duration(float64(rdc.cellularDmin) * rdc.config.QueueDelayFactor)

	if queueDelay <= threshold {
		// Cellular path is viable — proceed with switch
		rdc.transitionTo(RDStateCellActive,
			fmt.Sprintf("probe OK: RTT=%v, D_min=%v, queue_delay=%v (threshold=%v)",
				measuredRTT, rdc.cellularDmin, queueDelay, threshold))
		rdc.probeActive = false
		rdc.switchCompletedTime = time.Now()
	} else {
		// Cellular congested — fall back to WiFi (degraded)
		rdc.transitionTo(RDStateDegrading,
			fmt.Sprintf("probe FAILED: queue_delay=%v > threshold=%v", queueDelay, threshold))
		rdc.probeActive = false
	}
}

// CheckProbeTimeout checks if the probe has timed out.
func (rdc *ReceiverDrivenController) CheckProbeTimeout() {
	rdc.mu.Lock()
	defer rdc.mu.Unlock()

	if rdc.probeActive && time.Since(rdc.probeSentTime) > rdc.config.ProbeTimeout {
		rdc.transitionTo(RDStateDegrading, "probe timed out")
		rdc.probeActive = false
	}
}

// --- Mechanism 4: Scheduler Path Selection (Sender Side) ---

// SelectPathForData returns the preferred path for sending data packets.
// Called by the scheduler's selectPath function.
func (rdc *ReceiverDrivenController) SelectPathForData(
	paths map[protocol.PathID]*path,
	hasRetransmission bool,
) *path {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()

	switch rdc.state {
	case RDStateWifiOnly, RDStateDegrading:
		// Use WiFi (or best available)
		if pth, ok := paths[rdc.wifiPathID]; ok && pth.SendingAllowed() {
			return pth
		}
		return rdc.fallbackPath(paths, hasRetransmission)

	case RDStateProbing:
		// Send probe batch on cellular, rest on WiFi
		if rdc.probeSentCount < rdc.config.ProbeBatchSize {
			if pth, ok := paths[rdc.cellularPathID]; ok && pth.SendingAllowed() {
				return pth
			}
		}
		if pth, ok := paths[rdc.wifiPathID]; ok && pth.SendingAllowed() {
			return pth
		}
		return rdc.fallbackPath(paths, hasRetransmission)

	case RDStateCellActive:
		// Primary on cellular
		if pth, ok := paths[rdc.cellularPathID]; ok && pth.SendingAllowed() {
			return pth
		}
		return rdc.fallbackPath(paths, hasRetransmission)

	case RDStateRecovering:
		// Gradually shift back to WiFi
		if pth, ok := paths[rdc.wifiPathID]; ok && pth.SendingAllowed() {
			return pth
		}
		if pth, ok := paths[rdc.cellularPathID]; ok && pth.SendingAllowed() {
			return pth
		}
		return rdc.fallbackPath(paths, hasRetransmission)
	}

	return rdc.fallbackPath(paths, hasRetransmission)
}

func (rdc *ReceiverDrivenController) fallbackPath(paths map[protocol.PathID]*path, hasRetransmission bool) *path {
	for pid, pth := range paths {
		if pid == protocol.InitialPathID {
			continue
		}
		if hasRetransmission || pth.SendingAllowed() {
			return pth
		}
	}
	if pth, ok := paths[protocol.InitialPathID]; ok {
		if hasRetransmission || pth.SendingAllowed() {
			return pth
		}
	}
	return nil
}

// --- Sender: Detect implicit signal from ACK path ---

// CheckACKPathSignal is called when the sender processes an ACK.
// If the ACK arrived on a different connection than expected, it's a signal.
// receivedOnPathID: the path the ACK packet physically arrived on.
// ackForPathID: the PathID field inside the ACK frame (which path's packets it acknowledges).
func (rdc *ReceiverDrivenController) CheckACKPathSignal(
	receivedOnPathID protocol.PathID,
	ackForPathID protocol.PathID,
	pathRTTStats *congestion.RTTStats,
) {
	rdc.mu.RLock()
	isCell := receivedOnPathID == rdc.cellularPathID
	ackForWifi := ackForPathID == rdc.wifiPathID
	alreadySignaled := rdc.cellularAckReceived
	rdc.mu.RUnlock()

	// Implicit signal: ACK acknowledging WiFi data arrived on cellular path
	if isCell && ackForWifi && !alreadySignaled {
		cellRTT := pathRTTStats.SmoothedRTT()
		if cellRTT == 0 {
			cellRTT = pathRTTStats.LatestRTT()
		}
		utils.Infof("[RD] Implicit signal detected: WiFi ACK arrived on cellular path (RTT=%v)", cellRTT)
		rdc.OnCellularACKReceived(cellRTT)
	}
}

// --- State Transition Logging ---

func (rdc *ReceiverDrivenController) transitionTo(newState RDState, reason string) {
	oldState := rdc.state
	rdc.state = newState
	rdc.stateLog = append(rdc.stateLog, rdLogEntry{
		Time:      time.Now(),
		FromState: oldState,
		ToState:   newState,
		Reason:    reason,
	})
	utils.Infof("[RD] %s → %s: %s", oldState, newState, reason)
}

// GetStateLog returns the full state transition history.
func (rdc *ReceiverDrivenController) GetStateLog() []rdLogEntry {
	rdc.mu.RLock()
	defer rdc.mu.RUnlock()
	log := make([]rdLogEntry, len(rdc.stateLog))
	copy(log, rdc.stateLog)
	return log
}
