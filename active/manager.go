package active

import (
    "bufio"
    "context"
    "fmt"
    "net"
    "os"
    "path/filepath"
    "strconv"
    "strings"
    "sync"
    "time"

    "github.com/ZHJBOBO/multipath-quic-go/internal/protocol"
    "github.com/ZHJBOBO/multipath-quic-go/internal/utils"
)

// Config controls the observe-only Active Manager.
type Config struct {
    Enable              bool
    LogInterval         time.Duration
    EnableQueue         bool
    QueueSampleInterval time.Duration
}

type pathObs struct { last Telemetry }

// Manager periodically logs path observations and queue snapshots.
type Manager struct {
    cfg    Config

    mu     sync.Mutex
    byPath map[protocol.PathID]*pathObs

    // Optional queue observer (tc + optional driver providers)
    qo *QueueObserver

    // Context for logging goroutine
    ctx    context.Context
    cancel context.CancelFunc

    // Cache: local IP -> iface name
    ipToIfMu   sync.RWMutex
    ipToIfName map[string]string
}

// NewManager creates a new Active Manager (observe-only).
func NewManager(cfg Config) *Manager {
    if cfg.LogInterval <= 0 {
        cfg.LogInterval = time.Second
    }
    m := &Manager{
        cfg:       cfg,
        byPath:    make(map[protocol.PathID]*pathObs),
        ipToIfName: make(map[string]string),
    }
    if cfg.EnableQueue {
        m.qo = NewQueueObserver(cfg.QueueSampleInterval)
    }
    return m
}

// Start begins periodic logging; no-ops if disabled.
func (m *Manager) Start(ctx context.Context) {
    if !m.cfg.Enable {
        return
    }
    m.ctx, m.cancel = context.WithCancel(ctx)
    if m.qo != nil {
        m.qo.Start(m.ctx)
    }
    ticker := time.NewTicker(m.cfg.LogInterval)
    go func() {
        defer ticker.Stop()
        for {
            select {
            case <-m.ctx.Done():
                return
            case <-ticker.C:
                m.dump()
            }
        }
    }()
}

// Stop stops the manager.
func (m *Manager) Stop() {
    if m.cancel != nil {
        m.cancel()
    }
}

// OnRecv ingests a new telemetry sample for a path.
func (m *Manager) OnRecv(t Telemetry) {
    if !m.cfg.Enable {
        return
    }
    m.mu.Lock()
    po := m.byPath[t.PathID]
    if po == nil {
        po = &pathObs{}
        m.byPath[t.PathID] = po
    }
    po.last = t
    m.mu.Unlock()
}

// SyncPaths can be used to inform the manager of current paths (optional for observe-only).
func (m *Manager) SyncPaths(ids []protocol.PathID) {
    if !m.cfg.Enable {
        return
    }
    m.mu.Lock()
    for _, id := range ids {
        if _, ok := m.byPath[id]; !ok {
            m.byPath[id] = &pathObs{}
        }
    }
    m.mu.Unlock()
}

// ifaceForIP returns the interface name corresponding to a local IP (cached).
func (m *Manager) ifaceForIP(ipStr string) string {
    if ipStr == "" {
        return ""
    }
    m.ipToIfMu.RLock()
    if ifn, ok := m.ipToIfName[ipStr]; ok {
        m.ipToIfMu.RUnlock()
        return ifn
    }
    m.ipToIfMu.RUnlock()

    ifaces, _ := net.Interfaces()
    for _, ifc := range ifaces {
        addrs, _ := ifc.Addrs()
        for _, a := range addrs {
            var ip net.IP
            switch v := a.(type) {
            case *net.IPNet:
                ip = v.IP
            case *net.IPAddr:
                ip = v.IP
            }
            if ip != nil && ip.String() == ipStr {
                m.ipToIfMu.Lock()
                m.ipToIfName[ipStr] = ifc.Name
                m.ipToIfMu.Unlock()
                return ifc.Name
            }
        }
    }
    return ""
}

