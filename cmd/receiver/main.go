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
)

const defaultBufferSize = 4096

func main() {
	serverAddr := flag.String("addr", "123.56.254.178:4242", "server address:port")
	multipath := flag.Bool("mp", true, "enable multipath")
	outputDir := flag.String("out", "/tmp/recv_test", "output directory")
	flag.Parse()

	quicConfig := &quic.Config{
		CreatePaths: *multipath,
		IdleTimeout: 60 * time.Second,
	}

	fmt.Printf("[Receiver] Connecting to %s (multipath=%v)\n", *serverAddr, *multipath)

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

			fmt.Printf("\r[Receiver] %.1f%% (%d/%d) | %.2f Mbps      ",
				progress, receivedBytes, totalSize, throughput)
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
	time.Sleep(2 * time.Second)
}
