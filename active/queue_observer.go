package active

import (
    "bufio"
    "bytes"
    "context"
    "os/exec"
    "regexp"
    "strings"
    "sync"
    "time"
)

// QdiscStats holds minimal queue information parsed from `tc -s qdisc`.
type QdiscStats struct {
    BacklogBytes int64
    BacklogPkts  int64
    Dropped      int64
    Overlimits   int64
    Timestamp    time.Time
    // Moving window sums of backlog packets, inspired by queue_lcc.c
    LastTenSum   int64
    LastTwentySum int64
    Qdisc        string
}

// QueueObserver periodically samples qdisc stats for selected interfaces.
type QueueObserver struct {
    sampleInterval time.Duration

    mu    sync.RWMutex
    stats map[string]QdiscStats // iface -> stats
    hist  map[string][]int64    // iface -> backlog pkts history (most recent last), cap 20
    tracked map[string]struct{} // iface names to sample explicitly

    ctx    context.Context
    cancel context.CancelFunc

    // Optional driver-level provider (e.g., MHI via netlink or file), injected via env
    drvProv driverQueueProvider
}

func NewQueueObserver(sampleInterval time.Duration) *QueueObserver {
    if sampleInterval <= 0 {
        sampleInterval = 300 * time.Millisecond
    }
    qo := &QueueObserver{
        sampleInterval: sampleInterval,
        stats:          make(map[string]QdiscStats),
        hist:           make(map[string][]int64),
        tracked:        make(map[string]struct{}),
    }
    // Initialize optional driver provider from environment (no-op if not configured)
    qo.drvProv = newDriverQueueProviderFromEnv()
    return qo
}

func (q *QueueObserver) Start(ctx context.Context) {
    q.ctx, q.cancel = context.WithCancel(ctx)
    ticker := time.NewTicker(q.sampleInterval)
    go func() {
        defer ticker.Stop()
        for {
            select {
            case <-q.ctx.Done():
                return
            case <-ticker.C:
                q.sampleOnce()
            }
        }
    }()
}

func (q *QueueObserver) Stop() {
    if q.cancel != nil {
        q.cancel()
    }
}

func (q *QueueObserver) Get(iface string) (QdiscStats, bool) {
    q.mu.RLock()
    defer q.mu.RUnlock()
    s, ok := q.stats[iface]
    return s, ok
}

// Snapshot returns a shallow copy of current stats for all tracked interfaces.
func (q *QueueObserver) Snapshot() map[string]QdiscStats {
    q.mu.RLock()
    defer q.mu.RUnlock()
    out := make(map[string]QdiscStats, len(q.stats))
    for k, v := range q.stats {
        out[k] = v
    }
    return out
}

// Ensure adds an interface name to the tracked set for periodic sampling.
func (q *QueueObserver) Ensure(iface string) {
    if iface == "" { return }
    q.mu.Lock()
    q.tracked[iface] = struct{}{}
    q.mu.Unlock()
}

var (
    reBacklog   = regexp.MustCompile(`backlog\s+(\d+)b\s+(\d+)p`)
    reDropOver  = regexp.MustCompile(`dropped\s+(\d+),\s+overlimits\s+(\d+)`)
)

