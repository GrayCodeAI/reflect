// prompt_queue.go — Queue prompts for later processing.
//
// Allows users to queue multiple prompts that will be processed
// sequentially without manual intervention.

package tool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/GrayCodeAI/reflect/internal/filelock"
	"github.com/GrayCodeAI/reflect/internal/safewrite"
	"github.com/GrayCodeAI/reflect/internal/storage"
)

// PromptQueueItem represents a queued prompt to be processed.
type PromptQueueItem struct {
	ID        string `json:"id,omitempty"`         // Unique identifier (timestamp-based)
	Prompt    string `json:"prompt,omitempty"`     // The prompt text
	Subject   string `json:"subject,omitempty"`    // Optional short subject line
	CreatedAt string `json:"created_at,omitempty"` // ISO timestamp
}

// PromptQueueState holds persisted queue data.
type PromptQueueState struct {
	Items []PromptQueueItem `json:"items,omitempty"`
}

// queueStatePath returns the path to the prompt queue of the current project. A
// prompt queued for one project must not reach the agent in another.
func queueStatePath() string {
	return filepath.Join(storage.ProjectStateDir(""), "prompt_queue.json")
}

// LoadPromptQueue reads the queue. A missing or malformed file is an empty queue.
func LoadPromptQueue() *PromptQueueState {
	data, err := os.ReadFile(queueStatePath())
	if err != nil {
		return &PromptQueueState{}
	}
	state := &PromptQueueState{}
	if err := json.Unmarshal(data, state); err != nil {
		return &PromptQueueState{}
	}
	return state
}

// SavePromptQueue replaces the queue. To change it, use updatePromptQueue.
func SavePromptQueue(state *PromptQueueState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return safewrite.WriteFile(queueStatePath(), data)
}

// updatePromptQueue changes the queue under a lock that every Reflect process
// takes, so that no prompt is lost or taken twice.
func updatePromptQueue(change func(*PromptQueueState)) error {
	unlock, err := filelock.Lock(queueStatePath() + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	state := LoadPromptQueue()
	change(state)
	return SavePromptQueue(state)
}

// EnqueuePrompt adds a prompt to the queue.
func EnqueuePrompt(prompt, subject string) error {
	return updatePromptQueue(func(state *PromptQueueState) {
		state.Items = append(state.Items, NewPromptQueueItem(prompt, subject))
	})
}

// NewPromptQueueItem creates a new queue item with an ID.
func NewPromptQueueItem(prompt, subject string) PromptQueueItem {
	return PromptQueueItem{
		ID:        generateQueueItemID(),
		Prompt:    prompt,
		Subject:   subject,
		CreatedAt: formatQueueTime(),
	}
}

// generateQueueItemID creates a unique ID based on timestamp.
func generateQueueItemID() string {
	return time.Now().Format("20060102-150405.000")
}

// formatQueueTime returns current time in ISO format for queue IDs.
func formatQueueTime() string {
	return time.Now().Format(time.RFC3339)
}

// DequeuePrompt removes and returns the first item from the queue.
func DequeuePrompt() (*PromptQueueItem, error) {
	if LoadPromptQueue().Count() == 0 {
		return nil, nil
	}
	var item *PromptQueueItem
	err := updatePromptQueue(func(state *PromptQueueState) {
		if len(state.Items) > 0 {
			item, state.Items = &state.Items[0], state.Items[1:]
		}
	})
	if err != nil {
		return nil, err // still queued, so running it now would run it twice
	}
	return item, nil
}

// ClearPromptQueue removes all items from the queue.
func ClearPromptQueue() error {
	return updatePromptQueue(func(state *PromptQueueState) { state.Items = nil })
}

// GetPromptQueue returns the current queue items.
func GetPromptQueue() []PromptQueueItem {
	return LoadPromptQueue().Items
}

// RemovePromptFromQueue removes a specific item by index.
func RemovePromptFromQueue(index int) error {
	return updatePromptQueue(func(state *PromptQueueState) {
		if index >= 0 && index < len(state.Items) {
			state.Items = append(state.Items[:index], state.Items[index+1:]...)
		}
	})
}

// Count returns the number of items in the queue.
func (s *PromptQueueState) Count() int {
	return len(s.Items)
}
