package pkg

import (
	"os"
	"time"
)

// EventTimeout is the budget for a single cloud-event state transition.
// Healthy daemons publish the event within seconds of a port or config change;
// PTP_EVENT_TIMEOUT overrides the default for slow labs.
func EventTimeout() time.Duration {
	return durationFromEnv("PTP_EVENT_TIMEOUT", TimeoutIn2Minutes)
}

// EventStartupTimeout bounds event subscription and initial-state setup.
// PTP_EVENT_STARTUP_TIMEOUT overrides the default.
func EventStartupTimeout() time.Duration {
	return durationFromEnv("PTP_EVENT_STARTUP_TIMEOUT", TimeoutIn1Minute)
}

func durationFromEnv(name string, fallback time.Duration) time.Duration {
	if value := os.Getenv(name); value != "" {
		if parsed, err := time.ParseDuration(value); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}
