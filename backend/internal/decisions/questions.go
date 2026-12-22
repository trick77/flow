package decisions

import "github.com/trick77/flow/internal/decide"

// openDecision is the question; its name is also the task its calls are metered under.
var openDecision = decide.Question{Name: "open_decision",
	Instructions: "The text is a coding agent's final reply at the end of its turn. Does it leave a " +
		"decision to the owner: a question, options to choose from, or a step that waits for the owner's word?"}

// threshold is the probability from which a reply counts as asking the owner. High on purpose: an undecided answer
// would call the owner for nothing, while a missed one still shows as a session at rest.
const threshold = 0.8
