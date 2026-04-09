package main

import (
    "flag"
    "fmt"
    "io"
    "net/http"
    "time"
    "crypto/tls"
    "os"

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
    // write up to len(p) zeros, using r.chunk as source to avoid allocation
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
    mpm := flag.Bool("mpm", false, "Enable observe-only Active Multipath Manager (logs only)")
    mpmIfaces := flag.String("mpm-ifaces", "", "Comma-separated interface names to monitor queues (e.g., wwan0,rmnet0)")
    flag.Parse()

    if *verbose {
        utils.SetLogLevel(utils.LogLevelDebug)
    } else {
        utils.SetLogLevel(utils.LogLevelInfo)
    }
    utils.SetLogTimeFormat("")

    if *mpm {
        // Enable observe-only manager in the client process
        os.Setenv("QUIC_ACTIVE_OBSERVE", "1")
        if *mpmIfaces != "" {
            os.Setenv("QUIC_ACTIVE_QUEUE_IFACES", *mpmIfaces)
        }
    }

    quicConfig := &quic.Config{ CreatePaths: *mpath }
    rt := &h2quic.RoundTripper{
        QuicConfig:     quicConfig,
        TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
    }
    defer rt.Close()
    client := &http.Client{ Transport: rt }

    d := time.Duration(*seconds) * time.Second
    reader := newTimedZeroReader(d, *chunk)
    req, err := http.NewRequest("POST", *url, io.NopCloser(reader))
    if err != nil {
        panic(err)
    }
    req.Header.Set("Content-Type", "application/octet-stream")

    start := time.Now()
    utils.Infof("POST %s for ~%ds (multipath=%v)", *url, *seconds, *mpath)
    resp, err := client.Do(req)
    if err != nil {
        panic(err)
    }
    // Drain and discard response body to complete the exchange
    io.Copy(io.Discard, resp.Body)
    resp.Body.Close()
    dur := time.Since(start)
    fmt.Printf("Status: %s, duration: %v\n", resp.Status, dur)
}
