package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

var logMu sync.Mutex

func logf(level, format string, args ...any) {
	logMu.Lock()
	defer logMu.Unlock()
	ts := time.Now().Format("2006-01-02 15:04:05")
	msg := fmt.Sprintf(format, args...)
	fmt.Fprintf(os.Stderr, "[%s] [xai-smart-router] [%s] %s\n", ts, level, msg)
}

func logInfo(format string, args ...any)  { logf("info", format, args...) }
func logWarn(format string, args ...any)  { logf("warn", format, args...) }
func logDebug(format string, args ...any) { logf("debug", format, args...) }
