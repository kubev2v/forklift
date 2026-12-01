package copyappliance

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/find"
	"github.com/vmware/govmomi/object"
	"github.com/vmware/govmomi/vim25/types"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/nbd/announce"
)

var _ = Describe("Warm snapshot reads", Label("warm-guest"), func() {
	It("reads newly enumerated snapshots at a reused device path", func(ctx SpecContext) {
		t := GinkgoTB()
		image := os.Getenv("WARM_NBD_IMAGE")
		if image == "" {
			Skip("set WARM_NBD_IMAGE and WARM_NBD_KEY; see build/copy-appliance-template/tests/README.md")
		}
		key := os.Getenv("WARM_NBD_KEY")
		private, err := os.ReadFile(key)
		Expect(err).NotTo(HaveOccurred())

		markers := []string{"before precopy", "after first precopy", "after second precopy"}
		guest := bootWarmGuest(t, ctx, image, key, markers)
		vctx, _, vc := simulatedVCenter(t)
		ac, vm := simulatedAppliance(t, ctx, vc)
		login := sshContext(t, private, "127.0.0.1:22")
		ac.Appliance.Status.Addresses = login.Appliance.Status.Addresses
		ac.ApplianceSecret = login.ApplianceSecret
		ac.NbdSsl = true
		withSettings(t, testSettings())
		certs := t.TempDir()
		for _, name := range []string{announce.CACert, announce.ClientCert, announce.ClientKey} {
			Expect(os.WriteFile(filepath.Join(certs, name), ac.ApplianceSecret.Data[name], 0600)).To(Succeed())
		}
		finder := find.NewFinder(vc.Client)
		dc, err := finder.DefaultDatacenter(ctx)
		Expect(err).NotTo(HaveOccurred())
		ds, err := finder.SetDatacenter(dc).DefaultDatastore(ctx)
		Expect(err).NotTo(HaveOccurred())
		manager := object.NewVirtualDiskManager(vc.Client)
		a := ac.Appliance
		runner := ExportRunner{context: ac}
		deploy := DeployRunner{context: ac}
		runTo := func(step func(context.Context) (time.Duration, error), phase string) {
			t.Helper()
			for a.Status.Phase != phase {
				Expect(ctx.Err()).NotTo(HaveOccurred(), "waiting for %s at %s", phase, a.Status.Phase)
				delay, err := step(ctx)
				Expect(err).NotTo(HaveOccurred(), "running toward %s", phase)
				if delay > 0 {
					time.Sleep(100 * time.Millisecond)
				}
			}
		}
		stillWaiting := func(phase string) {
			t.Helper()
			delay, err := runner.Run(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(delay).To(BeNumerically(">", 0))
			Expect(a.Status.Phase).To(Equal(phase))
			Expect(a.Status.TaskRef).NotTo(BeEmpty())
		}

		var firstDevice, oldPID string
		for i, marker := range markers {
			path := ds.Path(fmt.Sprintf("source-%06d.vmdk", i+1))
			task, err := manager.CreateVirtualDisk(ctx, path, dc, &types.FileBackedVirtualDiskSpec{CapacityKb: 1024})
			Expect(err).NotTo(HaveOccurred())
			Expect(task.Wait(ctx)).To(Succeed())
			a.Spec.AttachDisks = []api.AttachedDisk{{VMDKPath: path, Serial: warmSerial}}
			if i == 0 {
				// Both the guest and the simulated VM start with the first snapshot attached.
				task, err := ac.AttachDisks(ctx, vm)
				Expect(err).NotTo(HaveOccurred())
				Expect(task.Wait(ctx)).To(Succeed())
				a.Status.Phase = api.PhaseSetupAppliance
				runTo(deploy.Run, api.PhaseDeployCompleted)
				const invocation = "systemctl show -p InvocationID --value nbd-orchestrator.service"
				id := guest.ssh(invocation)
				Expect(deploy.SetupAppliance(ctx)).To(BeTrue())
				Expect(guest.ssh(invocation)).To(Equal(id))
				// Simulate a lost reply after publishing TLS settings while a plaintext invocation is active.
				guest.ssh(`cd /etc/pki/nbd/current && sed -i s/NBD_TLS=true/NBD_TLS=false/ orchestrator.env && systemctl restart nbd-orchestrator && sed -i s/NBD_TLS=false/NBD_TLS=true/ orchestrator.env`)
				id = guest.ssh(invocation)
				Expect(deploy.SetupAppliance(ctx)).To(BeTrue())
				Expect(guest.ssh(invocation)).NotTo(Equal(id))
				Eventually(func() (bool, error) { return ac.WaitForExports(ctx) }).WithTimeout(10 * time.Second).Should(BeTrue())
			} else {
				runTo(runner.Run, api.PhaseWaitForAttachDisks)
				stillWaiting(api.PhaseWaitForAttachDisks)
				runTo(runner.Run, api.PhaseRestartOrchestrator)
				devices, err := vm.Device(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(diskPathsOnVM(devices)).To(HaveKey(path))
				// vCenter has completed the task, but the guest has not enumerated the disk.
				delay, err := runner.Run(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(delay).To(BeNumerically(">", 0))
				Expect(a.Status.Phase).To(Equal(api.PhaseRestartOrchestrator))
				Expect(guest.ssh(exporterPIDs)).To(Equal(oldPID))
				guest.attach(i)
				runTo(runner.Run, api.PhaseDeployCompleted)
			}
			Expect(IsDeployReady(a)).To(BeTrue())
			Expect(a.Status.Exports).To(HaveLen(1))
			Expect(a.Status.Exports[0].WWID).To(Equal(warmSerial))
			Expect(a.Status.Exports[0].VMDKPath).To(Equal(path))
			device := a.Status.Exports[0].Device
			if i == 0 {
				firstDevice = device
			}
			if i == len(markers)-1 {
				Expect(device).To(Equal(firstDevice))
			}
			pid := guest.ssh(exporterPIDs)
			Expect(strings.Fields(pid)).To(HaveLen(1))
			Expect(pid).NotTo(Equal(oldPID))
			oldPID = pid
			connections, err := ExportNbdConnections(a, ac.NbdSsl)
			Expect(err).NotTo(HaveOccurred())
			uri := connections[ds.Path("source.vmdk")]
			var stderr bytes.Buffer
			cmd := exec.CommandContext(ctx, "nbdcopy", uri+"/?tls-certificates="+url.QueryEscape(certs), "-")
			cmd.Stderr = &stderr
			got, err := cmd.Output()
			Expect(err).NotTo(HaveOccurred(), "read %s: %s", uri, &stderr)
			Expect(got).To(HaveLen(1 << 20))
			Expect(string(bytes.TrimRight(got, "\x00"))).To(Equal(marker))
			t.Logf("%s on %s (nbdkit %s): %s read %q", path, device, pid, uri, marker)
			if i == len(markers)-1 {
				break
			}
			if i == 0 {
				slowTasks(t, vctx, ac)
			}

			a.Spec.AttachDisks = nil
			ac.ApplianceSecret = nil // Release must complete without guest credentials.
			runTo(runner.Run, api.PhaseWaitForReleaseDisks)
			stillWaiting(api.PhaseWaitForReleaseDisks)
			Expect(a.Status.Exports).To(HaveLen(1), "exports remain until vCenter confirms detach")
			runTo(runner.Run, api.PhaseReleased)
			devices, err := vm.Device(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(diskPathsOnVM(devices)).NotTo(HaveKey(path))
			Expect(a.Status.Exports).To(BeEmpty())
			guest.detach()
			ac.ApplianceSecret = login.ApplianceSecret
		}
	}, SpecTimeout(3*time.Minute))
})
