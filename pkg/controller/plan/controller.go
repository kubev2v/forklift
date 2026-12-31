/*
Copyright 2019 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package plan

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/controller/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/util"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	metrics "github.com/kubev2v/forklift/pkg/monitoring/metrics/forklift-controller"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apiserver/pkg/storage/names"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	// Name.
	Name = "plan"
	// Annotation for populator Labels set
	AnnPopulatorLabels = "populatorLabels"
)

// Package logger.
var log = logging.WithName(Name)

// Application settings.
var Settings = &settings.Settings

// blockerGracePeriod returns how long Critical/Error blocker conditions must
// persist before an actively executing migration is failed (ForkliftController
// controller_blocker_grace_period_minutes / BLOCKER_GRACE_PERIOD_MINUTES).
// If settings were not loaded (e.g. unit tests), defaults to 5 minutes.
func blockerGracePeriod() time.Duration {
	m := Settings.BlockerGracePeriodMinutes
	if m <= 0 {
		return 5 * time.Minute
	}
	return time.Duration(m) * time.Minute
}

// Creates a new Plan Controller and adds it to the Manager.
func Add(mgr manager.Manager) error {
	reconciler := &Reconciler{
		Reconciler: base.Reconciler{
			EventRecorder: mgr.GetEventRecorder(Name),
			Client:        mgr.GetClient(),
			Log:           log,
		},
		APIReader: mgr.GetAPIReader(),
	}
	cnt, err := controller.New(
		Name,
		mgr,
		controller.Options{
			Reconciler:              reconciler,
			MaxConcurrentReconciles: Settings.MaxConcurrentReconciles,
		})
	if err != nil {
		log.Trace(err)
		return err
	}
	// Primary CR.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.Plan{},
			&handler.TypedEnqueueRequestForObject[*api.Plan]{},
			&PlanPredicate{}))
	if err != nil {
		log.Trace(err)
		return err
	}
	//
	// The channel (source) provides a method of queuing
	// events when changes to the provider inventory are detected.
	channel := make(chan event.GenericEvent, 10)
	err = cnt.Watch(
		source.Channel(channel, &handler.EnqueueRequestForObject{}))
	if err != nil {
		log.Trace(err)
		return err
	}
	// References.
	// Provider.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.Provider{},
			libref.TypedHandler[*api.Provider](&api.Plan{}),
			&ProviderPredicate{
				client:  mgr.GetClient(),
				channel: channel,
			}))
	if err != nil {
		log.Trace(err)
		return err
	}
	// NetworkMap.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.NetworkMap{},
			libref.TypedHandler[*api.NetworkMap](&api.Plan{}),
			&NetMapPredicate{}))
	if err != nil {
		log.Trace(err)
		return err
	}
	// StorageMap.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.StorageMap{},
			libref.TypedHandler[*api.StorageMap](&api.Plan{}),
			&DsMapPredicate{}))
	if err != nil {
		log.Trace(err)
		return err
	}
	// Hook..
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.Hook{},
			handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, a *api.Hook) []reconcile.Request {
				return RequestForMigration(ctx, a)
			}),
			&HookPredicate{}))
	if err != nil {
		log.Trace(err)
		return err
	}
	// Migration.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.Migration{},
			handler.TypedEnqueueRequestsFromMapFunc(func(ctx context.Context, a *api.Migration) []reconcile.Request {
				return RequestForMigration(ctx, a)
			}),
			&MigrationPredicate{}))
	if err != nil {
		log.Trace(err)
		return err
	}

	// Gather migration Plan metrics
	metrics.RecordPlanMetrics(mgr.GetClient())

	return nil
}

var _ reconcile.Reconciler = &Reconciler{}

// Reconciles a Plan object.
type Reconciler struct {
	base.Reconciler
	APIReader client.Reader
}

// Reconcile a Plan CR.
// Note: Must not a pointer receiver to ensure that the
// logger and other state is not shared.
func (r Reconciler) Reconcile(ctx context.Context, request reconcile.Request) (result reconcile.Result, err error) {
	r.Log = logging.WithName(
		names.SimpleNameGenerator.GenerateName(Name+"|"),
		"plan",
		request)
	r.Started()
	defer func() {
		result.RequeueAfter = r.Ended(
			result.RequeueAfter,
			err)
		err = nil
	}()

	// Fetch the CR.
	plan := &api.Plan{}
	err = r.APIReader.Get(context.TODO(), request.NamespacedName, plan)
	if err != nil {
		if k8serr.IsNotFound(err) {
			r.Log.Info("Plan deleted, cleaning up orphaned resources.")
			r.cleanupOrphanedResources(request.Name, request.Namespace)
			err = nil
			return
		}
		return
	}
	defer func() {
		r.Log.V(2).Info("Conditions.", "all", plan.Status.Conditions)
	}()

	// Don't reconcile if the plan is archived.
	if plan.Spec.Archived && plan.Status.HasCondition(Archived) {
		r.Log.Info("Aborting reconcile of archived plan.")
		return
	}

	// Don't reconcile succeeded plans unless they need archiving.
	if plan.Status.HasCondition(Succeeded) && !plan.Spec.Archived {
		r.Log.V(1).Info("Skipping reconcile of succeeded plan.", "plan", plan.Name)
		result.RequeueAfter = 0
		err = nil
		return
	}

	// Postpone as needed.
	postpone, err := r.postpone()
	if err != nil {
		return
	}
	if postpone {
		result.RequeueAfter = base.SlowReQ
		r.Log.Info("Plan Postponed.")
	}

	// Begin staging conditions.
	plan.Status.BeginStagingConditions()

	// Validations.
	err = r.validate(plan)
	if err != nil {
		if r.isDanglingArchivedPlan(plan) {
			r.Log.Info("Dangling Plan - Aborting reconcile of plan without source provider.")
			r.archive(plan)
			if err = r.updatePlanStatus(plan); err != nil {
				r.Log.Error(err, "failed to update plan status")
			}
		}
		return
	}

	// Set PopulatorDataSource with labels when needed
	// must be after Referenced data is set (in 'validate')
	if _, ok := plan.Annotations[AnnPopulatorLabels]; !ok {
		r.setPopulatorDataSourceLabels(plan)
	}

	// Archive the plan.
	if plan.Spec.Archived {
		r.archive(plan)
	}

	// Ready condition.
	if !plan.Status.HasBlockerCondition() && !plan.Status.HasCondition(Archived) && !plan.Status.HasCondition(ValidatingVDDK) {
		plan.Status.SetCondition(libcnd.Condition{
			Type:     libcnd.Ready,
			Status:   True,
			Category: api.CategoryRequired,
			Message:  "The migration plan is ready.",
		})
	}

	// End staging conditions.
	plan.Status.EndStagingConditions()

	//
	// Execute.
	// The plan is updated as needed to reflect status.
	result.RequeueAfter, err = r.execute(plan)
	if err != nil {
		return
	}

	// Done.
	return
}

func (r *Reconciler) isDanglingArchivedPlan(plan *api.Plan) bool {
	return plan.Spec.Archived && plan.Provider.Source == nil
}

func (r *Reconciler) updatePlanStatus(plan *api.Plan) error {
	// Record events.
	r.Record(plan, plan.Status.Conditions)

	// Apply changes.
	plan.Status.ObservedGeneration = plan.Generation

	// At this point, the plan contains data that is not persisted by design, like the Referenced data
	// and the staged flags in the status, and more data that has been loaded in the validate function,
	// like the name of the VMs in the spec section, therefore we don't want the plan to be overridden
	// by data from the server (even the spec section is overridden) and so we pass a copy of the plan
	if err := r.Status().Update(context.TODO(), plan.DeepCopy()); err != nil {
		r.Log.Error(err, "Failed to update plan status", "plan", plan)
		return err
	}

	return nil
}

func (r *Reconciler) setPopulatorDataSourceLabels(plan *api.Plan) {
	if plan.Status.HasAnyCondition(Succeeded, Failed, Canceled) {
		ctx, err := plancontext.New(r, plan, r.Log)
		if err != nil {
			r.Log.Error(err, "Couldn't construct plan context when trying to set populator labels.")
		} else {
			runner := Migration{Context: ctx}
			runner.SetPopulatorDataSourceLabels()
			planCopy := plan.DeepCopy()
			if plan.Annotations == nil {
				plan.Annotations = make(map[string]string)
			}
			plan.Annotations[AnnPopulatorLabels] = "True"
			patch := client.MergeFrom(planCopy)
			err = r.Patch(context.TODO(), plan, patch)
			if err != nil {
				r.Log.Error(err, "Couldn't patch plan with populator labels.")
			}

			// Restore Referenced data that is not returned back from the server
			plan.Referenced = planCopy.Referenced
			// Restore original status with staged conditions
			plan.Status = planCopy.Status
			// Restore original spec with VM names
			plan.Spec = planCopy.Spec
		}
	}
}

// Archive the plan.
// Makes a best-effort attempt to clean up lingering
// plan resources.
func (r *Reconciler) archive(plan *api.Plan) {
	ctx, err := plancontext.New(r, plan, r.Log)
	if err != nil {
		r.Log.Error(err, "Couldn't construct plan context while archiving plan.")
	} else {
		snapshot := plan.Status.Migration.ActiveSnapshot()
		if snapshot.Migration.UID != "" {
			migration := &api.Migration{}
			migration.UID = snapshot.Migration.UID
			migration.Name = snapshot.Migration.Name
			migration.Namespace = snapshot.Migration.Namespace
			ctx.SetMigration(migration)
		}
		runner := Migration{Context: ctx}
		runner.Archive()
	}
	// Regardless of whether or not we can clean up, mark the plan archived.
	plan.Status.SetCondition(
		libcnd.Condition{
			Type:     Archived,
			Status:   True,
			Category: api.CategoryAdvisory,
			Reason:   UserRequested,
			Message:  "The migration plan has been archived.",
		})
	r.Log.Info("Plan archived.")
}

// Execute the plan.
//  1. Find active (current) migration.
//  2. If found, update the context and match the snapshot.
//  3. Cancel as needed.
//  4. If not, find the next pending migration.
//  5. If a new migration is being started, update the context and snapshot.
//  6. Run the migration.
func (r *Reconciler) execute(plan *api.Plan) (reQ time.Duration, err error) {
	defer func() {
		if err == nil {
			err = r.updatePlanStatus(plan)
			if err != nil {
				err = liberr.Wrap(err)
			}
		}
	}()
	conditionRequiresReQ := plan.Status.HasReQCondition()
	if plan.Status.HasBlockerCondition() || plan.Status.HasCondition(Archived) || conditionRequiresReQ {
		if plan.Status.HasBlockerCondition() {
			r.failExecutingMigrationOnBlocker(plan)
		}
		if conditionRequiresReQ || plan.Status.HasBlockerCondition() {
			r.Log.Info(
				"Found a condition requiring re-reconcile.",
				"plan",
				path.Join(
					plan.GetNamespace(),
					plan.GetName()))

			reQ = base.SlowReQ
		}
		return
	}

	ctx, err := plancontext.New(r, plan, r.Log)
	if err != nil {
		return
	}
	//
	// Find and validate the current (active) migration.
	migration, err := r.activeMigration(plan)
	if err != nil {
		return
	}
	if migration != nil {
		ctx.SetMigration(migration)
		r.matchSnapshot(ctx)
		r.Log.Info(
			"Found (active) migration.",
			"migration",
			path.Join(
				migration.GetNamespace(),
				migration.GetName()))
	}
	//
	// The active snapshot may be marked canceled by:
	//   activeMigration()
	//   matchSnapshot()
	snapshot := plan.Status.Migration.ActiveSnapshot()
	if snapshot.HasCondition(Canceled) {
		r.Log.Info("migration (active) marked as canceled.")
		for _, vm := range plan.Status.Migration.VMs {
			if !vm.HasAnyCondition(Succeeded, Failed) {
				vm.SetCondition(
					libcnd.Condition{
						Type:     Canceled,
						Status:   True,
						Category: api.CategoryAdvisory,
						Reason:   Modified,
						Message:  "The migration has been canceled.",
						Durable:  true,
					})
				r.Log.Info(
					"Snapshot canceled condition copied to VM.",
					"vm",
					vm.String())
			}
		}
	}
	//
	// Cancel.
	runner := Migration{Context: ctx}
	err = runner.Cancel()
	if err != nil {
		return
	}
	//
	// Find pending migrations.
	pending, err := r.pendingMigrations(plan)
	if err != nil {
		return
	}
	//
	// No active migration.
	// Select the next pending migration as the (active) migration.
	if migration == nil && len(pending) > 0 {
		// A previous migration may have reached a terminal snapshot without its
		// CR being reflected yet (e.g. blocker-failed while the plan was not
		// Ready). Reflect it now, while the shared VM status still belongs to
		// it, before the new migration resets that status (MTV-7968).
		r.reflectTerminalSnapshots(plan)
		migration = pending[0]
		ctx.SetMigration(migration)
		snapshot = r.newSnapshot(ctx)
		plan.Status.DeleteCondition(Failed, Canceled)
		r.Log.Info(
			"Found (new) migration.",
			"migration",
			path.Join(
				migration.GetNamespace(),
				migration.GetName()))
	}
	//
	// No (active) migration.
	// Done.
	if migration == nil {
		r.Log.Info("No pending migrations found.")
		plan.Status.DeleteCondition(Executing)
		r.checkConversionResumable(plan)
		return
	}

	//
	// Run the migration.
	snapshot.BeginStagingConditions()
	runner = Migration{Context: ctx}
	reQ, err = runner.Run()
	if err != nil {
		return
	}
	snapshot.EndStagingConditions()

	// Reflect the active snapshot status on the plan.
	for _, t := range []string{Executing, Succeeded, Failed, Canceled} {
		if cnd := snapshot.FindCondition(t); cnd != nil {
			r.Log.V(2).Info(
				"Snapshot condition copied to plan.",
				"condition",
				cnd)
			plan.Status.SetCondition(*cnd)
		} else {
			plan.Status.DeleteCondition(t)
			r.Log.V(2).Info(
				"Snapshot condition cleared on plan.",
				"condition",
				t)
		}
	}

	// Check if the failed plan is resumable
	r.checkConversionResumable(plan)

	if len(pending) > 1 && reQ == 0 {
		r.Log.V(1).Info(
			"Found pending migrations.",
			"count",
			len(pending))
		reQ = base.FastReQ
	}

	return
}

// Fail an actively executing migration when blocker conditions appear.
// Conditions must have persisted for at least the configured grace period to
// allow transient issues (e.g. brief provider blips) to self-resolve.
func (r *Reconciler) failExecutingMigrationOnBlocker(plan *api.Plan) {
	// Only act on snapshots that are mid-execution and not yet terminal.
	if len(plan.Status.Migration.History) == 0 {
		return
	}
	snapshot := plan.Status.Migration.ActiveSnapshot()
	if !snapshot.HasCondition(Executing) {
		return
	}
	if snapshot.HasAnyCondition(Failed, Canceled, Succeeded) {
		return
	}

	grace := blockerGracePeriod()
	reason := criticalOrErrorCondition(plan, grace)
	if reason == "" {
		r.Log.Info(
			"Blocker condition detected but still within grace period, will recheck.",
			"name", plan.GetName(),
			"namespace", plan.GetNamespace(),
			"gracePeriod", grace)
		return
	}

	r.Log.Info(
		"Failing active migration due to blocker condition during execution.",
		"name", plan.GetName(),
		"namespace", plan.GetNamespace(),
		"reason", reason)

	failedCondition := libcnd.Condition{
		Type:     Failed,
		Status:   True,
		Category: api.CategoryAdvisory,
		Message:  "The migration has FAILED due to a validation blocker: " + reason,
		Durable:  true,
	}

	// Transition snapshot and plan to Failed.
	plan.Status.Migration.MarkCompleted()
	snapshot.DeleteCondition(Executing)
	snapshot.SetCondition(failedCondition)
	// Set on plan directly, the normal snapshot→plan reflection loop is not reached on early return.
	plan.Status.DeleteCondition(Executing)
	plan.Status.SetCondition(failedCondition)

	// Fail all in-flight VMs, skip those already terminal.
	for _, vm := range plan.Status.Migration.VMs {
		if vm.HasAnyCondition(Succeeded, Failed, Canceled) {
			continue
		}
		vm.SetCondition(failedCondition)
		vm.AddError(failedCondition.Message)
		vm.Phase = api.PhaseCompleted
		vm.MarkCompleted()
		markStartedStepsCompleted(vm)
	}
}

// Collect human-readable messages from Critical/Error conditions on the plan
// that have persisted for at least the given grace period. Returns an empty
// string when no qualifying conditions exist (either none are present or all
// are still within the grace window).
func criticalOrErrorCondition(plan *api.Plan, gracePeriod time.Duration) string {
	now := time.Now()
	var messages []string
	for _, cnd := range plan.Status.List {
		if cnd.Status != True {
			continue
		}
		if cnd.Category != Critical && cnd.Category != Error {
			continue
		}
		if now.Sub(cnd.LastTransitionTime.Time) < gracePeriod {
			continue
		}
		msg := cnd.Message
		if msg == "" {
			msg = fmt.Sprintf("%s (category=%s, reason=%s)", cnd.Type, cnd.Category, cnd.Reason)
		}
		messages = append(messages, msg)
	}
	if len(messages) == 0 {
		return ""
	}
	return strings.Join(messages, "; ")
}

// reflectTerminalSnapshots writes the result of migrations whose snapshots
// already reached a terminal state onto their Migration CRs. The plan VM status
// is shared and is reset for the next migration, so a terminal migration that
// has not been reflected yet (for example one failed by
// failExecutingMigrationOnBlocker while the plan was not Ready) must receive its
// own VM results before that reset, or it would later be reflected together with
// a newer migration's VMs (MTV-7968). Snapshots older than the active one get
// conditions only so they never claim VM results that are no longer theirs.
func (r *Reconciler) reflectTerminalSnapshots(plan *api.Plan) {
	active := plan.Status.Migration.ActiveSnapshot()
	for i := range plan.Status.Migration.History {
		snapshot := &plan.Status.Migration.History[i]
		if !snapshot.HasAnyCondition(Canceled, Failed, Succeeded) {
			continue
		}
		if snapshot.Migration.Name == "" || snapshot.Migration.Namespace == "" {
			continue
		}
		migration := &api.Migration{}
		key := client.ObjectKey{
			Namespace: snapshot.Migration.Namespace,
			Name:      snapshot.Migration.Name,
		}
		if err := r.Get(context.TODO(), key, migration); err != nil {
			continue
		}
		if migration.Status.HasAnyCondition(Canceled, Failed, Succeeded) {
			continue
		}
		migration.Status.MarkCompleted()
		for _, t := range []string{Failed, Canceled, Succeeded} {
			if cnd := snapshot.FindCondition(t); cnd != nil {
				migration.Status.SetCondition(*cnd)
			}
		}
		if snapshot == active {
			migration.Status.VMs = plan.Status.Migration.VMs
		}
		if err := r.Status().Update(context.TODO(), migration); err != nil {
			r.Log.Error(
				err,
				"Couldn't reflect terminal migration snapshot.",
				"migration",
				path.Join(
					migration.GetNamespace(),
					migration.GetName()))
		}
	}
}

// Create a new snapshot.
// Return: The new active snapshot.
func (r *Reconciler) newSnapshot(ctx *plancontext.Context) *planapi.Snapshot {
	plan := ctx.Plan
	migration := ctx.Migration
	snapshot := planapi.Snapshot{}
	snapshot.Plan.With(plan)
	snapshot.Migration.With(migration)
	snapshot.Provider.Source.With(plan.Provider.Source)
	snapshot.Provider.Destination.With(plan.Provider.Destination)
	snapshot.Map.Network.With(plan.Map.Network)
	if plan.Spec.Type != api.MigrationOnlyConversion {
		snapshot.Map.Storage.With(plan.Map.Storage)
	}
	plan.Status.Migration.NewSnapshot(snapshot)
	log.V(1).Info(
		"Snapshot created.",
		"snapshot",
		snapshot)
	return plan.Status.Migration.ActiveSnapshot()
}

// Match the snapshot and detect mutation.
// When detected, the (active) snapshot will get marked as canceled.
func (r *Reconciler) matchSnapshot(ctx *plancontext.Context) (matched bool) {
	plan := ctx.Plan
	snapshot := plan.Status.Migration.ActiveSnapshot()
	defer func() {
		if !matched {
			plan := ctx.Plan
			plan.Status.DeleteCondition(Executing)
			plan.Status.Migration.MarkCompleted()
			snapshot.DeleteCondition(Executing)
			snapshot.SetCondition(
				libcnd.Condition{
					Type:     Canceled,
					Status:   True,
					Category: api.CategoryAdvisory,
					Reason:   Modified,
					Message:  "The migration has been canceled.",
					Durable:  true,
				})
		}
	}()
	if !snapshot.Plan.Match(plan) {
		log.Info("Snapshot: plan not matched.")
		return false
	}
	if !snapshot.Provider.Source.Match(plan.Provider.Source) {
		log.Info("Snapshot: provider (source) not matched.")
		return false
	}
	if !snapshot.Provider.Destination.Match(plan.Provider.Destination) {
		log.Info("Snapshot: provider (destination) not matched.")
		return false
	}
	if !snapshot.Map.Network.Match(plan.Map.Network) {
		log.Info("Snapshot: networkMap not matched.")
		return false
	}
	if plan.Spec.Type != api.MigrationOnlyConversion && !snapshot.Map.Storage.Match(plan.Map.Storage) {
		log.Info("Snapshot: storageMap not matched.")
		return false
	}

	return true
}

// Get the current (active) migration referenced in the snapshot.
// The active snapshot will be marked canceled.
// Returns: nil when not-found.
func (r *Reconciler) activeMigration(plan *api.Plan) (migration *api.Migration, err error) {
	snapshot := plan.Status.Migration.ActiveSnapshot()
	defer func() {
		if migration == nil {
			snapshot.DeleteCondition(Executing)
		}
	}()
	// the migration is inactive if it's reached a terminal state
	if snapshot.HasAnyCondition(Canceled, Failed, Succeeded) {
		return
	}
	deleted := libcnd.Condition{
		Type:     Canceled,
		Status:   True,
		Category: api.CategoryAdvisory,
		Reason:   Deleted,
		Message:  "The migration has been deleted.",
		Durable:  true,
	}
	active := &api.Migration{}
	err = r.Get(
		context.TODO(),
		client.ObjectKey{
			Namespace: snapshot.Migration.Namespace,
			Name:      snapshot.Migration.Name,
		},
		active)
	if err != nil {
		if k8serr.IsNotFound(err) {
			snapshot.SetCondition(deleted)
			r.Log.Info("Active snapshot deleted.")
			err = nil
		} else {
			err = liberr.Wrap(err)
		}
		return
	}
	if active.UID != snapshot.Migration.UID {
		r.Log.Info("Active snapshot deleted.")
		snapshot.SetCondition(deleted)
		active = nil
	}

	migration = active

	return
}

// Sorted list of pending migrations.
func (r *Reconciler) pendingMigrations(plan *api.Plan) (list []*api.Migration, err error) {
	all := &api.MigrationList{}
	err = r.List(context.TODO(), all)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	list = []*api.Migration{}
	for i := range all.Items {
		migration := &all.Items[i]
		if !migration.Match(plan) {
			continue
		}
		if found, snapshot := plan.Status.Migration.SnapshotWithMigration(migration.UID); found {
			// A snapshot that reached a terminal state must not be re-selected
			// as a pending migration. This matters for snapshots failed by
			// failExecutingMigrationOnBlocker(): the source provider outage
			// that triggered the blocker also gives the Migration CR a
			// PlanNotReady blocker condition, which suppresses reflectPlan()
			// from mirroring the snapshot's Failed condition onto the
			// Migration CR. Without this check, once the provider recovers,
			// the same (still non-terminal) Migration CR is re-selected,
			// its Failed snapshot replaced with a fresh one, and the plan's
			// Failed condition deleted — silently re-running a migration
			// the user was told had failed (MTV-7968).
			if snapshot.HasAnyCondition(Canceled, Failed, Succeeded) {
				r.Log.Info(
					"Migration ignored.",
					"migration",
					path.Join(
						migration.GetNamespace(),
						migration.GetName()))
				continue
			}
		}
		if migration.Status.HasAnyCondition(Succeeded, Failed, Canceled) {
			r.Log.Info(
				"Migration ignored.",
				"migration",
				path.Join(
					migration.GetNamespace(),
					migration.GetName()))
			continue
		}
		list = append(list, migration)
	}
	sort.Slice(
		list,
		func(i, j int) bool {
			mA := list[i].ObjectMeta
			mB := list[j].ObjectMeta
			tA := mA.CreationTimestamp
			tB := mB.CreationTimestamp
			if !tA.Equal(&tB) {
				return tA.Before(&tB)
			}
			nA := path.Join(mA.Namespace, mA.Name)
			nB := path.Join(mB.Namespace, mB.Name)
			return nA < nB
		})

	return
}

// Postpone reconciliation.
// Ensure that dependencies (CRs) have been reconciled.
func (r *Reconciler) postpone() (postpone bool, err error) {
	// Provider.
	providerList := &api.ProviderList{}
	err = r.List(context.TODO(), providerList)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, provider := range providerList.Items {
		if provider.Status.ObservedGeneration < provider.Generation {
			postpone = true
			r.Log.V(1).Info(
				"Postponing: provider not reconciled.",
				"provider",
				path.Join(
					provider.GetNamespace(),
					provider.GetName()))
			return
		}
	}
	// NetworkMap
	netMapList := &api.NetworkMapList{}
	err = r.List(context.TODO(), netMapList)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, netMap := range netMapList.Items {
		if netMap.Status.ObservedGeneration < netMap.Generation {
			postpone = true
			r.Log.V(1).Info(
				"Postponing: networkMap not reconciled.",
				"map",
				path.Join(
					netMap.GetNamespace(),
					netMap.GetName()))
			return
		}
	}
	// StorageMap
	dsMapList := &api.StorageMapList{}
	err = r.List(context.TODO(), dsMapList)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, dsMap := range netMapList.Items {
		if dsMap.Status.ObservedGeneration < dsMap.Generation {
			postpone = true
			r.Log.V(1).Info(
				"Postponing: storageMap not reconciled.",
				"map",
				path.Join(
					dsMap.GetNamespace(),
					dsMap.GetName()))
			return
		}
	}
	// Host
	hostList := &api.HostList{}
	err = r.List(context.TODO(), hostList)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, host := range hostList.Items {
		if host.Status.ObservedGeneration < host.Generation {
			postpone = true
			r.Log.V(1).Info(
				"Postponing: host not reconciled.",
				"host",
				path.Join(
					host.GetNamespace(),
					host.GetName()))
			return
		}
	}
	// Hook.
	hookList := &api.HookList{}
	err = r.List(context.TODO(), hookList)
	if err != nil {
		err = liberr.Wrap(err)
		return
	}
	for _, hook := range hookList.Items {
		if hook.Status.ObservedGeneration < hook.Generation {
			postpone = true
			r.Log.V(1).Info(
				"Postponing: hook not reconciled.",
				"hook",
				path.Join(
					hook.GetNamespace(),
					hook.GetName()))
			return
		}
	}

	return
}

// cleanupOrphanedResources removes migration resources left behind when a Plan
// is deleted. Resources are found by plan-name and plan-namespace labels.
func (r *Reconciler) cleanupOrphanedResources(planName, planNamespace string) {
	labels := client.MatchingLabels{
		kPlanName:      planName,
		kPlanNamespace: planNamespace,
	}

	r.deleteOrphanedResources(&core.PersistentVolumeClaimList{}, labels, "PVC", true)
	r.deleteOrphanedResources(&cdi.DataVolumeList{}, labels, "DataVolume", true)
	r.deleteOrphanedResources(&core.PodList{}, labels, "Pod", false)
	r.deleteOrphanedResources(&core.SecretList{}, labels, "Secret", false)
	r.deleteOrphanedResources(&core.ConfigMapList{}, labels, "ConfigMap", false)
	r.deleteOrphanedResources(&core.PersistentVolumeList{}, labels, "PV", false)
	r.deleteOrphanedResources(&api.CopyApplianceList{}, labels, "CopyAppliance", false)

	r.Log.Info(
		"Orphaned resource cleanup completed.",
		"plan", planName,
		"namespace", planNamespace)
}

// deleteOrphanedResources lists resources matching labels and deletes them.
// When preserveMigrated is true, resources owned by a VirtualMachine or marked
// as belonging to a completed migration (migration-done label) are preserved.
func (r *Reconciler) deleteOrphanedResources(list client.ObjectList, labels client.MatchingLabels, kind string, preserveMigrated bool) {
	if err := r.List(context.TODO(), list, labels); err != nil {
		r.Log.Error(err, "Failed to list resources for cleanup.", "kind", kind)
		return
	}
	_ = apimeta.EachListItem(list, func(obj runtime.Object) error {
		resource, ok := obj.(client.Object)
		if !ok {
			r.Log.Error(nil, "Unexpected object type during cleanup.", "kind", kind)
			return nil
		}
		// Preserve resources owned by a VM or labeled migration-done (completed migration).
		if preserveMigrated && (hasVMOwner(resource.GetOwnerReferences()) ||
			hasMigrationDoneLabel(resource.GetLabels())) {
			r.Log.V(1).Info(
				"Skipping resource preserved after migration.",
				"kind", kind,
				"name", resource.GetName(),
				"namespace", resource.GetNamespace())
			return nil
		}
		if err := r.Delete(context.TODO(), resource); err != nil {
			if !k8serr.IsNotFound(err) {
				r.Log.Error(err, "Failed to delete resource.",
					"kind", kind,
					"name", resource.GetName(),
					"namespace", resource.GetNamespace())
			}
		} else {
			r.Log.Info("Deleted orphaned resource.",
				"kind", kind,
				"name", resource.GetName(),
				"namespace", resource.GetNamespace())
		}
		return nil
	})
}

func hasVMOwner(owners []meta.OwnerReference) bool {
	for _, owner := range owners {
		if owner.Kind == util.VirtualMachineKind {
			return true
		}
	}
	return false
}

// hasMigrationDoneLabel reports whether the object carries the migration-done label (key presence is enough).
func hasMigrationDoneLabel(labels map[string]string) bool {
	_, ok := labels[kMigrationDone]
	return ok
}
