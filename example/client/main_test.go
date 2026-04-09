package main

import (
	"bytes"
	"crypto/tls"
	"flag"
	"io"
	"log"
	"net/http"
	"os"
	"sync"

	quic "github.com/ZHJBOBO/multipath-quic-go"
	"github.com/ZHJBOBO/multipath-quic-go/h2quic"
	"github.com/ZHJBOBO/multipath-quic-go/internal/utils"
)

func main() {
	verbose := flag.Bool("v", false, "verbose logging")
	multipath := flag.Bool("m", true, "enable multipath (default true for dual Wi-Fi + 5G)")
	output := flag.String("o", "", "logging output file")
	flag.Parse()

	// 默认 URL：你的 MP-QUIC 服务器（HTTP/2 over QUIC）
	urls := []string{"https://10.129.232.39:4242/test"}  // GET /test 端点（假设服务器支持）

	if *verbose {
		utils.SetLogLevel(utils.LogLevelDebug)
	} else {
		utils.SetLogLevel(utils.LogLevelInfo)
	}
	utils.SetLogTimeFormat("")

	if *output != "" {
		logfile, err := os.Create(*output)
		if err != nil {
			panic(err)
		}
		defer logfile.Close()
		log.SetOutput(logfile)
	}

	
	quicConfig := &quic.Config{
		CreatePaths: *multipath,
		TLSConfig: &tls.Config{
			InsecureSkipVerify: true,  
			NextProtos:         []string{"h2", "hq-interop"},  // HTTP/2 over QUIC ALPN
		},
	}

	
	hclient := &http.Client{
		Transport: &h2quic.RoundTripper{
			QuicConfig:    quicConfig,
			TLSConfig:     quicConfig.TLSConfig,  // 共享 TLS
			DisableSessionResumption: true,  // 实验简化
		},
	}

	var wg sync.WaitGroup
	wg.Add(len(urls))
	for _, addr := range urls {
		utils.Infof("GET %s (MP-QUIC dual path test)", addr)
		go func(addr string) {
			defer wg.Done()
			rsp, err := hclient.Get(addr)
			if err != nil {
				log.Printf("Request failed for %s: %v", addr, err)
				return
			}
			defer rsp.Body.Close()
			utils.Infof("Response for %s: Status %d, Headers %#v", addr, rsp.StatusCode, rsp.Header)

			body := &bytes.Buffer{}
			_, err = io.Copy(body, rsp.Body)
			if err != nil {
				log.Printf("Body read failed: %v", err)
				return
			}
			utils.Infof("Response Body: %s", body.Bytes())
			log.Printf("MP-QUIC test complete: %d bytes received", body.Len())
		}(addr)
	}
	wg.Wait()
	log.Println("All requests done (check tcpdump for dual path traffic)")
}
