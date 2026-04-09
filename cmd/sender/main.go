package main

import (
	"crypto/rand"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	quic "github.com/ZHJBOBO/multipath-quic-go"
	"github.com/ZHJBOBO/multipath-quic-go/example/sample/utils"
)

const (
	defaultPort       = "4242"
	defaultBufferSize = 4096
)

func main() {
	listenAddr := flag.String("addr", "0.0.0.0", "listen address")
	port := flag.String("port", defaultPort, "listen port")
	filePath := flag.String("file", "", "file to send (if empty, sends random data)")
	dataSize := flag.Int64("size", 10*1024*1024, "random data size in bytes (default 10MB)")
	multipath := flag.Bool("mp", true, "enable multipath")
	enableRD := flag.Bool("rd", false, "enable receiver-driven path switching")
	schedulerType := flag.String("scheduler", "", "scheduler: rr, minrtt, blest, ecf, xlink, mams, rd")
	flag.Parse()

	addr := *listenAddr + ":" + *port

	sched := *schedulerType
	if *enableRD && sched == "" {
		sched = "rd"
		os.Setenv("QUIC_RD_ENABLED", "1")
	}

	quicConfig := &quic.Config{
		CreatePaths:    *multipath,
		ReceiverDriven: sched == "rd",
		Scheduler:      sched,
		IdleTimeout:    60 * time.Second,
	}

	fmt.Printf("[Sender] Listening on %s (multipath=%v, scheduler=%s)\n", addr, *multipath, sched)
	listener, err := quic.ListenAddr(addr, utils.GenerateTLSConfig(), quicConfig)
	if err != nil {
		log.Fatalf("Failed to listen: %v", err)
	}

	fmt.Println("[Sender] Waiting for receiver connection...")
	for {
		sess, err := listener.Accept()
		if err != nil {
			fmt.Printf("[Sender] Accept error: %v\n", err)
			continue
		}
		fmt.Printf("[Sender] New session from %s\n", sess.RemoteAddr())
		go handleSession(sess, *filePath, *dataSize)
	}
}

func handleSession(sess quic.Session, filePath string, dataSize int64) {
	stream, err := sess.AcceptStream()
	if err != nil {
		fmt.Printf("[Sender] AcceptStream error: %v\n", err)
		return
	}
	defer stream.Close()

	cmdBuf := make([]byte, 64)
	n, err := stream.Read(cmdBuf)
	if err != nil {
		fmt.Printf("[Sender] Read command error: %v\n", err)
		return
	}
	cmd := string(cmdBuf[:n])
	fmt.Printf("[Sender] Received command: %s\n", cmd)

	var reader io.Reader
	var totalSize int64

	if filePath != "" {
		file, err := os.Open(filePath)
		if err != nil {
			fmt.Printf("[Sender] Cannot open file %s: %v\n", filePath, err)
			return
		}
		defer file.Close()
		info, _ := file.Stat()
		totalSize = info.Size()
		reader = file
	} else {
		totalSize = dataSize
		reader = io.LimitReader(rand.Reader, totalSize)
	}

	sizeStr := fmt.Sprintf("%020d", totalSize)
	stream.Write([]byte(sizeStr))
	fmt.Printf("[Sender] Sending %d bytes...\n", totalSize)

	buf := make([]byte, defaultBufferSize)
	var sentBytes int64
	start := time.Now()

	for {
		nr, rerr := reader.Read(buf)
		if nr > 0 {
			written, werr := stream.Write(buf[:nr])
			sentBytes += int64(written)
			if werr != nil {
				fmt.Printf("[Sender] Write error: %v\n", werr)
				break
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			fmt.Printf("[Sender] Read error: %v\n", rerr)
			break
		}
	}

	elapsed := time.Since(start)
	throughput := float64(sentBytes) * 8 / elapsed.Seconds() / 1e6

	fmt.Printf("[Sender] Done. Sent %d bytes in %v (%.2f Mbps)\n", sentBytes, elapsed, throughput)
	time.Sleep(2 * time.Second)
}
