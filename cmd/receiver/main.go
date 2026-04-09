package main

import (
	"crypto/tls"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	quic "github.com/ZHJBOBO/multipath-quic-go"
	"github.com/ZHJBOBO/multipath-quic-go/rhw"
)

const defaultBufferSize = 4096

func main() {
	serverAddr := flag.String("addr", "123.56.254.178:4242", "server address:port")
	multipath := flag.Bool("mp", true, "enable multipath")
	outputDir := flag.String("out", "/tmp/recv_test", "output directory")
	wifiIface := flag.String("wifi", "wlp0s20f3", "WiFi interface name")
	cellIface := flag.String("cell", "wwan0", "cellular interface name")
	enableRhw := flag.Bool("rhw", true, "enable R_hw monitoring")
	enableRD := flag.Bool("rd", false, "enable receiver-driven path switching")
	schedulerType := flag.String("scheduler", "", "scheduler: rr, minrtt, blest, ecf, xlink, mams, rd")
	flag.Parse()

	sched := *schedulerType
	if *enableRD && sched == "" {
		sched = "rd"
	}
	if sched == "rd" {
		os.Setenv("QUIC_RD_ENABLED", "1")
	}

	quicConfig := &quic.Config{
		CreatePaths:    *multipath,
		ReceiverDriven: sched == "rd",
		Scheduler:      sched,
		IdleTimeout:    60 * time.Second,
	}

	fmt.Printf("[Receiver] Connecting to %s (multipath=%v, scheduler=%s)\n", *serverAddr, *multipath, sched)

	// --- R_hw Monitor Setup ---
	var rhwMon *rhw.Monitor
	var rhwLog *rhw.Logger

	if *enableRhw {
		rhwCfg := rhw.DefaultConfig()
		rhwCfg.WifiIface = *wifiIface
		rhwCfg.CellularIface = *cellIface
		rhwMon = rhw.NewMonitor(rhwCfg)

		os.MkdirAll(*outputDir, 0755)
		logPath := *outputDir + "/rhw_log.csv"
		var err error
		rhwLog, err = rhw.NewLogger(rhwMon, logPath)
		if err != nil {
			log.Printf("[Receiver] Warning: cannot create R_hw log: %v", err)
		}

		rhwMon.OnEvent(func(evt rhw.RhwEvent) {
			switch evt.Type {
			case rhw.EventDegrading:
				fmt.Printf("\n[R_hw] *** WiFi DEGRADING *** R_hw=%.2f Mbps, R_target=%.2f Mbps (%.1f%%)\n",
					evt.Rhw*8/1e6, evt.RTarget*8/1e6, evt.DeltaPct)
			case rhw.EventRecovered:
				fmt.Printf("\n[R_hw] WiFi RECOVERED. R_hw=%.2f Mbps, R_target=%.2f Mbps\n",
					evt.Rhw*8/1e6, evt.RTarget*8/1e6)
			}
			if rhwLog != nil {
				rhwLog.LogEvent(evt)
			}
		})

		if err := rhwMon.Start(); err != nil {
			log.Printf("[Receiver] Warning: R_hw monitor failed to start: %v", err)
		} else {
			fmt.Printf("[R_hw] Monitor started (wifi=%s, cell=%s, interval=%v)\n",
				*wifiIface, *cellIface, rhwCfg.SampleInterval)
			if rhwLog != nil {
				rhwLog.Start(200 * time.Millisecond)
			}
		}
	}

	// --- QUIC Connection ---
	tlsConf := &tls.Config{InsecureSkipVerify: true}
	sess, err := quic.DialAddr(*serverAddr, tlsConf, quicConfig)
	if err != nil {
		log.Fatalf("Failed to dial: %v", err)
	}
	fmt.Printf("[Receiver] Session established with %s\n", sess.RemoteAddr())

	stream, err := sess.OpenStream()
	if err != nil {
		log.Fatalf("Failed to open stream: %v", err)
	}
	defer stream.Close()

	stream.Write([]byte("DOWNLOAD"))

	sizeBuf := make([]byte, 20)
	_, err = io.ReadFull(stream, sizeBuf)
	if err != nil {
		log.Fatalf("Failed to read size: %v", err)
	}
	totalSize, _ := strconv.ParseInt(strings.TrimLeft(string(sizeBuf), "0"), 10, 64)
	if totalSize == 0 {
		totalSize, _ = strconv.ParseInt(string(sizeBuf), 10, 64)
	}
	fmt.Printf("[Receiver] Expecting %d bytes (%.2f MB)\n", totalSize, float64(totalSize)/1024/1024)

	os.MkdirAll(*outputDir, 0755)
	outFile, err := os.Create(*outputDir + "/received_data.bin")
	if err != nil {
		log.Fatalf("Failed to create output file: %v", err)
	}
	defer outFile.Close()

	buf := make([]byte, defaultBufferSize)
	var receivedBytes int64
	start := time.Now()
	lastReport := start

	for receivedBytes < totalSize {
		remaining := totalSize - receivedBytes
		readSize := int64(defaultBufferSize)
		if remaining < readSize {
			readSize = remaining
		}

		n, err := stream.Read(buf[:readSize])
		if n > 0 {
			outFile.Write(buf[:n])
			receivedBytes += int64(n)
		}

		now := time.Now()
		if now.Sub(lastReport) >= time.Second {
			elapsed := now.Sub(start)
			throughput := float64(receivedBytes) * 8 / elapsed.Seconds() / 1e6
			progress := float64(receivedBytes) / float64(totalSize) * 100

			rhwStr := ""
			if rhwMon != nil {
				rhwVal := rhwMon.GetRhw() * 8 / 1e6
				rtVal := rhwMon.GetRTarget() * 8 / 1e6
				deg := ""
				if rhwMon.IsDegrading() {
					deg = " [!DEGRADING]"
				}
				rhwStr = fmt.Sprintf(" | R_hw=%.1f R_t=%.1f Mbps%s", rhwVal, rtVal, deg)
			}

			fmt.Printf("\r[Receiver] %.1f%% (%d/%d) | %.2f Mbps%s      ",
				progress, receivedBytes, totalSize, throughput, rhwStr)
			lastReport = now
		}

		if err == io.EOF {
			break
		}
		if err != nil {
			fmt.Printf("\n[Receiver] Read error: %v\n", err)
			break
		}
	}

	elapsed := time.Since(start)
	throughput := float64(receivedBytes) * 8 / elapsed.Seconds() / 1e6

	fmt.Printf("\n[Receiver] Done. Received %d bytes in %v (%.2f Mbps)\n", receivedBytes, elapsed, throughput)

	if rhwMon != nil {
		rhwMon.Stop()
	}
	if rhwLog != nil {
		rhwLog.Stop()
		fmt.Printf("[R_hw] Log saved to %s/rhw_log.csv\n", *outputDir)
	}

	time.Sleep(2 * time.Second)
}
