package schedule

import (
	"fmt"
	"time"
)

// Item represents an in-conversation scheduled reminder or task.
type Item struct {
	ID        string     `json:"id"`
	Prompt    string     `json:"prompt"`
	DueAt     time.Time  `json:"due_at"`
	Interval  string     `json:"interval,omitempty"`
	Recurring bool       `json:"recurring"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	LastDueAt *time.Time `json:"last_due_at,omitempty"`
	Deleted   bool       `json:"deleted"`
}

// Message renders the reminder text delivered to the conversation.
func (item Item) Message() string {
	return fmt.Sprintf("[Scheduled Reminder: %s]\n%s", item.ID, item.Prompt)
}
