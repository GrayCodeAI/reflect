package engine

// TeachPromptAugment returns a system prompt addition that instructs the agent
// to explain its reasoning at the given depth level.
func TeachPromptAugment(depth int) string {
	switch depth {
	case 1:
		return "Before each action, state what you're about to do in one sentence."
	case 3:
		return "Before each action, explain your reasoning process: what you considered, " +
			"why you chose this approach, and what alternatives you rejected."
	default: // depth 2 is the default
		return "Before each action, explain what you're doing and why (2-3 sentences)."
	}
}
