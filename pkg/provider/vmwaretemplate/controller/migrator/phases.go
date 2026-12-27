// Package migrator implements the VMware templates provider migrator.
package migrator

// Template-specific phases. Shared phases use the common api.Phase* constants.
const (
	// PhaseCreateTemplate creates the VMTemplate on the destination. The
	// shared executor never runs it, ExecutePhase handles it instead.
	PhaseCreateTemplate = "CreateTemplate"

	// CreateTemplate is the pipeline (UI) step and task name for the
	// template-creation step.
	CreateTemplate = "CreateTemplate"
)
