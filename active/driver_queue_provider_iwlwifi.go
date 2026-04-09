package active

import (
    "bufio"
    "os"
    "path/filepath"
    "regexp"
    "strings"
)

// iwlwifi provider: reads debugfs trans/tx_queue and derives a backlog proxy.
// It attempts to associate the PCI device with a netdev name by inspecting
// /sys/kernel/debug/iwlwifi/*/iwlmvm entries named "netdev:<ifname>".
// BacklogPkts is the sum of descriptor occupancy across active HW queues.
// BacklogBytes is a coarse estimate (occ_pkts * 1500). Drop/Over not provided.
type iwlwifiDriverQueueProvider struct{
    roots []string // e.g., /sys/kernel/debug/iwlwifi/0000:00:14.3
}

func newIwlwifiDriverQueueProvider() driverQueueProvider {
    roots, _ := filepath.Glob("/sys/kernel/debug/iwlwifi/*")
    if len(roots) == 0 { return nil }
    return &iwlwifiDriverQueueProvider{roots: roots}
}

var (
    reHWQ   = regexp.MustCompile(`^hwq\s+([0-9]+):\s+(.*)$`)
    reField = regexp.MustCompile(`([a-z_]+)=([0-9]+)`) // used,stopped,read,write,n_window
)

func (p *iwlwifiDriverQueueProvider) Snapshot() map[string]DriverQueueStats {
    out := make(map[string]DriverQueueStats)
    for _, root := range p.roots {
        // infer iface name via iwlmvm/netdev:* entries
        ifname := firstIwlwifiNetdev(root)
        if ifname == "" { continue }
        txqPath := filepath.Join(root, "trans", "tx_queue")
        f, err := os.Open(txqPath)
        if err != nil { continue }
        var occSum int64
        s := bufio.NewScanner(f)
        for s.Scan() {
            line := strings.TrimSpace(s.Text())
            // skip host command queue lines
            if strings.Contains(line, "(HCMD)") { continue }
            m := reHWQ.FindStringSubmatch(line)
            if len(m) != 2 { continue }
            // parse key=val fields
            fields := map[string]int64{}
            for _, kv := range reField.FindAllStringSubmatch(m[1]+" "+m[2], -1) {
                // kv[1]=key, kv[2]=val
                fields[kv[1]] = parseInt64(kv[2])
            }
            if fields["used"] == 0 { continue }
            rd, wr, win := fields["read"], fields["write"], fields["n_window"]
            if win <= 0 { continue }
            occ := wr - rd
            for occ < 0 { occ += win }
            if occ > win { occ = occ % win }
            occSum += occ
        }
        f.Close()
        // publish if we have a reading
        if occSum >= 0 {
            out[ifname] = DriverQueueStats{
                BacklogPkts:  occSum,
                BacklogBytes: occSum * 1500, // coarse approximation
            }
        }
    }
    return out
}

func firstIwlwifiNetdev(root string) string {
    // Try iwlmvm directory for netdev:* symlinks
    dir := filepath.Join(root, "iwlmvm")
    entries, err := os.ReadDir(dir)
    if err == nil {
        for _, e := range entries {
            name := e.Name()
            if strings.HasPrefix(name, "netdev:") {
                return strings.TrimPrefix(name, "netdev:")
            }
        }
    }
    // Fallback to ieee80211 view (less direct)
    globs, _ := filepath.Glob("/sys/kernel/debug/ieee80211/phy*/netdev:*")
    for _, p := range globs {
        // accept first hit
        base := filepath.Base(p)
        if strings.HasPrefix(base, "netdev:") {
            return strings.TrimPrefix(base, "netdev:")
        }
    }
    return ""
}
