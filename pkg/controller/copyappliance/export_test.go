package copyappliance

import (
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
)

func TestPendingExportRequest(t *testing.T) {
	disk := api.AttachedDisk{VMDKPath: "[ds] vm/disk-0.vmdk"}
	appliance := &api.CopyAppliance{
		Status: api.CopyApplianceStatus{
			Phase: api.PhaseDeployCompleted,
		},
	}
	if !PendingExportRequest(appliance) {
		t.Fatal("expected pending when DeployCompleted and AttachDisks cleared")
	}

	appliance.Spec.AttachDisks = []api.AttachedDisk{disk}
	if PendingExportRequest(appliance) {
		t.Fatal("did not expect pending when DeployCompleted and AttachDisks set")
	}

	appliance.Status.Phase = api.PhaseReleased
	if !PendingExportRequest(appliance) {
		t.Fatal("expected pending when Released and AttachDisks set")
	}

	appliance.Spec.AttachDisks = nil
	if PendingExportRequest(appliance) {
		t.Fatal("did not expect pending when Released and AttachDisks cleared")
	}

	appliance.Status.Phase = api.PhaseAttachDisks
	appliance.Spec.AttachDisks = []api.AttachedDisk{disk}
	if PendingExportRequest(appliance) {
		t.Fatal("did not expect pending while already in the export pipeline")
	}
}

func TestExportRunner_ReleaseBeginsWithShutdown(t *testing.T) {
	appliance := &api.CopyAppliance{
		Status: api.CopyApplianceStatus{
			Phase: api.PhaseDeployCompleted,
		},
	}
	runner := ExportRunner{context: &ApplianceContext{Appliance: appliance}}
	if err := runner.begin(); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if appliance.Status.Phase != api.PhaseShutdownGuest {
		t.Fatalf("phase = %q, want %q", appliance.Status.Phase, api.PhaseShutdownGuest)
	}
}

func TestExportRunner_BeginSetsAttachPhase(t *testing.T) {
	appliance := &api.CopyAppliance{
		Spec: api.CopyApplianceSpec{
			AttachDisks: []api.AttachedDisk{{VMDKPath: "[ds] vm/disk-0.vmdk"}},
		},
		Status: api.CopyApplianceStatus{
			Phase: api.PhaseReleased,
		},
	}
	runner := ExportRunner{context: &ApplianceContext{Appliance: appliance}}
	if err := runner.begin(); err != nil {
		t.Fatalf("begin: %v", err)
	}
	if appliance.Status.Phase != api.PhaseAttachDisks {
		t.Fatalf("phase = %q, want %q", appliance.Status.Phase, api.PhaseAttachDisks)
	}
}

func TestExportAfterPowerOnStatusLoss(t *testing.T) {
	ctx, model, client := simulatedVCenter(t)
	ac, vm := simulatedAppliance(t, ctx, client)
	a := ac.Appliance
	a.Status.Phase = api.PhasePowerOn // Power-on finished before its task reference was saved.
	a.Status.Addresses = []api.ApplianceAddress{{IP: "192.0.2.1"}}
	runner := ExportRunner{context: ac}
	_, err := runner.Run(ctx)
	if err != nil || a.Status.Phase != api.PhaseWaitForPowerOn || a.Status.TaskRef != "" {
		t.Fatalf("resume power-on: phase=%s task=%s err=%v", a.Status.Phase, a.Status.TaskRef, err)
	}
	delay, err := runner.Run(ctx)
	if err != nil || delay == 0 || a.Status.Phase != api.PhaseWaitForPowerOn {
		t.Fatalf("used the old address before the guest reported one: phase=%s err=%v", a.Status.Phase, err)
	}
	reportGuestNICs(t, model, vm, guestNIC("VM Network", "00:50:56:01:02:03", "192.0.2.2"))
	_, err = runner.Run(ctx)
	address, _ := a.Address()
	if err != nil || address != "192.0.2.2" || a.Status.Phase != api.PhaseSetupAppliance {
		t.Fatalf("refresh serving credentials: address=%s phase=%s err=%v", address, a.Status.Phase, err)
	}
}
