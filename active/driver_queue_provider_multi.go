package active

// multiDriverQueueProvider merges multiple providers.
type multiDriverQueueProvider struct{ provs []driverQueueProvider }

func (m *multiDriverQueueProvider) Snapshot() map[string]DriverQueueStats {
    out := make(map[string]DriverQueueStats)
    for _, p := range m.provs {
        if p == nil { continue }
        snap := p.Snapshot()
        for ifn, st := range snap {
            if ex, ok := out[ifn]; ok {
                // Prefer the one with larger backlog_pkts as a crude signal of activity
                if st.BacklogPkts > ex.BacklogPkts {
                    out[ifn] = st
                }
            } else {
                out[ifn] = st
            }
        }
    }
    return out
}
