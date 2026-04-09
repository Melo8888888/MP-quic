package main

import (
    "crypto/tls"
    "flag"
    "fmt"
    "io"
    "net"
    "net/http"
    "os"
    "strings"
    "time"

    quic "github.com/ZHJBOBO/multipath-quic-go"
    "github.com/ZHJBOBO/multipath-quic-go/h2quic"
    "github.com/ZHJBOBO/multipath-quic-go/internal/utils"
)

type timedZeroReader struct {
    deadline time.Time
    chunk    []byte
}

func newTimedZeroReader(d time.Duration, chunkSize int) *timedZeroReader {
    if chunkSize <= 0 { chunkSize = 64 << 10 }
    return &timedZeroReader{deadline: time.Now().Add(d), chunk: make([]byte, chunkSize)}
}

func (r *timedZeroReader) Read(p []byte) (int, error) {
    if time.Now().After(r.deadline) {
        return 0, io.EOF
    }
    n := len(p)
    if n > len(r.chunk) { n = len(r.chunk) }
    copy(p[:n], r.chunk[:n])
    return n, nil
}

func main() {
    url := flag.String("url", "https://127.0.0.1:6121/demo/echo", "POST destination URL (server must accept body)")
    seconds := flag.Int("seconds", 60, "How long to send data (seconds)")
    mpath := flag.Bool("m", true, "Enable QUIC multipath (CreatePaths)")
    verbose := flag.Bool("v", false, "Verbose logs")
    chunk := flag.Int("chunk", 64<<10, "Chunk size per write (bytes)")

    // Binding options
    bindIface := flag.String("bind-iface", "wwan0", "Bind initial QUIC path to this interface (e.g., wwan0)")
    bindIP := flag.String("bind-ip", "", "Bind initial QUIC path to this local IP (overrides --bind-iface)")
    bindFallback := flag.Bool("bind-fallback", true, "On handshake timeout, retry once without binding (helps when cellular UDP is blocked)")

    // Active Manager observe-only options
    mpm := flag.Bool("mpm", false, "Enable observe-only Active Multipath Manager (logs only)")
    mpmIfaces := flag.String("mpm-ifaces", "", "Comma-separated interface names to monitor queues (e.g., wwan0,rmnet0)")

    // Optional: set SO_MARK on sockets for policy routing without global route changes
    fwmark := flag.Int("fwmark", -1, "Optional SO_MARK value to set on sockets (requires ip rule/fwmark policy)")

    flag.Parse()

    if *verbose {
        utils.SetLogLevel(utils.LogLevelDebug)
    } else {
        utils.SetLogLevel(utils.LogLevelInfo)
    }
    utils.SetLogTimeFormat("")

    // Configure initial binding to cellular (can optionally fallback below)
    boundMode := ""
    if *bindIP != "" {
        os.Setenv("QUIC_BIND_IP", *bindIP)
        os.Unsetenv("QUIC_BIND_IFACE")
        boundMode = "ip=" + *bindIP
        utils.Infof("quic-post-cellular: binding by IP %s", *bindIP)
    } else if *bindIface != "" {
        os.Setenv("QUIC_BIND_IFACE", *bindIface)
        boundMode = "iface=" + *bindIface
        utils.Infof("quic-post-cellular: binding by iface %s", *bindIface)
    }

    if *mpm {
        os.Setenv("QUIC_ACTIVE_OBSERVE", "1")
        // If not explicitly provided, default queue observation to the bound iface
        if *mpmIfaces == "" {
            // If bind-ip is set, try to infer iface for that IP and set it
            if *bindIP != "" {
                ifi := ifaceForIP(*bindIP)
                if ifi != "" {
                    os.Setenv("QUIC_ACTIVE_QUEUE_IFACES", ifi)
                }
            } else if *bindIface != "" {
                os.Setenv("QUIC_ACTIVE_QUEUE_IFACES", *bindIface)
            }
        } else {
            os.Setenv("QUIC_ACTIVE_QUEUE_IFACES", *mpmIfaces)
        }
    }

    // If fwmark is provided, expose via environment for the socket setup path
    if *fwmark >= 0 {
        os.Setenv("QUIC_MARK", fmt.Sprintf("%d", *fwmark))
        utils.Infof("quic-post-cellular: setting SO_MARK=%d (ensure matching 'ip rule fwmark %d ...')", *fwmark, *fwmark)
    }

    // Keep handshake responsive so we fail fast if UDP/QUIC is unreachable
    attempt := func(attemptBind string) error {
        quicConfig := &quic.Config{ CreatePaths: *mpath, HandshakeTimeout: 5 * time.Second }
        rt := &h2quic.RoundTripper{
            QuicConfig:      quicConfig,
            TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
        }
        defer rt.Close()
        client := &http.Client{ Transport: rt, Timeout: time.Duration(*seconds+15) * time.Second }

        d := time.Duration(*seconds) * time.Second
        reader := newTimedZeroReader(d, *chunk)
        req, err := http.NewRequest("POST", *url, io.NopCloser(reader))
        if err != nil { return err }
        req.Header.Set("Content-Type", "application/octet-stream")

        start := time.Now()
        utils.Infof("POST %s for ~%ds (multipath=%v, bind=%s)", *url, *seconds, *mpath, attemptBind)
        resp, err := client.Do(req)
        if err != nil { return err }
        io.Copy(io.Discard, resp.Body)
        _ = resp.Body.Close()
        dur := time.Since(start)
        fmt.Printf("Status: %s, duration: %v\n", resp.Status, dur)
        return nil
    }

    // First attempt with binding (if configured)
    bindSummary := boundMode
    err := attempt(bindSummary)
    if err != nil && *bindFallback && (strings.Contains(err.Error(), "HandshakeTimeout") || strings.Contains(err.Error(), "timeout")) && (boundMode != "") {
        // Clear binding and retry once
        utils.Infof("quic-post-cellular: handshake failed with binding (%v), retrying once without binding...", err)
        os.Unsetenv("QUIC_BIND_IP")
        os.Unsetenv("QUIC_BIND_IFACE")
        bindSummary = ""
        if e2 := attempt("auto"); e2 != nil {
            panic(e2)
        }
        return
    }
    if err != nil {
        panic(err)
    }
}

// ifaceForIP tries to find the interface name which owns the given local IP string.
func ifaceForIP(ipStr string) string {
    ip := net.ParseIP(ipStr)
    if ip == nil { return "" }
    ifs, _ := net.Interfaces()
    for _, ifi := range ifs {
        addrs, _ := ifi.Addrs()
        for _, a := range addrs {
            nip, _, err := net.ParseCIDR(a.String())
            if err != nil { continue }
            if nip.Equal(ip) { return ifi.Name }
        }
    }
    return ""
}