func (m *Manager) dump() {
    m.mu.Lock()
    defer m.mu.Unlock()
    // Per-path observation with iface enrichment
    for pid, po := range m.byPath {
        t := po.last
        if t.RecvTime.IsZero() {
            continue
        }
        // One-way delay formatting with sanity bounds
        owdStr := "NA"
        if t.OWDMillis >= 0 && t.OWDMillis < 60000 {
            owdStr = fmt.Sprintf("%.3fms", t.OWDMillis)
        }
        // Enrich with iface queue details
        extra := ""
        if m.qo != nil && t.LocalIP != "" {
            ifName := m.ifaceForIP(t.LocalIP)
            if ifName != "" {
                m.qo.Ensure(ifName)
                if isWiFiIface(ifName) {
                    // Wi?Fi: print iwlwifi HW ring metrics in OBSERVE extras (per-iface)
                    if hw, ok := readIwlTxqMetricsFor(ifName); ok {
                        // include per-snapshot descriptor deltas as additional activity hint
                        var wrD, rdD int64
                        if wr, rd, winSum, ok2 := readIwlTxqWRFor(ifName); ok2 {
                            wifiTxqPrev.mu.Lock()
                            prev, has := wifiTxqPrev.last[ifName]
                            if has && winSum > 0 {
                                // modulo-correct deltas to avoid negatives on wrap
                                wrD = (wr - prev.wr + winSum) % winSum
                                rdD = (rd - prev.rd + winSum) % winSum
                            }
                            // NOTE: do NOT update prev here; we only update once in the global snapshot block
                            wifiTxqPrev.mu.Unlock()
                        }
                        extra = fmt.Sprintf(" iface=%s hwq_active=%d hwq_stopped=%d hwq_occ_pct_avg=%d hwq_occ_pct_max=%d hwq_wr_delta=%d hwq_rd_delta=%d source=iwl_txq", ifName, hw.Active, hw.Stopped, hw.OccAvgPct, hw.OccMaxPct, wrD, rdD)
                    } else {
                        extra = fmt.Sprintf(" iface=%s wifi_hwq=na", ifName)
                    }
                } else {
                    // Non-Wi?Fi: keep qdisc/driver formatting
                    if qs, ok := m.qo.Get(ifName); ok {
                        trend := qs.LastTwentySum - 2*qs.LastTenSum
                        extra = fmt.Sprintf(" iface=%s qdisc=%s qlen=%dp %dB drop=%d over=%d q10=%d q20=%d trend=%d", ifName, qs.Qdisc, qs.BacklogPkts, qs.BacklogBytes, qs.Dropped, qs.Overlimits, qs.LastTenSum, qs.LastTwentySum, trend)
                    } else {
                        extra = fmt.Sprintf(" iface=%s qlen?", ifName)
                    }
                }
            }
        }
        utils.Infof("[AMM/OBSERVE] path %x owd=%s rtt=%v sent=%d retrans=%d lost=%d rcv=%d ts=%s%s",
            pid, owdStr, t.SmoothedRTT, t.SentPkts, t.RetransPkts, t.LostPkts, t.RecvPkts, t.RecvTime.Format(time.RFC3339Nano), extra)
    }

    // Global queue snapshot for tracked interfaces
    if m.qo != nil {
        snap := m.qo.Snapshot()
        nowts := time.Now().Format(time.RFC3339Nano)
        for ifn, qs := range snap {
            if isP2PDev(ifn) {
                // Skip P2P virtual devices to avoid duplicate/confusing Wi?Fi logs
                continue
            }
            if isWiFiIface(ifn) {
                // For Wi?Fi, emit dedicated line and avoid qdisc=noqueue noise
                if hw, ok := readIwlTxqMetricsFor(ifn); ok {
                    // Compute per-snapshot activity delta of HW descriptors
                    var wrD, rdD int64
                    if wr, rd, winSum, ok2 := readIwlTxqWRFor(ifn); ok2 {
                        wifiTxqPrev.mu.Lock()
                        prev, has := wifiTxqPrev.last[ifn]
                        now := time.Now()
                        if has && winSum > 0 {
                            // modulo-correct deltas to avoid negatives on wrap
                            wrD = (wr - prev.wr + winSum) % winSum
                            rdD = (rd - prev.rd + winSum) % winSum
                        }
                        // Update prev here once per iface per dump cycle
                        wifiTxqPrev.last[ifn] = struct{ wr, rd int64; ts time.Time }{wr: wr, rd: rd, ts: now}
                        wifiTxqPrev.mu.Unlock()
                    }
                    // Derived indicators
                    intervalMs := m.cfg.LogInterval.Milliseconds()
                    if intervalMs <= 0 { intervalMs = 1000 }
                    wrRate := int64(0)
                    rdRate := int64(0)
                    if intervalMs > 0 {
                        wrRate = (wrD * 1000) / intervalMs
                        rdRate = (rdD * 1000) / intervalMs
                    }
                    backlogDelta := wrD - rdD
                    if qs.BacklogPkts > 0 {
                        utils.Infof("[WIFI/QUEUE] ts=%s iface=%s hwq_active=%d hwq_stopped=%d hwq_occ_pct_avg=%d hwq_occ_pct_max=%d hwq_occ_pkts=%d hwq_wr_delta=%d hwq_rd_delta=%d hwq_wr_rate=%d hwq_rd_rate=%d hwq_backlog_delta=%d source=iwl_txq", nowts, ifn, hw.Active, hw.Stopped, hw.OccAvgPct, hw.OccMaxPct, qs.BacklogPkts, wrD, rdD, wrRate, rdRate, backlogDelta)
                    } else {
                        utils.Infof("[WIFI/QUEUE] ts=%s iface=%s hwq_active=%d hwq_stopped=%d hwq_occ_pct_avg=%d hwq_occ_pct_max=%d hwq_wr_delta=%d hwq_rd_delta=%d hwq_wr_rate=%d hwq_rd_rate=%d hwq_backlog_delta=%d source=iwl_txq", nowts, ifn, hw.Active, hw.Stopped, hw.OccAvgPct, hw.OccMaxPct, wrD, rdD, wrRate, rdRate, backlogDelta)
                    }
                }
                continue
            }
            trend := qs.LastTwentySum - 2*qs.LastTenSum
            utils.Infof("[AMM/QUEUE] iface=%s qdisc=%s qlen=%dp %dB drop=%d over=%d q10=%d q20=%d trend=%d ts=%s",
                ifn, qs.Qdisc, qs.BacklogPkts, qs.BacklogBytes, qs.Dropped, qs.Overlimits, qs.LastTenSum, qs.LastTwentySum, trend, nowts)
        }
    }
}

