package database

// VersionState represents the state of a pricing version in its lifecycle.
// States form a strict state machine:
//   IN_PROGRESS -> ACTIVE (success)
//   IN_PROGRESS -> FAILED (error)
//   No transitions in or out of ACTIVE/FAILED (terminal states)
type VersionState string

const (
	// VersionStateInProgress: Initial state, data is being ingested
	VersionStateInProgress VersionState = "in_progress"

	// VersionStateActive: Final state after successful ingestion, available for queries
	VersionStateActive VersionState = "active"

	// VersionStateFailed: Terminal state, ingestion failed, version will not be used
	VersionStateFailed VersionState = "failed"
)

// String returns the string representation
func (vs VersionState) String() string {
	return string(vs)
}

// IsTerminal returns true if the state cannot transition further
func (vs VersionState) IsTerminal() bool {
	return vs == VersionStateActive || vs == VersionStateFailed
}

// CanTransitionTo checks if transition from one state to another is valid
func (vs VersionState) CanTransitionTo(next VersionState) bool {
	// Only in_progress can transition to other states
	if vs == VersionStateInProgress {
		return next == VersionStateActive || next == VersionStateFailed
	}
	// Terminal states cannot transition
	return false
}
