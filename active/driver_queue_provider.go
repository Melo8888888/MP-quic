package active

// driver_queue_provider.go: Optional provider of driver-level queue stats (e.g., MHI)
// This file defines a minimal interface and an env-driven constructor. A file-based
// implementation is provided in driver_queue_provider_file.go. A genetlink-based
// implementation can be added later without changing QueueObserver.

// DriverQueueStats mirrors QdiscStats fields we need, but is independent of tc parsing.
type DriverQueueStats struct {
    BacklogBytes int64
    BacklogPkts  int64
    Dropped      int64
    Overlimits   int64
    // Optional precomputed sums from driver (if available)
    LastTenSum    int64
    LastTwentySum int64
}

type driverQueueProvider interface {
    // Snapshot returns per-iface driver-level stats. Empty if not available.
    Snapshot() map[string]DriverQueueStats
}

// newDriverQueueProviderFromEnv returns a provider if environment config is present.
// Currently supports file-based provider via QUIC_DRIVER_QUEUE_FILE.
func newDriverQueueProviderFromEnv() driverQueueProvider {
    var provs []driverQueueProvider
    if p := newFileDriverQueueProviderFromEnv(); p != nil { provs = append(provs, p) }
    // Auto-discover iwlwifi debugfs provider when available.
    if p := newIwlwifiDriverQueueProvider(); p != nil { provs = append(provs, p) }
    if len(provs) == 0 {
        return nil
    }
    if len(provs) == 1 {
        return provs[0]
    }
    return &multiDriverQueueProvider{provs: provs}
}