// Helper: detect typical Wi?Fi interface names.
func isWiFiIface(name string) bool {
    if name == "" { return false }
    if strings.HasPrefix(name, "wlan") { return true }
    if strings.HasPrefix(name, "wl") { return true } // covers wlp*, wlx*, etc.
    return false
}

// Helper: filter P2P virtual interfaces
func isP2PDev(name string) bool {
    return strings.HasPrefix(name, "p2p-")
}

// WiFiHW holds summarized iwlwifi TX ring metrics.
type WiFiHW struct {
    Active     int
    Stopped    int
    OccAvgPct  int
    OccMaxPct  int
}

// readIwlTxqMetrics parses iwlwifi debugfs trans/tx_queue and summarizes ring occupancy.
// This is best-effort and safe to call frequently.
func readIwlTxqMetricsFor(iface string) (WiFiHW, bool) {
    // Choose the iwlwifi root that matches the iface via iwlmvm/netdev:* mapping
    roots, _ := filepath.Glob("/sys/kernel/debug/iwlwifi/*")
    var txq string
    for _, r := range roots {
        ifname := firstIwlwifiNetdev(r)
        if ifname == iface && ifname != "" {
            txq = filepath.Join(r, "trans", "tx_queue")
            break
        }
    }
    if txq == "" {
        // Fallback: if only one root, use it
        if len(roots) == 1 {
            txq = filepath.Join(roots[0], "trans", "tx_queue")
        }
    }
    if txq == "" {
        return WiFiHW{}, false
    }
    f, err := os.Open(txq)
    if err != nil {
        return WiFiHW{}, false
    }
    defer f.Close()

    scan := bufio.NewScanner(f)
    active, stopped := 0, 0
    sumOcc, sumWin := 0, 0
    maxRatio := 0.0

    for scan.Scan() {
        line := strings.TrimSpace(scan.Text())
        if !strings.HasPrefix(line, "hwq ") {
            continue
        }
        // Parse key=value fields directly from the line
        getInt := func(key string) (int, bool) {
            idx := strings.Index(line, key)
            if idx < 0 { return 0, false }
            i := idx + len(key)
            j := i
            for j < len(line) && line[j] >= '0' && line[j] <= '9' { j++ }
            if j <= i { return 0, false }
            v, err := strconv.Atoi(line[i:j])
            if err != nil { return 0, false }
            return v, true
        }
        used, _ := getInt("used=")
        if used <= 0 { continue }
        active++
        if s, ok := getInt("stopped="); ok && s > 0 { stopped++ }
        rd, _ := getInt("read=")
        wr, _ := getInt("write=")
        win, _ := getInt("n_window=")
        if win > 0 {
            occ := wr - rd
            for occ < 0 { occ += win }
            if occ > win { occ = occ % win }
            sumOcc += occ
            sumWin += win
            ratio := float64(occ) / float64(win)
            if ratio > maxRatio { maxRatio = ratio }
        }
    }
    if sumWin <= 0 && active == 0 {
        return WiFiHW{}, false
    }
    avg := 0
    if sumWin > 0 {
        avg = int(float64(sumOcc)*100/float64(sumWin) + 0.5)
    }
    mx := int(maxRatio*100 + 0.5)
    return WiFiHW{Active: active, Stopped: stopped, OccAvgPct: avg, OccMaxPct: mx}, true
}

