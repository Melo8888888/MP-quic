package active

import (
    "time"
    "github.com/ZHJBOBO/multipath-quic-go/internal/protocol"
)

// Telemetry carries a minimal set of observation metrics per path.
type Telemetry struct {
    PathID        protocol.PathID
    // LocalIP is the local source IP used by this path (for iface mapping).
    LocalIP       string
    OWDMillis     float64       // last observed one-way delay in milliseconds
    SmoothedRTT   time.Duration // current path Smoothed RTT
    SentPkts      uint64        // cumul. sent packets on path
    RetransPkts   uint64        // cumul. retransmitted packets on path
    LostPkts      uint64        // cumul. lost packets on path (est.)
    RecvPkts      uint64        // cumul. received packets on path
    RecvTime      time.Time
}
