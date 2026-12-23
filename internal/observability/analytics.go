package analytics

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/storage"
)

// Event represents an analytics event.
type Event struct {
	Name       string                 `json:"name"`
	Timestamp  time.Time              `json:"timestamp"`
	SessionID  string                 `json:"session_id,omitempty"`
	Properties map[string]interface{} `json:"properties,omitempty"`
}

func analyticsDir() string {
	return filepath.Join(storage.StateDir(), "analytics")
}

// LogEvent logs an analytics event.
func LogEvent(name, sessionID string, properties map[string]interface{}) {
	event := Event{
		Name:       name,
		Timestamp:  time.Now(),
		SessionID:  sessionID,
		Properties: properties,
	}
	_ = os.MkdirAll(analyticsDir(), 0o750)
	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(analyticsDir(), "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.Write(data)
	_, _ = f.WriteString("\n")
}
