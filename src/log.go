// log.go
package main

import (
	"fmt"
	"os"
	"time"
)

var debugLogs = os.Getenv("DEBUG_LOGS") == "true"

func debugf(format string, args ...any) {
	if debugLogs {
		logf("[DEBUG] "+format, args...)
	}
}

func logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[%s] %s\n", time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), fmt.Sprintf(format, args...))
}