// Track last read/write sums per iface to derive activity deltas.
var wifiTxqPrev struct {
    mu   sync.Mutex
    last map[string]struct{ wr, rd int64; ts time.Time }
}

func init() {
    wifiTxqPrev.last = make(map[string]struct{ wr, rd int64; ts time.Time })
}

// readIwlTxqWRFor returns aggregate write/read counters sum across used HW queues.
func readIwlTxqWRFor(iface string) (int64, int64, int64, bool) {
    // Resolve tx_queue path similar to readIwlTxqMetricsFor
    roots, _ := filepath.Glob("/sys/kernel/debug/iwlwifi/*")
    var txq string
    for _, r := range roots {
        ifname := firstIwlwifiNetdev(r)
        if ifname == iface && ifname != "" {
            txq = filepath.Join(r, "trans", "tx_queue")
            break
        }
    }
    if txq == "" {
        if len(roots) == 1 {
            txq = filepath.Join(roots[0], "trans", "tx_queue")
        }
    }
    if txq == "" { return 0, 0, 0, false }
    f, err := os.Open(txq)
    if err != nil { return 0, 0, 0, false }
    defer f.Close()
    var wrSum, rdSum, winSum int64
    scan := bufio.NewScanner(f)
    for scan.Scan() {
        line := strings.TrimSpace(scan.Text())
        if !strings.HasPrefix(line, "hwq ") { continue }
        if strings.Contains(line, "(HCMD)") { continue }
        // parse used
        idx := strings.Index(line, "used=")
        if idx < 0 { continue }
        i := idx + len("used=")
        j := i
        for j < len(line) && line[j] >= '0' && line[j] <= '9' { j++ }
        if j <= i { continue }
        if line[i:j] == "0" { continue }
        // read
        rdv := 0
        if k := strings.Index(line, "read="); k >= 0 {
            ii := k + len("read=")
            jj := ii
            for jj < len(line) && line[jj] >= '0' && line[jj] <= '9' { jj++ }
            if jj > ii {
                if v, err := strconv.Atoi(line[ii:jj]); err == nil { rdv = v }
            }
        }
        wrv := 0
        if k := strings.Index(line, "write="); k >= 0 {
            ii := k + len("write=")
            jj := ii
            for jj < len(line) && line[jj] >= '0' && line[jj] <= '9' { jj++ }
            if jj > ii {
                if v, err := strconv.Atoi(line[ii:jj]); err == nil { wrv = v }
            }
        }
        // n_window
        if k := strings.Index(line, "n_window="); k >= 0 {
            ii := k + len("n_window=")
            jj := ii
            for jj < len(line) && line[jj] >= '0' && line[jj] <= '9' { jj++ }
            if jj > ii {
                if v, err := strconv.Atoi(line[ii:jj]); err == nil { winSum += int64(v) }
            }
        }
        wrSum += int64(wrv)
        rdSum += int64(rdv)
    }
    return wrSum, rdSum, winSum, true
}