// sampleOnce tries to sample common cellular iface names first, then all ifaces referenced by current mapping.
// Since Manager decides which iface names are relevant, here we simply iterate through a heuristic list.
func (q *QueueObserver) sampleOnce() {
    // First, try driver-level queue provider if configured
    if q.drvProv != nil {
        now := time.Now()
        if m := q.drvProv.Snapshot(); len(m) > 0 {
            q.mu.Lock()
            for ifn, ds := range m {
                // Merge into stats with Qdisc="driver"
                hist := q.hist[ifn]
                hist = append(hist, ds.BacklogPkts)
                if len(hist) > 20 {
                    hist = hist[len(hist)-20:]
                }
                q.hist[ifn] = hist
                var sum10, sum20 int64
                if ds.LastTenSum > 0 || ds.LastTwentySum > 0 {
                    sum10 = ds.LastTenSum
                    sum20 = ds.LastTwentySum
                } else {
                    for i := 0; i < len(hist); i++ {
                        sum20 += hist[i]
                        if i >= len(hist)-10 {
                            sum10 += hist[i]
                        }
                    }
                }
                q.stats[ifn] = QdiscStats{
                    BacklogBytes:  ds.BacklogBytes,
                    BacklogPkts:   ds.BacklogPkts,
                    Dropped:       ds.Dropped,
                    Overlimits:    ds.Overlimits,
                    Timestamp:     now,
                    LastTenSum:    sum10,
                    LastTwentySum: sum20,
                    Qdisc:         "driver",
                }
            }
            q.mu.Unlock()
        }
    }
    // Heuristic interface candidates: prioritize cellular types
    candidates := []string{
        // cellular first
        "wwan0", "wwan1", "rmnet_data0", "rmnet0", "ccmni0", "usb0", "usb1",
        // common wifi/ethernet fallbacks
        "wlan0", "wlp0s20f3", "eth0", "enp0s31f6",
    }
    // Merge in dynamically tracked interfaces (from paths actually in use)
    q.mu.RLock()
    for ifn := range q.tracked {
        found := false
        for _, c := range candidates { if c == ifn { found = true; break } }
        if !found { candidates = append(candidates, ifn) }
    }
    q.mu.RUnlock()
    now := time.Now()
    for _, ifn := range candidates {
        // If we already have a recent driver-level stat for this iface, keep it and skip tc overwrite
        q.mu.RLock()
        if existing, ok := q.stats[ifn]; ok && existing.Qdisc == "driver" {
            q.mu.RUnlock()
            continue
        }
        q.mu.RUnlock()
        stats, ok := readTcStats(ifn)
        if !ok {
            continue
        }
        stats.Timestamp = now
        // update moving windows
        q.mu.Lock()
        hist := q.hist[ifn]
        hist = append(hist, stats.BacklogPkts)
        if len(hist) > 20 {
            hist = hist[len(hist)-20:]
        }
        q.hist[ifn] = hist
        // compute sums
        var sum10, sum20 int64
        for i := 0; i < len(hist); i++ {
            sum20 += hist[i]
            if i >= len(hist)-10 {
                sum10 += hist[i]
            }
        }
        stats.LastTenSum = sum10
        stats.LastTwentySum = sum20
        q.stats[ifn] = stats
        q.mu.Unlock()
    }
}

func readTcStats(iface string) (QdiscStats, bool) {
    cmd := exec.Command("tc", "-s", "qdisc", "show", "dev", iface)
    out, err := cmd.Output()
    if err != nil {
        return QdiscStats{}, false
    }
    // Parse output
    var s QdiscStats
    parsed := false
    var curQdisc string
    scanner := bufio.NewScanner(bytes.NewReader(out))
    for scanner.Scan() {
        line := strings.TrimSpace(scanner.Text())
        if strings.HasPrefix(line, "qdisc ") {
            // e.g., "qdisc fq 8003: root refcnt 2 limit 10000p flows 1024 ..."
            // or   "qdisc noqueue 0: root refcnt 2"
            fields := strings.Fields(line)
            if len(fields) >= 2 {
                curQdisc = fields[1]
                // store last seen qdisc name
                s.Qdisc = curQdisc
            }
        }
        if m := reBacklog.FindStringSubmatch(line); len(m) == 3 {
            // accumulate across multiple child qdiscs (mq, multiq, etc.)
            s.BacklogBytes += parseInt64(m[1])
            s.BacklogPkts += parseInt64(m[2])
            parsed = true
        }
        if m := reDropOver.FindStringSubmatch(line); len(m) == 3 {
            s.Dropped += parseInt64(m[1])
            s.Overlimits += parseInt64(m[2])
            parsed = true
        }
    }
    if !parsed {
        return QdiscStats{}, false
    }
    return s, true
}

func parseInt64(s string) int64 {
    var v int64
    for i := 0; i < len(s); i++ {
        c := s[i]
        if c < '0' || c > '9' {
            break
        }
        v = v*10 + int64(c-'0')
    }
    return v
}
