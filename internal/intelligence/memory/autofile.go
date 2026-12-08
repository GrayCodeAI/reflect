package memory

import (
	"time"
)

// AutoFileEntry is a single discovered pattern for the auto-written MEMORY.md.
type AutoFileEntry struct {
	Category  string    `json:"category"`
	Pattern   string    `json:"pattern"`
	Detail    string    `json:"detail"`
	Source    string    `json:"source"` // "user", "agent", "auto"
	CreatedAt time.Time `json:"created_at"`
	Hits      int       `json:"hits"` // how many times this was confirmed
}
