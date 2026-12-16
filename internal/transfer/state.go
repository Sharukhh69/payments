package transfer

// State represents the current step of a transfer saga.
type State string

const (
	StatePending       State = "pending"
	StatePendingReview State = "pending_review"
	StateFundsHeld     State = "funds_held"
	StateCompleted     State = "completed"
	StateCompensating  State = "compensating"
	StateReversed      State = "reversed"
	StateFailed        State = "failed"
	StateDeclined      State = "declined"
)

var validTransitions = map[State][]State{
	StatePending:       {StateFundsHeld, StatePendingReview, StateDeclined, StateFailed},
	StatePendingReview: {StatePending, StateDeclined},
	StateFundsHeld:     {StateCompleted, StateCompensating},
	StateCompensating:  {StateReversed},
}

// CanTransition reports whether transitioning from -> to is permitted by the
// saga state machine.
func CanTransition(from, to State) bool {
	for _, allowed := range validTransitions[from] {
		if allowed == to {
			return true
		}
	}
	return false
}

// IsTerminal reports whether s is a final saga state.
func IsTerminal(s State) bool {
	return s == StateCompleted || s == StateReversed || s == StateFailed || s == StateDeclined
}
