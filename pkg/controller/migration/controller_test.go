package migration

import (
	"context"
	"reflect"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/controller/base"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestReconciler_Reconcile(t *testing.T) {
	type fields struct {
		Reconciler base.Reconciler
	}
	type args struct {
		ctx     context.Context
		request reconcile.Request
	}
	tests := []struct {
		name       string
		fields     fields
		args       args
		wantResult reconcile.Result
		wantErr    bool
	}{
		// TODO: Add test cases.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Reconciler{
				Reconciler: tt.fields.Reconciler,
			}
			gotResult, err := r.Reconcile(tt.args.ctx, tt.args.request)
			if (err != nil) != tt.wantErr {
				t.Errorf("Reconcile() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(gotResult, tt.wantResult) {
				t.Errorf("Reconcile() gotResult = %v, want %v", gotResult, tt.wantResult)
			}
		})
	}
}

func TestReconciler_reflectPlan(t *testing.T) {
	type fields struct {
		Reconciler base.Reconciler
	}
	type args struct {
		plan      *api.Plan
		migration *api.Migration
	}
	tests := []struct {
		name   string
		fields fields
		args   args
	}{
		// TODO: Add test cases.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Reconciler{
				Reconciler: tt.fields.Reconciler,
			}
			r.reflectPlan(tt.args.plan, tt.args.migration)
		})
	}
}

func TestReconciler_validate(t *testing.T) {
	type fields struct {
		Reconciler base.Reconciler
	}
	type args struct {
		migration *api.Migration
	}
	tests := []struct {
		name     string
		fields   fields
		args     args
		wantPlan *api.Plan
		wantErr  bool
	}{
		// TODO: Add test cases.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &Reconciler{
				Reconciler: tt.fields.Reconciler,
			}
			gotPlan, err := r.validate(tt.args.migration)
			if (err != nil) != tt.wantErr {
				t.Errorf("validate() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(gotPlan, tt.wantPlan) {
				t.Errorf("validate() gotPlan = %v, want %v", gotPlan, tt.wantPlan)
			}
		})
	}
}

func TestReconciler_reflectPlanVMOwnership(t *testing.T) {
	vm := &planapi.VMStatus{}
	vm.ID = "vm-1"

	newPlan := func() *api.Plan {
		p := &api.Plan{}
		p.Status.Migration.VMs = []*planapi.VMStatus{vm}
		return p
	}
	addSnapshot := func(p *api.Plan, m *api.Migration, conditions ...libcnd.Condition) {
		snapshot := planapi.Snapshot{}
		snapshot.Migration.With(m)
		for _, c := range conditions {
			snapshot.SetCondition(c)
		}
		p.Status.Migration.NewSnapshot(snapshot)
	}

	failedCnd := libcnd.Condition{
		Type: Failed, Status: True, Category: Advisory, Message: "failed", Durable: true,
	}
	executingCnd := libcnd.Condition{
		Type: Executing, Status: True, Category: Advisory, Durable: true,
	}

	t.Run("active terminal snapshot copies the plan VM results", func(t *testing.T) {
		plan := newPlan()
		migration := &api.Migration{ObjectMeta: metav1.ObjectMeta{UID: "uid-a"}}
		addSnapshot(plan, migration, failedCnd)

		r := &Reconciler{}
		r.reflectPlan(plan, migration)

		if !migration.Status.HasCondition(Failed) {
			t.Fatal("expected Failed condition on the migration")
		}
		if len(migration.Status.VMs) != 1 || migration.Status.VMs[0].ID != "vm-1" {
			t.Fatalf("expected the plan VMs to be reflected, got %+v", migration.Status.VMs)
		}
	})

	t.Run("older terminal snapshot does not claim the newer migration VMs", func(t *testing.T) {
		plan := newPlan()
		older := &api.Migration{ObjectMeta: metav1.ObjectMeta{UID: "uid-a"}}
		newer := &api.Migration{ObjectMeta: metav1.ObjectMeta{UID: "uid-b"}}
		addSnapshot(plan, older, failedCnd)
		addSnapshot(plan, newer, executingCnd)

		r := &Reconciler{}
		r.reflectPlan(plan, older)

		if !older.Status.HasCondition(Failed) {
			t.Fatal("expected Failed condition on the older migration")
		}
		if len(older.Status.VMs) != 0 {
			t.Fatalf("older migration must not inherit the newer migration's VMs, got %+v", older.Status.VMs)
		}
	})
}
