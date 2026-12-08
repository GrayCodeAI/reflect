package engine

// MagicCommand represents a REPL magic command (prefixed with %).
type MagicCommand struct {
	Name        string
	Description string
	Handler     func(session *Session, args string) string
}
