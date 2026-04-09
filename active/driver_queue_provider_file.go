package active

import (
    "bufio"
    "os"
    "regexp"
    "strings"
)

// File-based provider: reads a text file whose path is given by env QUIC_DRIVER_QUEUE_FILE.
// Format: one iface per line, whitespace-separated key=value pairs, e.g.:
//   iface=wwan0 backlog_pkts=12 backlog_bytes=3456 dropped=0 over=0
// Unknown keys are ignored. Missing keys default to 0.
// Lines starting with '#' are comments.

type fileDriverQueueProvider struct{ path string }

func newFileDriverQueueProviderFromEnv() driverQueueProvider {
    path := os.Getenv("QUIC_DRIVER_QUEUE_FILE")
    if path == "" {
        return nil
    }
    return &fileDriverQueueProvider{path: path}
}

var kvRe = regexp.MustCompile(`(^|\s)([a-zA-Z_]+)=([^\s]+)`) // crude but sufficient

func (p *fileDriverQueueProvider) Snapshot() map[string]DriverQueueStats {
    f, err := os.Open(p.path)
    if err != nil {
        return map[string]DriverQueueStats{}
    }
    defer f.Close()
    out := make(map[string]DriverQueueStats)
    s := bufio.NewScanner(f)
    for s.Scan() {
        line := strings.TrimSpace(s.Text())
        if line == "" || strings.HasPrefix(line, "#") {
            continue
        }
        var ifn string
        var st DriverQueueStats
        for _, m := range kvRe.FindAllStringSubmatch(line, -1) {
            key := m[2]
            val := m[3]
            switch key {
            case "iface", "if", "ifname":
                ifn = val
            case "backlog_pkts", "pkts", "qlen", "current_queue":
                st.BacklogPkts = parseInt64(val)
            case "backlog_bytes", "bytes", "byte":
                st.BacklogBytes = parseInt64(val)
            case "dropped", "drop":
                st.Dropped = parseInt64(val)
            case "over", "overlimits":
                st.Overlimits = parseInt64(val)
            case "last_ten":
                st.LastTenSum = parseInt64(val)
            case "last_twenty":
                st.LastTwentySum = parseInt64(val)
            }
        }
        if ifn != "" {
            out[ifn] = st
        }
    }
    return out
}
