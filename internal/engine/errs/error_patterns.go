package errs

import (
	"time"
)

type ErrorPattern struct {
	Trigger    string    `json:"trigger"`
	RootCause  string    `json:"root_cause"`
	Resolution string    `json:"resolution"`
	HitCount   int       `json:"hit_count"`
	LastSeen   time.Time `json:"last_seen"`
}
