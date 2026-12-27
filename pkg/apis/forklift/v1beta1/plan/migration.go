package plan

import (
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	libitr "github.com/kubev2v/forklift/pkg/lib/itinerary"
	"k8s.io/apimachinery/pkg/types"
)

// Error.
type Error struct {
	Phase   string   `json:"phase"`
	Reasons []string `json:"reasons"`
}

// Add appends reasons. If a reason is already present, it is moved to the end
// so a re-added terminal cause stays last (planFailedMessage uses the last
// reason as the stopping cause).
func (e *Error) Add(reason ...string) {
	for _, r := range reason {
		for i, existing := range e.Reasons {
			if existing == r {
				e.Reasons = append(e.Reasons[:i], e.Reasons[i+1:]...)
				break
			}
		}
		e.Reasons = append(e.Reasons, r)
	}
}

// Warning.
type Warning struct {
	Phase   string   `json:"phase"`
	Reasons []string `json:"reasons"`
}

// Add.
func (e *Warning) Add(reason ...string) {
	find := func(reason string) (found bool) {
		for _, r := range e.Reasons {
			if r == reason {
				found = true
				break
			}
		}
		return
	}
	for _, r := range reason {
		if !find(r) {
			e.Reasons = append(e.Reasons, r)
		}
	}
}

// Migration status.
type MigrationStatus struct {
	Timed `json:",inline,omitempty"`
	// History
	History []Snapshot `json:"history,omitempty"`
	// VM status
	VMs []*VMStatus `json:"vms,omitempty"`
}

// The active snapshot.
// This is the last snapshot in the history.
func (r *MigrationStatus) ActiveSnapshot() *Snapshot {
	if len(r.History) > 0 {
		return &r.History[len(r.History)-1]
	}

	return &Snapshot{}
}

// Find snapshot for migration by UID.
func (r *MigrationStatus) SnapshotWithMigration(uid types.UID) (found bool, snapshot *Snapshot) {
	for i := range r.History {
		sn := &r.History[i]
		if sn.Migration.UID == uid {
			snapshot = sn
			found = true
		}
	}

	return
}

// Add new snapshot.
func (r *MigrationStatus) NewSnapshot(snapshot Snapshot) {
	r.History = append(r.History, snapshot)
}

// Find a VM status.
func (r *MigrationStatus) FindVM(ref ref.Ref) (v *VMStatus, found bool) {
	for _, vm := range r.VMs {
		if vm.ID != "" && vm.ID == ref.ID {
			found = true
			v = vm
			return
		}
	}
	// Fallback: match by Name when the status VM has no ID
	for _, vm := range r.VMs {
		if vm.ID == "" && vm.Name != "" && vm.Name == ref.Name {
			found = true
			v = vm
			return
		}
	}

	return
}

// Pipeline step.
type Step struct {
	Task `json:",inline"`
	// Nested tasks.
	Tasks []*Task `json:"tasks,omitempty"`
}

// Find task by name.
func (r *Step) FindTask(name string) (task *Task, found bool) {
	for _, task = range r.Tasks {
		if task.Name == name {
			found = true
			break
		}
	}

	return
}

// Reflect task progress and errors.
func (r *Step) ReflectTasks() {
	tasksStarted := 0
	tasksCompleted := 0
	completed := int64(0)
	for _, task := range r.Tasks {
		if task.MarkedStarted() {
			tasksStarted++
		}
		if task.MarkedCompleted() {
			tasksCompleted++
		}
		completed += task.Progress.Completed
		if task.Error != nil {
			r.AddError(task.Error.Reasons...)
		}
	}
	r.Progress.Completed = completed
	if tasksStarted > 0 {
		r.MarkStarted()
	}
	if tasksCompleted == len(r.Tasks) {
		r.MarkCompleted()
	}
}

// Migration task.
type Task struct {
	Timed `json:",inline"`
	// Name.
	Name string `json:"name"`
	// Name
	Description string `json:"description,omitempty"`
	// Phase
	Phase string `json:"phase,omitempty"`
	// Reason
	Reason string `json:"reason,omitempty"`
	// Progress.
	Progress libitr.Progress `json:"progress"`
	// Annotations.
	Annotations map[string]string `json:"annotations,omitempty"`
	// Error.
	Error *Error `json:"error,omitempty"`
	// Warning.
	Warning *Warning `json:"warning,omitempty"`
}

// Add an error.
func (r *Task) AddError(reason ...string) {
	if r.Error == nil {
		r.Error = &Error{Phase: r.Phase}
	}
	r.Error.Add(reason...)
}

// Return whether the task has an error.
func (r *Task) HasError() bool {
	return r.Error != nil
}

// Add a warning.
func (r *Task) AddWarning(reason ...string) {
	if r.Warning == nil {
		r.Warning = &Warning{Phase: r.Phase}
	}
	r.Warning.Add(reason...)
}

// Return whether the task has an warning.
func (r *Task) HasWarning() bool {
	return r.Warning != nil
}
