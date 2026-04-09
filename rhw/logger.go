package rhw

import (
	"fmt"
	"os"
	"time"
)

type Logger struct {
	file    *os.File
	startT  time.Time
	monitor *Monitor
	stopCh  chan struct{}
}

func NewLogger(monitor *Monitor, filePath string) (*Logger, error) {
	f, err := os.Create(filePath)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(f, "timestamp_ms,rhw_bps,rhw_mbps,rtarget_bps,rtarget_mbps,is_degrading,event\n")
	return &Logger{
		file:    f,
		startT:  time.Now(),
		monitor: monitor,
		stopCh:  make(chan struct{}),
	}, nil
}

func (l *Logger) Start(interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-l.stopCh:
				return
			case <-ticker.C:
				l.writeRow("")
			}
		}
	}()
}

func (l *Logger) LogEvent(evt RhwEvent) {
	l.writeRow(evt.Type.String())
}

func (l *Logger) writeRow(event string) {
	rhw := l.monitor.GetRhw()
	rt := l.monitor.GetRTarget()
	deg := l.monitor.IsDegrading()
	ts := time.Since(l.startT).Milliseconds()

	fmt.Fprintf(l.file, "%d,%.0f,%.2f,%.0f,%.2f,%v,%s\n",
		ts, rhw, rhw/1e6*8, rt, rt/1e6*8, deg, event)
}

func (l *Logger) Stop() {
	close(l.stopCh)
	l.file.Close()
}
