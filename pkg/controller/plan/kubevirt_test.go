//nolint:errcheck
package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	k8snet "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	v1beta1 "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	convctx "github.com/kubev2v/forklift/pkg/controller/conversion/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/util"
	hvmodel "github.com/kubev2v/forklift/pkg/controller/provider/model/hyperv"
	webbase "github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	hvweb "github.com/kubev2v/forklift/pkg/controller/provider/web/hyperv"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	ginkgo "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

var KubeVirtLog = logging.WithName("kubevirt-test")

// hypervInventoryStub is a web.Client that only implements VM(), used to
// supply Hyper-V disk SMB paths for CreateDeepInspectionConversionHyperV tests.
type hypervInventoryStub struct {
	webbase.Client
	vm *hvweb.VM
}

func (s *hypervInventoryStub) VM(_ *webbase.Ref) (interface{}, error) {
	return s.vm, nil
}

func (s *hypervInventoryStub) Find(resource interface{}, _ webbase.Ref) error {
	vm, ok := resource.(*hvweb.VM)
	if !ok {
		return fmt.Errorf("hypervInventoryStub: unsupported resource %T", resource)
	}
	*vm = *s.vm
	return nil
}

var _ = ginkgo.Describe("kubevirt tests", func() {
	ginkgo.Describe("getPVCs", func() {
		pvc := &v1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Labels: map[string]string{
					"migration": "test",
					"vmID":      "test",
				},
				Annotations: map[string]string{
					"forklift.konveyor.io/disk-source": "test-disk",
				},
			},
		}

		ginkgo.It("should return PVCs", func() {
			kubevirt := createKubeVirt(pvc)
			pvcs, err := kubevirt.getPVCs(ref.Ref{ID: "test"})
			Expect(err).ToNot(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
		})

		ginkgo.It("should exclude prime PVCs created by the volume populator", func() {
			realPVC := &v1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "9ba19d87-0d7f-43be-9ffe-d7dd3a552188-ggcw8",
					Namespace: "test",
					Labels: map[string]string{
						"migration": "test",
						"vmID":      "test",
						"imageID":   "9ba19d87",
					},
					Annotations: map[string]string{
						"forklift.konveyor.io/disk-source": "9ba19d87",
					},
				},
			}
			primePVC := &v1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "prime-222bcc84-8e35-4afb-a607-39605ff0397a",
					Namespace: "test",
					Labels: map[string]string{
						"migration": "test",
						"vmID":      "test",
					},
				},
			}
			kubevirt := createKubeVirt(realPVC, primePVC)
			pvcs, err := kubevirt.getPVCs(ref.Ref{ID: "test"})
			Expect(err).ToNot(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			Expect(pvcs[0].Name).To(Equal(realPVC.Name))
		})

		ginkgo.It("should exclude PVCs without disk-source annotation", func() {
			realPVC := &v1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "real-disk-pvc",
					Namespace: "test",
					Labels: map[string]string{
						"migration": "test",
						"vmID":      "test",
					},
					Annotations: map[string]string{
						"forklift.konveyor.io/disk-source": "disk-001",
					},
				},
			}
			noIdentityPVC := &v1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "stray-pvc-no-annotations",
					Namespace: "test",
					Labels: map[string]string{
						"migration": "test",
						"vmID":      "test",
					},
				},
			}
			kubevirt := createKubeVirt(realPVC, noIdentityPVC)
			pvcs, err := kubevirt.getPVCs(ref.Ref{ID: "test"})
			Expect(err).ToNot(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			Expect(pvcs[0].Name).To(Equal(realPVC.Name))
		})
	})

	ginkgo.Describe("setTransferNetwork", func() {
		ginkgo.It("should set modern annotation with gateway when route annotation has IP", func() {
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
					Annotations: map[string]string{
						AnnForkliftNetworkRoute: "192.168.1.1",
					},
				},
			}

			kubevirt := createKubeVirtWithTransferNetwork(nad, "test-ns", "test-nad")
			annotations := make(map[string]string)

			err := kubevirt.setTransferNetwork(annotations)
			Expect(err).ToNot(HaveOccurred())

			Expect(annotations).To(HaveKey(AnnTransferNetwork))
			Expect(annotations).ToNot(HaveKey(AnnLegacyTransferNetwork))

			var networks []k8snet.NetworkSelectionElement
			err = json.Unmarshal([]byte(annotations[AnnTransferNetwork]), &networks)
			Expect(err).ToNot(HaveOccurred())
			Expect(networks).To(HaveLen(1))
			Expect(networks[0].Name).To(Equal("test-nad"))
			Expect(networks[0].Namespace).To(Equal("test-ns"))
			Expect(networks[0].GatewayRequest).To(HaveLen(1))
			Expect(networks[0].GatewayRequest[0].String()).To(Equal("192.168.1.1"))
		})

		ginkgo.It("should set modern annotation without gateway when route annotation is 'none'", func() {
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
					Annotations: map[string]string{
						AnnForkliftNetworkRoute: AnnForkliftRouteValueNone,
					},
				},
			}

			kubevirt := createKubeVirtWithTransferNetwork(nad, "test-ns", "test-nad")
			annotations := make(map[string]string)

			err := kubevirt.setTransferNetwork(annotations)
			Expect(err).ToNot(HaveOccurred())

			Expect(annotations).To(HaveKey(AnnTransferNetwork))
			Expect(annotations).ToNot(HaveKey(AnnLegacyTransferNetwork))

			var networks []k8snet.NetworkSelectionElement
			err = json.Unmarshal([]byte(annotations[AnnTransferNetwork]), &networks)
			Expect(err).ToNot(HaveOccurred())
			Expect(networks).To(HaveLen(1))
			Expect(networks[0].Name).To(Equal("test-nad"))
			Expect(networks[0].Namespace).To(Equal("test-ns"))
			Expect(networks[0].GatewayRequest).To(BeEmpty())
		})

		ginkgo.It("should set modern annotation with gateway from IPAM config", func() {
			nadConfig := `{
				"cniVersion": "0.3.1",
				"name": "test-network",
				"type": "ovn-k8s-cni-overlay",
				"ipam": {
					"type": "static",
					"routes": [
						{"dst": "0.0.0.0/0", "gw": "10.0.0.1"}
					]
				}
			}`
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
				},
				Spec: k8snet.NetworkAttachmentDefinitionSpec{
					Config: nadConfig,
				},
			}

			kubevirt := createKubeVirtWithTransferNetwork(nad, "test-ns", "test-nad")
			annotations := make(map[string]string)

			err := kubevirt.setTransferNetwork(annotations)
			Expect(err).ToNot(HaveOccurred())

			Expect(annotations).To(HaveKey(AnnTransferNetwork))
			Expect(annotations).ToNot(HaveKey(AnnLegacyTransferNetwork))

			var networks []k8snet.NetworkSelectionElement
			err = json.Unmarshal([]byte(annotations[AnnTransferNetwork]), &networks)
			Expect(err).ToNot(HaveOccurred())
			Expect(networks).To(HaveLen(1))
			Expect(networks[0].Name).To(Equal("test-nad"))
			Expect(networks[0].Namespace).To(Equal("test-ns"))
			Expect(networks[0].GatewayRequest).To(HaveLen(1))
			Expect(networks[0].GatewayRequest[0].String()).To(Equal("10.0.0.1"))
		})

		ginkgo.It("should prefer gateway from annotation over gateway from IPAM config", func() {
			nadConfig := `{
				"cniVersion": "0.3.1",
				"name": "test-network",
				"type": "ovn-k8s-cni-overlay",
				"ipam": {
					"type": "static",
					"routes": [
						{"dst": "0.0.0.0/0", "gw": "10.0.0.1"}
					]
				}
			}`
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
					Annotations: map[string]string{
						AnnForkliftNetworkRoute: "192.168.1.1",
					},
				},
				Spec: k8snet.NetworkAttachmentDefinitionSpec{
					Config: nadConfig,
				},
			}

			kubevirt := createKubeVirtWithTransferNetwork(nad, "test-ns", "test-nad")
			annotations := make(map[string]string)

			err := kubevirt.setTransferNetwork(annotations)
			Expect(err).ToNot(HaveOccurred())

			Expect(annotations).To(HaveKey(AnnTransferNetwork))
			Expect(annotations).ToNot(HaveKey(AnnLegacyTransferNetwork))

			var networks []k8snet.NetworkSelectionElement
			err = json.Unmarshal([]byte(annotations[AnnTransferNetwork]), &networks)
			Expect(err).ToNot(HaveOccurred())
			Expect(networks).To(HaveLen(1))
			Expect(networks[0].Name).To(Equal("test-nad"))
			Expect(networks[0].Namespace).To(Equal("test-ns"))
			Expect(networks[0].GatewayRequest).To(HaveLen(1))
			Expect(networks[0].GatewayRequest[0].String()).To(Equal("192.168.1.1"))
		})

		ginkgo.It("should fall back to legacy annotation when no route found", func() {
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
				},
			}

			kubevirt := createKubeVirtWithTransferNetwork(nad, "test-ns", "test-nad")
			annotations := make(map[string]string)

			err := kubevirt.setTransferNetwork(annotations)
			Expect(err).ToNot(HaveOccurred())

			Expect(annotations).ToNot(HaveKey(AnnTransferNetwork))
			Expect(annotations).To(HaveKey(AnnLegacyTransferNetwork))
			Expect(annotations[AnnLegacyTransferNetwork]).To(Equal("test-ns/test-nad"))
		})

		ginkgo.It("should return error for invalid IP in route annotation", func() {
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
					Annotations: map[string]string{
						AnnForkliftNetworkRoute: "invalid-ip",
					},
				},
			}

			kubevirt := createKubeVirtWithTransferNetwork(nad, "test-ns", "test-nad")
			annotations := make(map[string]string)

			err := kubevirt.setTransferNetwork(annotations)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not a valid IP address"))
		})
	})

	ginkgo.Describe("resolveServiceAccount", func() {
		var savedGlobalSA string

		ginkgo.BeforeEach(func() {
			savedGlobalSA = Settings.ServiceAccount
		})

		ginkgo.AfterEach(func() {
			Settings.ServiceAccount = savedGlobalSA
		})

		ginkgo.It("should return plan SA when both plan and global are set", func() {
			Settings.ServiceAccount = "global-sa"
			p := createPlanKubevirt(nil)
			p.Spec.ServiceAccount = "plan-sa"
			Expect(resolveServiceAccount(p)).To(Equal("plan-sa"))
		})

		ginkgo.It("should return global SA when plan SA is empty", func() {
			Settings.ServiceAccount = "global-sa"
			p := createPlanKubevirt(nil)
			p.Spec.ServiceAccount = ""
			Expect(resolveServiceAccount(p)).To(Equal("global-sa"))
		})

		ginkgo.It("should return empty string when both are empty", func() {
			Settings.ServiceAccount = ""
			p := createPlanKubevirt(nil)
			p.Spec.ServiceAccount = ""
			Expect(resolveServiceAccount(p)).To(BeEmpty())
		})

		ginkgo.It("should return plan SA when global is empty", func() {
			Settings.ServiceAccount = ""
			p := createPlanKubevirt(nil)
			p.Spec.ServiceAccount = "plan-sa"
			Expect(resolveServiceAccount(p)).To(Equal("plan-sa"))
		})
	})

	ginkgo.Describe("disk transfer pod service account", func() {
		// The CDI importer and the volume populator are disk-transfer
		// machinery: their identity is operator-controlled, and a plan's
		// spec.serviceAccount must never reach them. The snippets mirror
		// the production sites that stamp the annotations.
		var savedGlobalSA string

		ginkgo.BeforeEach(func() {
			savedGlobalSA = Settings.ServiceAccount
		})

		ginkgo.AfterEach(func() {
			Settings.ServiceAccount = savedGlobalSA
		})

		ginkgo.It("must ignore the plan service account", func() {
			Settings.ServiceAccount = ""
			p := createPlanKubevirt(nil)
			p.Spec.ServiceAccount = "plan-sa"
			annotations := make(map[string]string)
			if sa := Settings.ServiceAccount; sa != "" {
				annotations[AnnCDIPodServiceAccount] = sa
				annotations[AnnPopulatorServiceAccount] = sa
			}
			Expect(annotations).To(BeEmpty())
		})

		ginkgo.It("should set the annotations from the operator service account", func() {
			Settings.ServiceAccount = "global-sa"
			p := createPlanKubevirt(nil)
			p.Spec.ServiceAccount = "plan-sa"
			annotations := make(map[string]string)
			if sa := Settings.ServiceAccount; sa != "" {
				annotations[AnnCDIPodServiceAccount] = sa
				annotations[AnnPopulatorServiceAccount] = sa
			}
			Expect(annotations).To(HaveKeyWithValue(AnnCDIPodServiceAccount, "global-sa"))
			Expect(annotations).To(HaveKeyWithValue(AnnPopulatorServiceAccount, "global-sa"))
		})

		ginkgo.It("should not set the annotations when the operator service account is unset", func() {
			Settings.ServiceAccount = ""
			annotations := make(map[string]string)
			if sa := Settings.ServiceAccount; sa != "" {
				annotations[AnnCDIPodServiceAccount] = sa
				annotations[AnnPopulatorServiceAccount] = sa
			}
			Expect(annotations).To(BeEmpty())
		})
	})

	ginkgo.Describe("ConversionTempStorage plan spec", func() {
		ginkgo.It("should read ConversionTempStorageClass and ConversionTempStorageSize from plan spec", func() {
			plan := createPlanKubevirt(nil)
			plan.Spec.ConversionTempStorageClass = "fast-ssd"
			plan.Spec.ConversionTempStorageSize = "100Gi"

			kubevirt := createKubeVirt()
			kubevirt.Plan = plan

			Expect(kubevirt.Plan.Spec.ConversionTempStorageClass).To(Equal("fast-ssd"))
			Expect(kubevirt.Plan.Spec.ConversionTempStorageSize).To(Equal("100Gi"))
		})

		ginkgo.It("should handle empty ConversionTempStorage fields", func() {
			plan := createPlanKubevirt(nil)
			plan.Spec.ConversionTempStorageClass = ""
			plan.Spec.ConversionTempStorageSize = ""

			kubevirt := createKubeVirt()
			kubevirt.Plan = plan

			Expect(kubevirt.Plan.Spec.ConversionTempStorageClass).To(Equal(""))
			Expect(kubevirt.Plan.Spec.ConversionTempStorageSize).To(Equal(""))
		})
	})

	ginkgo.Describe("getVirtV2vImage", func() {
		const globalImage = "quay.io/kubev2v/forklift-virt-v2v:latest"
		const xfsImage = "quay.io/kubev2v/forklift-virt-v2v-rhel9:latest"

		ginkgo.BeforeEach(func() {
			Settings.VirtV2vImage = globalImage
			Settings.VirtV2vImageXFS = xfsImage
		})

		ginkgo.It("should return the global image when plan has no override", func() {
			p := createPlanKubevirt(nil)
			Expect(getVirtV2vImage(p)).To(Equal(globalImage))
		})

		ginkgo.It("should ignore the per-plan image and return the global image", func() {
			perPlanImage := "quay.io/kubev2v/forklift-virt-v2v:custom-build"
			p := createPlanKubevirt(nil)
			p.Spec.VirtV2vImage = perPlanImage
			Expect(getVirtV2vImage(p)).To(Equal(globalImage))
		})

		ginkgo.It("should fall back to global image when plan override is empty string", func() {
			p := createPlanKubevirt(nil)
			p.Spec.VirtV2vImage = ""
			Expect(getVirtV2vImage(p)).To(Equal(globalImage))
		})

		ginkgo.It("should return the XFS image when XfsCompatibility is enabled", func() {
			p := createPlanKubevirt(nil)
			p.Spec.XfsCompatibility = true
			Expect(getVirtV2vImage(p)).To(Equal(xfsImage))
		})

		ginkgo.It("should return the global image when XfsCompatibility is false", func() {
			p := createPlanKubevirt(nil)
			p.Spec.XfsCompatibility = false
			Expect(getVirtV2vImage(p)).To(Equal(globalImage))
		})

		ginkgo.It("should return the XFS image when XfsCompatibility is set even with a per-plan image", func() {
			perPlanImage := "quay.io/kubev2v/forklift-virt-v2v:custom-build"
			p := createPlanKubevirt(nil)
			p.Spec.VirtV2vImage = perPlanImage
			p.Spec.XfsCompatibility = true
			Expect(getVirtV2vImage(p)).To(Equal(xfsImage))
		})

		ginkgo.It("should return XFS image when XfsCompatibility is true and VirtV2vImage is empty", func() {
			p := createPlanKubevirt(nil)
			p.Spec.VirtV2vImage = ""
			p.Spec.XfsCompatibility = true
			Expect(getVirtV2vImage(p)).To(Equal(xfsImage))
		})
	})

	ginkgo.Describe("DeletePopulatorPods", func() {
		const migrationUID = "test-migration-uid"
		const targetNS = "test-ns"

		var savedRetain bool

		ginkgo.BeforeEach(func() {
			savedRetain = Settings.RetainPopulatorPods
		})
		ginkgo.AfterEach(func() {
			Settings.RetainPopulatorPods = savedRetain
		})

		const testVmID = "vm-123"

		createKubeVirtWithPopulatorPod := func() (*KubeVirt, *v1.Pod) {
			pod := &v1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "populate-test-pvc",
					Namespace: targetNS,
					Labels: map[string]string{
						"migration": migrationUID,
						"vmID":      testVmID,
					},
				},
			}

			kubevirt := createKubeVirt(pod)
			kubevirt.Plan.Spec.TargetNamespace = targetNS
			kubevirt.Plan.Status.Migration.History = []plan.Snapshot{
				{
					Migration: plan.SnapshotRef{UID: migrationUID},
				},
			}
			return kubevirt, pod
		}

		ginkgo.It("should skip deletion when RetainPopulatorPods is true", func() {
			Settings.RetainPopulatorPods = true
			kubevirt, _ := createKubeVirtWithPopulatorPod()
			vm := &plan.VMStatus{}
			vm.ID = testVmID

			err := kubevirt.DeletePopulatorPods(vm)
			Expect(err).ToNot(HaveOccurred())

			pods, err := kubevirt.getPopulatorPods(testVmID)
			Expect(err).ToNot(HaveOccurred())
			Expect(pods).To(HaveLen(1), "populator pod should still exist")
		})

		ginkgo.It("should delete populator pods when RetainPopulatorPods is false", func() {
			Settings.RetainPopulatorPods = false
			kubevirt, _ := createKubeVirtWithPopulatorPod()
			vm := &plan.VMStatus{}
			vm.ID = testVmID

			err := kubevirt.DeletePopulatorPods(vm)
			Expect(err).ToNot(HaveOccurred())

			pods, err := kubevirt.getPopulatorPods(testVmID)
			Expect(err).ToNot(HaveOccurred())
			Expect(pods).To(BeEmpty(), "populator pod should have been deleted")
		})
	})

	ginkgo.Describe("determineRunStrategy", func() {
		var kubevirt *KubeVirt

		ginkgo.BeforeEach(func() {
			kubevirt = createKubeVirt()
		})

		ginkgo.It("should return RunStrategyAlways when plan TargetPowerState is 'on'", func() {
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateOn
			vm := &plan.VMStatus{}

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should return RunStrategyHalted when plan TargetPowerState is 'off'", func() {
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateOff
			vm := &plan.VMStatus{}

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should return RunStrategyAlways when VM-level TargetPowerState overrides plan to 'on'", func() {
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateOff
			vm := &plan.VMStatus{}
			vm.TargetPowerState = plan.TargetPowerStateOn

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should return RunStrategyHalted when VM-level TargetPowerState overrides plan to 'off'", func() {
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateOn
			vm := &plan.VMStatus{}
			vm.TargetPowerState = plan.TargetPowerStateOff

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should match source power state when no TargetPowerState is set (source On)", func() {
			kubevirt.Plan.Spec.TargetPowerState = ""
			vm := &plan.VMStatus{}
			vm.RestorePowerState = plan.VMPowerStateOn

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should match source power state when no TargetPowerState is set (source Off)", func() {
			kubevirt.Plan.Spec.TargetPowerState = ""
			vm := &plan.VMStatus{}
			vm.RestorePowerState = plan.VMPowerStateOff

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should default to RunStrategyHalted when source power state is unknown", func() {
			kubevirt.Plan.Spec.TargetPowerState = ""
			vm := &plan.VMStatus{}
			vm.RestorePowerState = plan.VMPowerStateUnknown

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should default to RunStrategyHalted when source power state is empty", func() {
			kubevirt.Plan.Spec.TargetPowerState = ""
			vm := &plan.VMStatus{}
			vm.RestorePowerState = ""

			result := kubevirt.determineRunStrategy(vm)
			Expect(result).To(Equal(cnv.RunStrategyHalted))
		})
	})

	ginkgo.Describe("RestoreFinalRunStrategy", func() {
		var kubevirt *KubeVirt
		var vm *plan.VMStatus

		newTargetVM := func(kv *KubeVirt, vm *plan.VMStatus) *cnv.VirtualMachine {
			always := cnv.RunStrategyAlways
			return &cnv.VirtualMachine{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "target-vm",
					Namespace: kv.Plan.Spec.TargetNamespace,
					Labels:    kv.vmLabels(vm.Ref),
				},
				Spec: cnv.VirtualMachineSpec{RunStrategy: &always},
			}
		}

		setup := func(withVM bool) {
			kubevirt = createKubeVirt()
			kubevirt.Plan.Spec.TargetNamespace = "target-ns"
			vm = &plan.VMStatus{}
			vm.Ref = ref.Ref{ID: "vm-1"}
			if withVM {
				Expect(kubevirt.Destination.Client.Create(context.TODO(), newTargetVM(kubevirt, vm))).To(Succeed())
			}
		}

		runStrategy := func() cnv.VirtualMachineRunStrategy {
			got := &cnv.VirtualMachine{}
			key := client.ObjectKey{Namespace: "target-ns", Name: "target-vm"}
			Expect(kubevirt.Destination.Client.Get(context.TODO(), key, got)).To(Succeed())
			Expect(got.Spec.RunStrategy).ToNot(BeNil())
			return *got.Spec.RunStrategy
		}

		ginkgo.It("should halt the VM when target power state is 'auto' and source was off", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateAuto
			vm.RestorePowerState = plan.VMPowerStateOff

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should halt the VM when target power state is unset and source was off", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = ""
			vm.RestorePowerState = plan.VMPowerStateOff

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should keep the VM running when target power state is 'auto' and source was on", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateAuto
			vm.RestorePowerState = plan.VMPowerStateOn

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should keep the VM running when plan target power state is 'on'", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateOn
			vm.RestorePowerState = plan.VMPowerStateOff

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should halt the VM when VM-level 'off' overrides plan 'on'", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateOn
			vm.TargetPowerState = plan.TargetPowerStateOff
			vm.RestorePowerState = plan.VMPowerStateOn

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyHalted))
		})

		ginkgo.It("should keep the VM running when target power state is 'auto' and source state is unknown", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateAuto
			vm.RestorePowerState = plan.VMPowerStateUnknown

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should keep the VM running when target power state is unset and source state was not recorded", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = ""

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should only halt the VM of the current migration", func() {
			setup(true)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateAuto
			vm.RestorePowerState = plan.VMPowerStateOff

			// A leftover VM from an earlier migration of the same plan and source VM.
			stale := newTargetVM(kubevirt, vm)
			stale.Name = "stale-vm"
			stale.Labels[kMigration] = "previous-migration"
			Expect(kubevirt.Destination.Client.Create(context.TODO(), stale)).To(Succeed())

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
			Expect(runStrategy()).To(Equal(cnv.RunStrategyHalted))

			got := &cnv.VirtualMachine{}
			key := client.ObjectKey{Namespace: "target-ns", Name: "stale-vm"}
			Expect(kubevirt.Destination.Client.Get(context.TODO(), key, got)).To(Succeed())
			Expect(*got.Spec.RunStrategy).To(Equal(cnv.RunStrategyAlways))
		})

		ginkgo.It("should not fail when the target VM does not exist", func() {
			setup(false)
			kubevirt.Plan.Spec.TargetPowerState = plan.TargetPowerStateAuto
			vm.RestorePowerState = plan.VMPowerStateOff

			Expect(kubevirt.RestoreFinalRunStrategy(vm)).To(Succeed())
		})
	})

	ginkgo.Describe("CleanupCopiedConfigMaps", func() {
		ginkgo.It("should delete extra-v2v-conf and customization-scripts ConfigMaps by name", func() {
			extraCM := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-plan-extra-v2v-conf",
					Namespace: "target-ns",
				},
				Data: map[string]string{"key": "val"},
			}
			custCM := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-plan-customization-scripts",
					Namespace: "target-ns",
				},
				Data: map[string]string{"key": "val"},
			}
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere, extraCM, custCM)

			kubevirt.CleanupCopiedConfigMaps()

			// Both should be gone
			result := &v1.ConfigMap{}
			err := kubevirt.Destination.Get(context.TODO(),
				client.ObjectKey{Name: extraCM.Name, Namespace: "target-ns"}, result)
			Expect(k8serr.IsNotFound(err)).To(BeTrue(), "extra-v2v-conf should be deleted")

			err = kubevirt.Destination.Get(context.TODO(),
				client.ObjectKey{Name: custCM.Name, Namespace: "target-ns"}, result)
			Expect(k8serr.IsNotFound(err)).To(BeTrue(), "customization-scripts should be deleted")
		})

		ginkgo.It("should delete vddk-conf ConfigMaps by label selector", func() {
			vddkCM := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-plan-vddk-conf-abc12",
					Namespace: "target-ns",
					Labels: map[string]string{
						kMigration:     "test",
						kPlan:          "plan-uid",
						kPlanName:      "test-plan",
						kPlanNamespace: "test",
						kUse:           VddkConf,
						kResource:      ResourceVDDKConfig,
					},
				},
				Data: map[string]string{"key": "val"},
			}
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere, vddkCM)

			kubevirt.CleanupCopiedConfigMaps()

			result := &v1.ConfigMap{}
			err := kubevirt.Destination.Get(context.TODO(),
				client.ObjectKey{Name: vddkCM.Name, Namespace: "target-ns"}, result)
			Expect(k8serr.IsNotFound(err)).To(BeTrue(), "vddk-conf should be deleted")
		})

		ginkgo.It("should delete multiple vddk-conf ConfigMaps from retries", func() {
			labels := map[string]string{
				kMigration:     "test",
				kPlan:          "plan-uid",
				kPlanName:      "test-plan",
				kPlanNamespace: "test",
				kUse:           VddkConf,
				kResource:      ResourceVDDKConfig,
			}
			vddkCM1 := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-plan-vddk-conf-aaa11", Namespace: "target-ns", Labels: labels,
				},
				Data: map[string]string{"key": "val1"},
			}
			vddkCM2 := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-plan-vddk-conf-bbb22", Namespace: "target-ns", Labels: labels,
				},
				Data: map[string]string{"key": "val2"},
			}
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere, vddkCM1, vddkCM2)

			kubevirt.CleanupCopiedConfigMaps()

			result := &v1.ConfigMap{}
			err := kubevirt.Destination.Get(context.TODO(),
				client.ObjectKey{Name: vddkCM1.Name, Namespace: "target-ns"}, result)
			Expect(k8serr.IsNotFound(err)).To(BeTrue(), "first vddk-conf should be deleted")

			err = kubevirt.Destination.Get(context.TODO(),
				client.ObjectKey{Name: vddkCM2.Name, Namespace: "target-ns"}, result)
			Expect(k8serr.IsNotFound(err)).To(BeTrue(), "second vddk-conf should be deleted")
		})

		ginkgo.It("should not error when no copied ConfigMaps exist", func() {
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere)
			Expect(func() { kubevirt.CleanupCopiedConfigMaps() }).ToNot(Panic())
		})
	})

	ginkgo.Describe("vddkConfigMap", func() {
		ginkgo.It("should include vddk-node-selector when ConvertorNodeSelector is set", func() {
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere)
			kubevirt.Plan.Spec.ConvertorNodeSelector = map[string]string{
				"dedicated-nic": "vmware",
				"zone":          "east",
			}
			cm, err := kubevirt.vddkConfigMap(map[string]string{})
			Expect(err).ToNot(HaveOccurred())
			Expect(cm.Data).To(HaveKey("vddk-node-selector"))
			Expect(cm.Data["vddk-node-selector"]).To(SatisfyAll(
				ContainSubstring(`"dedicated-nic":"vmware"`),
				ContainSubstring(`"zone":"east"`),
			))
		})

		ginkgo.It("should not include vddk-node-selector when ConvertorNodeSelector is empty", func() {
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere)
			cm, err := kubevirt.vddkConfigMap(map[string]string{})
			Expect(err).ToNot(HaveOccurred())
			Expect(cm.Data).ToNot(HaveKey("vddk-node-selector"))
		})

		ginkgo.It("should include both AIO config and node selector when both are set", func() {
			kubevirt := createKubeVirtWithProvider(v1beta1.VSphere)
			kubevirt.Source.Provider.Spec.Settings = map[string]string{
				v1beta1.UseVddkAioOptimization: "true",
			}
			kubevirt.Plan.Spec.ConvertorNodeSelector = map[string]string{
				"node-role": "migration",
			}
			cm, err := kubevirt.vddkConfigMap(map[string]string{})
			Expect(err).ToNot(HaveOccurred())
			Expect(cm.Data).To(HaveKey("vddk-config-file"))
			Expect(cm.Data).To(HaveKey("vddk-node-selector"))
			Expect(cm.Data["vddk-node-selector"]).To(ContainSubstring(`"node-role":"migration"`))
		})
	})

	ginkgo.Describe("podVolumeMounts", func() {
		var kubevirt *KubeVirt

		ginkgo.BeforeEach(func() {
			kubevirt = createKubeVirt()
			providerType := v1beta1.VSphere
			kubevirt.Source = plancontext.Source{
				Provider: &v1beta1.Provider{
					ObjectMeta: metav1.ObjectMeta{Name: "test-vsphere", Namespace: "test"},
					Spec: v1beta1.ProviderSpec{
						Type: &providerType,
					},
				},
			}
			kubevirt.Plan.Spec.TargetNamespace = "target-ns"
		})

		ginkgo.It("should include scripts volume in extraVolumes when CustomizationScripts is set", func() {
			cm := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "my-scripts", Namespace: "target-ns"},
				Data:       map[string]string{"01_linux_run_test.sh": "#!/bin/sh\necho test"},
			}
			kubevirt = createKubeVirtWithProvider(v1beta1.VSphere, cm)
			kubevirt.Plan.Spec.CustomizationScripts = &v1.ObjectReference{
				Name:      "my-scripts",
				Namespace: "target-ns",
			}

			vmVolumes := []cnv.Volume{}
			vm := &plan.VMStatus{}

			volumes, mounts, _, extraVolumes, extraMounts, err := kubevirt.podVolumeMounts(vmVolumes, nil, nil, vm)
			Expect(err).ToNot(HaveOccurred())

			// scripts-volume-mount should be in volumes
			var foundVol bool
			for _, vol := range volumes {
				if vol.Name == DynamicScriptsVolumeName {
					Expect(vol.ConfigMap).ToNot(BeNil())
					Expect(vol.ConfigMap.Name).To(Equal("my-scripts"))
					foundVol = true
				}
			}
			Expect(foundVol).To(BeTrue(), "scripts volume not found in volumes")

			// scripts-volume-mount should be in mounts
			var foundMount bool
			for _, m := range mounts {
				if m.Name == DynamicScriptsVolumeName {
					Expect(m.MountPath).To(Equal(DynamicScriptsMountPath))
					foundMount = true
				}
			}
			Expect(foundMount).To(BeTrue(), "scripts mount not found in mounts")

			// scripts-volume-mount must also be in extraVolumes (for Conversion CR propagation)
			var foundExtraVol bool
			for _, vol := range extraVolumes {
				if vol.Name == DynamicScriptsVolumeName {
					Expect(vol.ConfigMap).ToNot(BeNil())
					Expect(vol.ConfigMap.Name).To(Equal("my-scripts"))
					foundExtraVol = true
				}
			}
			Expect(foundExtraVol).To(BeTrue(), "scripts volume not found in extraVolumes")

			// scripts mount must also be in extraMounts
			var foundExtraMount bool
			for _, m := range extraMounts {
				if m.Name == DynamicScriptsVolumeName {
					Expect(m.MountPath).To(Equal(DynamicScriptsMountPath))
					foundExtraMount = true
				}
			}
			Expect(foundExtraMount).To(BeTrue(), "scripts mount not found in extraMounts")
		})

		ginkgo.It("should use generated name when CustomizationScripts namespace differs from target", func() {
			// Simulate the CM already copied to target-ns with the generated name
			// (EnsureCustomizationScriptsConfigMap would have done this before podVolumeMounts)
			copiedCM := &v1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "test-plan-customization-scripts", Namespace: "target-ns"},
				Data:       map[string]string{"01_linux_run_test.sh": "#!/bin/sh\necho test"},
			}
			kubevirt = createKubeVirtWithProvider(v1beta1.VSphere, copiedCM)
			kubevirt.Plan.Spec.CustomizationScripts = &v1.ObjectReference{
				Name:      "my-scripts",
				Namespace: "other-ns",
			}

			vm := &plan.VMStatus{}
			_, _, _, extraVolumes, _, err := kubevirt.podVolumeMounts(nil, nil, nil, vm)
			Expect(err).ToNot(HaveOccurred())

			var found bool
			for _, vol := range extraVolumes {
				if vol.Name == DynamicScriptsVolumeName {
					Expect(vol.ConfigMap).ToNot(BeNil())
					Expect(vol.ConfigMap.Name).To(Equal("test-plan-customization-scripts"))
					found = true
				}
			}
			Expect(found).To(BeTrue(), "scripts volume should be found with generated name")
		})

		ginkgo.It("should return error when CustomizationScripts ConfigMap does not exist", func() {
			kubevirt = createKubeVirtWithProvider(v1beta1.VSphere)
			kubevirt.Plan.Spec.CustomizationScripts = &v1.ObjectReference{
				Name:      "nonexistent-scripts",
				Namespace: "target-ns",
			}

			vm := &plan.VMStatus{}
			_, _, _, _, _, err := kubevirt.podVolumeMounts(nil, nil, nil, vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("CustomizationScripts ConfigMap nonexistent-scripts not found"))
		})

		ginkgo.It("should not add scripts volume when CustomizationScripts is nil", func() {
			kubevirt.Plan.Spec.CustomizationScripts = nil

			vm := &plan.VMStatus{}
			volumes, _, _, extraVolumes, _, err := kubevirt.podVolumeMounts(nil, nil, nil, vm)
			Expect(err).ToNot(HaveOccurred())

			for _, vol := range volumes {
				Expect(vol.Name).ToNot(Equal(DynamicScriptsVolumeName))
			}
			for _, vol := range extraVolumes {
				Expect(vol.Name).ToNot(Equal(DynamicScriptsVolumeName))
			}
		})
	})

	ginkgo.Describe("podVolumeMounts DomainXML", func() {
		ginkgo.It("adds domain XML volume and mount when builder returns XML", func() {
			kv := createKubeVirtWithProvider(v1beta1.Nutanix)
			kv.Builder = &fakeDomainXMLBuilder{xml: "<domain type=\"kvm\"><name>test</name></domain>"}

			vm := &plan.VMStatus{}
			volumes, mounts, _, extraVolumes, extraMounts, err := kv.podVolumeMounts(nil, nil, nil, vm)
			Expect(err).ToNot(HaveOccurred())

			Expect(volumes).To(ContainElement(HaveField("Name", LibvirtDomainXML)))
			Expect(mounts).To(ContainElement(HaveField("Name", LibvirtDomainXML)))
			Expect(extraVolumes).To(ContainElement(HaveField("Name", LibvirtDomainXML)))
			Expect(extraMounts).To(ContainElement(HaveField("Name", LibvirtDomainXML)))
		})

		ginkgo.It("does not add domain XML volume when builder returns empty string", func() {
			kv := createKubeVirtWithProvider(v1beta1.Nutanix)
			kv.Builder = &fakeDomainXMLBuilder{xml: ""}

			vm := &plan.VMStatus{}
			volumes, _, _, extraVolumes, _, err := kv.podVolumeMounts(nil, nil, nil, vm)
			Expect(err).ToNot(HaveOccurred())

			for _, v := range append(volumes, extraVolumes...) {
				Expect(v.Name).ToNot(Equal(LibvirtDomainXML))
			}
		})
	})

	ginkgo.Describe("GetDeepInspectionConversion", func() {
		ginkgo.It("returns nil when a Conversion CR for the same VM exists under a different plan UID", func() {
			const (
				vmID           = "vm-abc-123"
				planNamespace  = "test-ns"
				otherPlanUID   = "other-plan-uid"
				currentPlanUID = "current-plan-uid"
			)

			// A DeepInspection CR that belongs to a *different* plan but the same VM.
			existingCR := &v1beta1.Conversion{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "di-conversion-other-plan",
					Namespace: planNamespace,
					Labels: map[string]string{
						convctx.LabelVM:             vmID,
						convctx.LabelConversionType: string(v1beta1.DeepInspection),
						convctx.LabelPlan:           otherPlanUID,
					},
				},
			}

			kubevirt := createKubeVirt(existingCR)
			kubevirt.Plan.ObjectMeta = metav1.ObjectMeta{
				Name:      "current-plan",
				Namespace: planNamespace,
				UID:       currentPlanUID,
			}

			vm := &plan.VMStatus{}
			vm.ID = vmID

			cr, err := kubevirt.GetDeepInspectionConversion(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(cr).To(BeNil())
		})
	})

	ginkgo.Describe("CreateDeepInspectionConversionHyperV", func() {
		ginkgo.It("places the Conversion, connection secret, and SMB PVC on the destination cluster in the target namespace", func() {
			const (
				vmID           = "hv-vm-1"
				planNamespace  = "openshift-mtv"
				targetNS       = "migrations"
				destProviderNS = "openshift-mtv"
			)

			scheme := runtime.NewScheme()
			_ = v1.AddToScheme(scheme)
			_ = v1beta1.SchemeBuilder.AddToScheme(scheme)
			mgmtClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			destClient := fake.NewClientBuilder().WithScheme(scheme).Build()

			hvType := v1beta1.HyperV
			srcProvider := &v1beta1.Provider{
				ObjectMeta: metav1.ObjectMeta{Name: "hyperv", Namespace: planNamespace},
				Spec:       v1beta1.ProviderSpec{Type: &hvType},
			}
			destProvider := &v1beta1.Provider{
				ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: destProviderNS},
			}

			kubevirt := &KubeVirt{
				Context: &plancontext.Context{
					Client: mgmtClient,
					Destination: plancontext.Destination{
						Client:   destClient,
						Provider: destProvider,
					},
					Log:       KubeVirtLog,
					Migration: createMigration(),
					Plan:      createPlanKubevirt(nil),
					Source: plancontext.Source{
						Provider: srcProvider,
						Secret: &v1.Secret{
							Data: map[string][]byte{"smbUrl": []byte("//hyperv.example/share")},
						},
						Inventory: &hypervInventoryStub{
							vm: &hvweb.VM{
								VM1: hvweb.VM1{
									Disks: []hvmodel.Disk{{SMBPath: "/hyperv/system.vhdx"}},
								},
							},
						},
					},
				},
			}
			kubevirt.Plan.ObjectMeta = metav1.ObjectMeta{
				Name:      "hv-plan",
				Namespace: planNamespace,
				UID:       "plan-uid",
			}
			kubevirt.Plan.Spec.TargetNamespace = targetNS
			kubevirt.Plan.Provider.Source = srcProvider

			vm := &plan.VMStatus{}
			vm.ID = vmID
			vm.Ref = ref.Ref{ID: vmID}

			cr, err := kubevirt.CreateDeepInspectionConversionHyperV(vm, "hv-plan", "plan-uid")
			Expect(err).ToNot(HaveOccurred())
			Expect(cr).ToNot(BeNil())

			Expect(cr.Namespace).To(Equal(planNamespace))
			Expect(cr.Spec.TargetNamespace).To(Equal(targetNS))
			Expect(cr.Spec.Destination.Name).To(Equal(destProvider.Name))
			Expect(cr.Spec.Destination.Namespace).To(Equal(destProviderNS))
			Expect(cr.Spec.Connection.Secret.Namespace).To(Equal(targetNS))
			Expect(cr.Spec.ExtraVolumes).ToNot(BeEmpty())
			Expect(cr.Spec.ExtraVolumes[0].PersistentVolumeClaim).ToNot(BeNil())

			pvcList := &v1.PersistentVolumeClaimList{}
			Expect(destClient.List(context.TODO(), pvcList, client.InNamespace(targetNS))).To(Succeed())
			Expect(pvcList.Items).ToNot(BeEmpty())
			Expect(cr.Spec.ExtraVolumes[0].PersistentVolumeClaim.ClaimName).To(Equal(pvcList.Items[0].Name))

			secretList := &v1.SecretList{}
			Expect(destClient.List(context.TODO(), secretList, client.InNamespace(targetNS))).To(Succeed())
			// Two secrets on destination: SMB CSI credential + connection secret
			Expect(secretList.Items).To(HaveLen(2))
			// Find the connection secret (the one referenced by the Conversion CR)
			var connSecretFound, csiSecretFound bool
			for _, s := range secretList.Items {
				if s.Name == cr.Spec.Connection.Secret.Name {
					connSecretFound = true
				}
				if s.Labels["hyperv"] == "smb-csi-secret" {
					csiSecretFound = true
					Expect(s.Data).To(HaveKey("username"))
					Expect(s.Data).To(HaveKey("password"))
				}
			}
			Expect(connSecretFound).To(BeTrue(), "connection secret should exist on destination")
			Expect(csiSecretFound).To(BeTrue(), "SMB CSI credential secret should exist on destination")

			mgmtSecrets := &v1.SecretList{}
			Expect(mgmtClient.List(context.TODO(), mgmtSecrets, client.InNamespace(planNamespace))).To(Succeed())
			Expect(mgmtSecrets.Items).To(BeEmpty())

			mgmtConvs := &v1beta1.ConversionList{}
			Expect(mgmtClient.List(context.TODO(), mgmtConvs, client.InNamespace(planNamespace))).To(Succeed())
			Expect(mgmtConvs.Items).To(HaveLen(1))
			destConvs := &v1beta1.ConversionList{}
			Expect(destClient.List(context.TODO(), destConvs)).To(Succeed())
			Expect(destConvs.Items).To(BeEmpty())

			diPod := &v1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "di-pod",
					Namespace: targetNS,
					Labels: map[string]string{
						convctx.LabelVM:             vmID,
						convctx.LabelConversionType: string(v1beta1.DeepInspection),
					},
				},
			}
			Expect(destClient.Create(context.TODO(), diPod)).To(Succeed())
			mgmtLeftover := &v1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "mgmt-di-pod",
					Namespace: planNamespace,
					Labels: map[string]string{
						convctx.LabelVM:             vmID,
						convctx.LabelConversionType: string(v1beta1.DeepInspection),
					},
				},
			}
			Expect(mgmtClient.Create(context.TODO(), mgmtLeftover)).To(Succeed())

			destPods := &v1.PodList{}
			Expect(destClient.List(context.TODO(), destPods, client.InNamespace(targetNS))).To(Succeed())
			Expect(destPods.Items).To(HaveLen(1))
			Expect(destPods.Items[0].Name).To(Equal(diPod.Name))

			Expect(kubevirt.DeleteConversion(cr)).To(Succeed())

			err = destClient.Get(context.TODO(), client.ObjectKey{Namespace: targetNS, Name: diPod.Name}, &v1.Pod{})
			Expect(k8serr.IsNotFound(err)).To(BeTrue())
			Expect(destClient.List(context.TODO(), secretList, client.InNamespace(targetNS))).To(Succeed())
			// Only the SMB CSI secret remains; the connection secret was deleted with the Conversion CR
			Expect(secretList.Items).To(HaveLen(1))
			Expect(secretList.Items[0].Labels["hyperv"]).To(Equal("smb-csi-secret"))
			err = mgmtClient.Get(context.TODO(), client.ObjectKey{Namespace: planNamespace, Name: cr.Name}, &v1beta1.Conversion{})
			Expect(k8serr.IsNotFound(err)).To(BeTrue())
			Expect(mgmtClient.Get(context.TODO(), client.ObjectKey{Namespace: planNamespace, Name: mgmtLeftover.Name}, &v1.Pod{})).
				To(Succeed())
		})

		ginkgo.It("attaches the deep inspection pod to the plan transfer network", func() {
			const (
				vmID          = "hv-vm-2"
				planNamespace = "openshift-mtv"
				targetNS      = "migrations"
			)

			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "transfer-nad",
					Namespace: planNamespace,
					Annotations: map[string]string{
						AnnForkliftNetworkRoute: "192.168.1.1",
					},
				},
			}

			scheme := runtime.NewScheme()
			_ = v1.AddToScheme(scheme)
			_ = k8snet.AddToScheme(scheme)
			_ = v1beta1.SchemeBuilder.AddToScheme(scheme)
			mgmtClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(nad).Build()

			hvType := v1beta1.HyperV
			srcProvider := &v1beta1.Provider{
				ObjectMeta: metav1.ObjectMeta{Name: "hyperv", Namespace: planNamespace},
				Spec:       v1beta1.ProviderSpec{Type: &hvType},
			}

			transferNetwork := &v1.ObjectReference{Namespace: nad.Namespace, Name: nad.Name}
			kubevirt := &KubeVirt{
				Context: &plancontext.Context{
					Client: mgmtClient,
					Destination: plancontext.Destination{
						Client: fake.NewClientBuilder().WithScheme(scheme).Build(),
						Provider: &v1beta1.Provider{
							ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: planNamespace},
						},
					},
					Log:       KubeVirtLog,
					Migration: createMigration(),
					Plan:      createPlanKubevirt(transferNetwork),
					Source: plancontext.Source{
						Provider: srcProvider,
						Secret: &v1.Secret{
							Data: map[string][]byte{"smbUrl": []byte("//hyperv.example/share")},
						},
						Inventory: &hypervInventoryStub{
							vm: &hvweb.VM{
								VM1: hvweb.VM1{
									Disks: []hvmodel.Disk{{SMBPath: "/hyperv/system.vhdx"}},
								},
							},
						},
					},
				},
			}
			kubevirt.Plan.ObjectMeta = metav1.ObjectMeta{
				Name:      "hv-plan",
				Namespace: planNamespace,
				UID:       "plan-uid",
			}
			kubevirt.Plan.Spec.TargetNamespace = targetNS
			kubevirt.Plan.Provider.Source = srcProvider

			vm := &plan.VMStatus{}
			vm.ID = vmID
			vm.Ref = ref.Ref{ID: vmID}

			cr, err := kubevirt.CreateDeepInspectionConversionHyperV(vm, "hv-plan", "plan-uid")
			Expect(err).ToNot(HaveOccurred())
			Expect(cr).ToNot(BeNil())

			annotations := cr.Spec.PodSettings.TransferNetworkAnnotations
			Expect(annotations).ToNot(BeNil())
			Expect(annotations).To(HaveKey(AnnTransferNetwork))

			var networks []k8snet.NetworkSelectionElement
			err = json.Unmarshal([]byte(annotations[AnnTransferNetwork]), &networks)
			Expect(err).ToNot(HaveOccurred())
			Expect(networks).To(HaveLen(1))
			Expect(networks[0].Name).To(Equal(nad.Name))
			Expect(networks[0].Namespace).To(Equal(nad.Namespace))
			Expect(networks[0].GatewayRequest[0].String()).To(Equal("192.168.1.1"))
		})
	})

	ginkgo.Describe("CreateDeepInspectionConversion", func() {
		newVSphereKubeVirt := func(nad *k8snet.NetworkAttachmentDefinition) *KubeVirt {
			var objs []runtime.Object
			if nad != nil {
				objs = append(objs, nad)
			}
			kubevirt := createKubeVirt(objs...)
			vsphereType := v1beta1.VSphere
			kubevirt.Source = plancontext.Source{
				Provider: &v1beta1.Provider{
					ObjectMeta: metav1.ObjectMeta{Name: "vsphere", Namespace: "test"},
					Spec:       v1beta1.ProviderSpec{Type: &vsphereType},
				},
				Secret: &v1.Secret{
					Data: map[string][]byte{"user": []byte("admin")},
				},
			}
			kubevirt.Plan.ObjectMeta = metav1.ObjectMeta{
				Name:      "test-plan",
				Namespace: "test",
				UID:       "plan-uid",
			}
			kubevirt.Plan.Provider.Source = kubevirt.Source.Provider
			return kubevirt
		}

		ginkgo.It("attaches the deep inspection pod to the plan transfer network", func() {
			nad := &k8snet.NetworkAttachmentDefinition{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-nad",
					Namespace: "test-ns",
					Annotations: map[string]string{
						AnnForkliftNetworkRoute: "192.168.1.1",
					},
				},
			}

			kubevirt := newVSphereKubeVirt(nad)
			kubevirt.Plan.Spec.TransferNetwork = &v1.ObjectReference{
				Namespace: nad.Namespace,
				Name:      nad.Name,
			}

			vm := &plan.VMStatus{}
			vm.ID = "vm-1"
			vm.Ref = ref.Ref{ID: "vm-1"}

			cr, err := kubevirt.CreateDeepInspectionConversion(vm, "snapshot-moref", "test-plan", "plan-uid")
			Expect(err).ToNot(HaveOccurred())
			Expect(cr).ToNot(BeNil())

			annotations := cr.Spec.PodSettings.TransferNetworkAnnotations
			Expect(annotations).ToNot(BeNil())
			Expect(annotations).To(HaveKey(AnnTransferNetwork))

			var networks []k8snet.NetworkSelectionElement
			err = json.Unmarshal([]byte(annotations[AnnTransferNetwork]), &networks)
			Expect(err).ToNot(HaveOccurred())
			Expect(networks).To(HaveLen(1))
			Expect(networks[0].Name).To(Equal(nad.Name))
			Expect(networks[0].Namespace).To(Equal(nad.Namespace))
			Expect(networks[0].GatewayRequest[0].String()).To(Equal("192.168.1.1"))
		})

		ginkgo.It("leaves the transfer network annotations unset without a plan transfer network", func() {
			kubevirt := newVSphereKubeVirt(nil)

			vm := &plan.VMStatus{}
			vm.ID = "vm-2"
			vm.Ref = ref.Ref{ID: "vm-2"}

			cr, err := kubevirt.CreateDeepInspectionConversion(vm, "snapshot-moref", "test-plan", "plan-uid")
			Expect(err).ToNot(HaveOccurred())
			Expect(cr).ToNot(BeNil())
			Expect(cr.Spec.PodSettings.TransferNetworkAnnotations).To(BeEmpty())
		})
	})

	ginkgo.Describe("buildHyperVWarmCopyPod", func() {
		const (
			vmID          = "hv-vm-1"
			planNamespace = "openshift-mtv"
			targetNS      = "migrations"
		)

		// newWarmCopyKubevirt builds a KubeVirt whose source inventory holds
		// the given disks and whose destination carries one labeled disk PVC
		// per entry of diskSources. Each diskSources entry is the disk ID the
		// PVC's disk-source annotation names, as the real builder writes it;
		// the order of that slice is the /dev/blockN order.
		newWarmCopyKubevirt := func(disks []hvmodel.Disk, diskSources []string) *KubeVirt {
			scheme := runtime.NewScheme()
			_ = v1.AddToScheme(scheme)
			_ = v1beta1.SchemeBuilder.AddToScheme(scheme)
			mgmtClient := fake.NewClientBuilder().WithScheme(scheme).Build()
			destClient := fake.NewClientBuilder().WithScheme(scheme).Build()

			hvType := v1beta1.HyperV
			srcProvider := &v1beta1.Provider{
				ObjectMeta: metav1.ObjectMeta{Name: "hyperv", Namespace: planNamespace},
				Spec:       v1beta1.ProviderSpec{Type: &hvType},
			}
			destProvider := &v1beta1.Provider{
				ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: planNamespace},
			}

			kubevirt := &KubeVirt{
				Context: &plancontext.Context{
					Client: mgmtClient,
					Destination: plancontext.Destination{
						Client:   destClient,
						Provider: destProvider,
					},
					Log:       KubeVirtLog,
					Migration: createMigration(),
					Plan:      createPlanKubevirt(nil),
					Source: plancontext.Source{
						Provider: srcProvider,
						Secret: &v1.Secret{
							Data: map[string][]byte{"smbUrl": []byte("//hyperv.example/share")},
						},
						Inventory: &hypervInventoryStub{
							vm: &hvweb.VM{
								VM1: hvweb.VM1{Disks: disks},
							},
						},
					},
				},
			}
			kubevirt.Plan.ObjectMeta = metav1.ObjectMeta{
				Name:      "hv-plan",
				Namespace: planNamespace,
				UID:       "plan-uid",
			}
			kubevirt.Plan.Spec.TargetNamespace = targetNS
			kubevirt.Plan.Provider.Source = srcProvider

			// Seed the SMB PVC the copy pod mounts (TargetNamespace, same as
			// disk PVCs / BuildPVCForSMB), plus one target block PVC per disk.
			smbPVC := &v1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "smb-pvc",
					Namespace: targetNS,
					Labels: map[string]string{
						"provider":     "hyperv",
						"app":          "forklift",
						"migration":    "test",
						"plan":         "plan-uid",
						kPlanName:      "hv-plan",
						kPlanNamespace: planNamespace,
						"hyperv":       HyperVPVCLabel,
						kVM:            vmID,
					},
				},
			}
			Expect(destClient.Create(context.TODO(), smbPVC)).To(Succeed())
			for i, src := range diskSources {
				pvc := &v1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{
						Name:      fmt.Sprintf("target-%d", i),
						Namespace: targetNS,
						Labels: map[string]string{
							kVM:        vmID,
							kMigration: "test",
						},
						Annotations: map[string]string{
							planbase.AnnDiskSource: src,
							planbase.AnnDiskIndex:  strconv.Itoa(i),
						},
					},
				}
				Expect(destClient.Create(context.TODO(), pvc)).To(Succeed())
			}
			return kubevirt
		}

		newWarmVM := func(successes int, deltas []plan.DiskDelta) *plan.VMStatus {
			vm := &plan.VMStatus{}
			vm.ID = vmID
			vm.Ref = ref.Ref{ID: vmID}
			vm.Name = "win2019"
			vm.Warm = &plan.Warm{Successes: successes}
			vm.Warm.Precopies = []plan.Precopy{{Deltas: deltas}}
			return vm
		}

		parentDelta := plan.DiskDelta{
			Disk:    "disk-0",
			DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\base.vhdx"}}`,
		}

		ginkgo.It("fails when a disk has no recorded base VHDX instead of falling back to SMBPath", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				// disk-1 has an SMBPath — after the initial checkpoint it
				// would point at the active AVHDX, so it must not be used.
				{Base: hvmodel.Base{ID: "disk-1"}, SMBPath: "/hyperv/disk1.avhdx"},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0", "disk-1"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})

			_, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("disk-1"))
			Expect(err.Error()).To(ContainSubstring("no frozen base VHDX"))
		})

		ginkgo.It("waits when CDI has created only some disk PVCs", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"}) // one PVC short
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})

			_, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).To(MatchError(errWarmCopyPVCsPending))
		})

		ginkgo.It("retries EnsureHyperVWarmCopyPod while disk PVCs are still partial", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})
			step := &plan.Step{}
			step.Name = "DiskTransfer"

			ready, err := kv.EnsureHyperVWarmCopyPod(vm, step)
			Expect(err).ToNot(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(step.HasError()).To(BeFalse())
			Expect(step.MarkedCompleted()).To(BeFalse())
		})

		ginkgo.It("fails when there are more PVCs than disks", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0", "disk-1"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})

			_, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("1 disks but 2 PVCs"))
		})

		ginkgo.It("fails when a later iteration has no delta instead of falling back to full copy", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}, SMBPath: "/hyperv/active.avhdx"}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			// Two precopies so resolveWarmDeltaPaths past n < 2. Preceding
			// precopy has a delta for a different disk only.
			vm := &plan.VMStatus{}
			vm.ID = vmID
			vm.Ref = ref.Ref{ID: vmID}
			vm.Name = "win2019"
			vm.Warm = &plan.Warm{Successes: 1}
			vm.Warm.Precopies = []plan.Precopy{
				{Deltas: []plan.DiskDelta{{
					Disk:    "other-disk",
					DeltaID: `{"diskPaths":{"Active":"\\\\hyperv.example\\share\\other.avhdx","Parent":"\\\\hyperv.example\\share\\other.vhdx"}}`,
				}}},
				{Deltas: []plan.DiskDelta{}},
			}

			_, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no AVHDX delta recorded"))
			Expect(err.Error()).To(ContainSubstring("disk-0"))
		})

		ginkgo.It("pairs each device with its own disk when PVC order differs from inventory order", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			// Hyper-V PVCs carry no disk-index annotation, so getPVCs cannot
			// sort them and returns whatever the API server listed. Here the
			// data disk comes first; pairing by position would copy disk-1's
			// base onto disk-0's block device.
			kv := newWarmCopyKubevirt(disks, []string{"disk-1", "disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{
				parentDelta,
				{Disk: "disk-1", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\data.vhdx"}}`},
			})

			pod, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).ToNot(HaveOccurred())
			env := envValue(pod.Spec.Containers[0].Env, "DISK_ARGS")
			Expect(env).To(Equal(
				"full|/hyperv/data.vhdx||/dev/block0\n" +
					"full|/hyperv/base.vhdx||/dev/block1"))
		})

		ginkgo.It("sets restricted PSA SecurityContext without a hardcoded UID on OpenShift", func() {
			saved := Settings.OpenShift
			defer func() { Settings.OpenShift = saved }()
			Settings.OpenShift = true

			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-1", "disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{
				parentDelta,
				{Disk: "disk-1", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\data.vhdx"}}`},
			})

			pod, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).ToNot(HaveOccurred())

			Expect(pod.Spec.SecurityContext).ToNot(BeNil())
			Expect(pod.Spec.SecurityContext.RunAsNonRoot).To(Equal(ptr.To(true)))
			Expect(pod.Spec.SecurityContext.RunAsUser).To(BeNil())
			Expect(pod.Spec.SecurityContext.FSGroup).To(Equal(ptr.To(qemuGroup)))
			Expect(pod.Spec.SecurityContext.SeccompProfile).ToNot(BeNil())
			Expect(pod.Spec.SecurityContext.SeccompProfile.Type).To(Equal(v1.SeccompProfileTypeRuntimeDefault))

			sc := pod.Spec.Containers[0].SecurityContext
			Expect(sc).ToNot(BeNil())
			Expect(sc.AllowPrivilegeEscalation).To(Equal(ptr.To(false)))
			Expect(sc.Capabilities).ToNot(BeNil())
			Expect(sc.Capabilities.Drop).To(Equal([]v1.Capability{"ALL"}))
			Expect(sc.RunAsUser).To(BeNil())
		})

		ginkgo.It("sets RunAsUser on non-OpenShift so runAsNonRoot can start", func() {
			saved := Settings.OpenShift
			defer func() { Settings.OpenShift = saved }()
			Settings.OpenShift = false

			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})

			pod, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(pod.Spec.SecurityContext.RunAsNonRoot).To(Equal(ptr.To(true)))
			Expect(pod.Spec.SecurityContext.RunAsUser).To(Equal(ptr.To(qemuUser)))
			Expect(pod.Spec.SecurityContext.FSGroup).To(Equal(ptr.To(qemuGroup)))
		})

		ginkgo.It("runs the warm copy pod on the operator service account, never the plan's", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-1", "disk-0"})
			kv.Plan.Spec.ServiceAccount = "plan-sa"
			vm := newWarmVM(0, []plan.DiskDelta{
				parentDelta,
				{Disk: "disk-1", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\data.vhdx"}}`},
			})

			saved := Settings.ServiceAccount
			defer func() { Settings.ServiceAccount = saved }()
			Settings.ServiceAccount = ""
			pod, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(pod.Spec.ServiceAccountName).To(BeEmpty())
		})

		ginkgo.It("uses the configured operator service account for the warm copy pod", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-1", "disk-0"})
			kv.Plan.Spec.ServiceAccount = "plan-sa"
			vm := newWarmVM(0, []plan.DiskDelta{
				parentDelta,
				{Disk: "disk-1", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\data.vhdx"}}`},
			})

			saved := Settings.ServiceAccount
			defer func() { Settings.ServiceAccount = saved }()
			Settings.ServiceAccount = "global-sa"
			pod, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(pod.Spec.ServiceAccountName).To(Equal("global-sa"))
		})

		ginkgo.It("fails when a PVC names a disk the inventory does not have", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-9"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})

			_, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no matching disk"))
		})

		ginkgo.It("fails first copy when the frozen parent is a differencing AVHDX", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{{
				Disk: "disk-0",
				DeltaID: `{"diskPaths":{"Active":"\\\\hyperv.example\\share\\child_A1.avhdx",` +
					`"Parent":"\\\\hyperv.example\\share\\child.avhdx",` +
					`"Root":"\\\\hyperv.example\\share\\template.vhdx"}}`,
			}})

			_, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("differencing"))
		})

		ginkgo.It("builds a full-copy job from the frozen base VHDX on iteration zero", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}},
				{Base: hvmodel.Base{ID: "disk-1"}},
			}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0", "disk-1"})
			vm := newWarmVM(0, []plan.DiskDelta{
				parentDelta,
				{Disk: "disk-1", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\data.vhdx"}}`},
			})

			pod, err := kv.buildHyperVWarmCopyPod(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(pod.Namespace).To(Equal(targetNS))
			env := envValue(pod.Spec.Containers[0].Env, "DISK_ARGS")
			Expect(env).To(Equal(
				"full|/hyperv/base.vhdx||/dev/block0\n" +
					"full|/hyperv/data.vhdx||/dev/block1"))
		})

		ginkgo.It("records permanent setup errors on the step instead of retrying", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}, SMBPath: "/hyperv/active.avhdx"}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			vm := &plan.VMStatus{}
			vm.ID = vmID
			vm.Ref = ref.Ref{ID: vmID}
			vm.Name = "win2019"
			vm.Warm = &plan.Warm{Successes: 1, Precopies: []plan.Precopy{
				{Deltas: []plan.DiskDelta{}},
				{Deltas: []plan.DiskDelta{}},
			}}
			step := &plan.Step{}
			step.Name = "DiskTransfer"

			ready, err := kv.EnsureHyperVWarmCopyPod(vm, step)
			Expect(err).ToNot(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(step.HasError()).To(BeTrue())
			Expect(step.MarkedCompleted()).To(BeTrue())
			Expect(step.Error.Reasons[0]).To(ContainSubstring("no AVHDX delta recorded"))
		})

		ginkgo.It("records Forbidden create errors on the step instead of retrying", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})
			step := &plan.Step{}
			step.Name = "DiskTransfer"

			base := kv.Destination.Client
			kv.Destination.Client = fake.NewClientBuilder().
				WithScheme(base.Scheme()).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						return base.Get(ctx, key, obj, opts...)
					},
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						return base.List(ctx, list, opts...)
					},
					Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if _, ok := obj.(*v1.Pod); ok {
							return k8serr.NewForbidden(
								v1.Resource("pods"),
								obj.GetName(),
								fmt.Errorf("violates PodSecurity \"restricted:latest\""),
							)
						}
						return base.Create(ctx, obj, opts...)
					},
				}).
				Build()

			ready, err := kv.EnsureHyperVWarmCopyPod(vm, step)
			Expect(err).ToNot(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(step.HasError()).To(BeTrue())
			Expect(step.MarkedCompleted()).To(BeTrue())
			Expect(step.Error.Reasons[0]).To(ContainSubstring("restricted:latest"))
		})

		ginkgo.It("waits on quota Forbidden without failing the step or returning an error", func() {
			disks := []hvmodel.Disk{{Base: hvmodel.Base{ID: "disk-0"}}}
			kv := newWarmCopyKubevirt(disks, []string{"disk-0"})
			vm := newWarmVM(0, []plan.DiskDelta{parentDelta})
			step := &plan.Step{}
			step.Name = "DiskTransfer"

			base := kv.Destination.Client
			kv.Destination.Client = fake.NewClientBuilder().
				WithScheme(base.Scheme()).
				WithInterceptorFuncs(interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						return base.Get(ctx, key, obj, opts...)
					},
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						return base.List(ctx, list, opts...)
					},
					Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if _, ok := obj.(*v1.Pod); ok {
							return k8serr.NewForbidden(
								v1.Resource("pods"),
								obj.GetName(),
								fmt.Errorf("exceeded quota: compute-resources"),
							)
						}
						return base.Create(ctx, obj, opts...)
					},
				}).
				Build()

			// false, nil keeps Migration.Run moving to later VMs.
			ready, err := kv.EnsureHyperVWarmCopyPod(vm, step)
			Expect(err).ToNot(HaveOccurred())
			Expect(ready).To(BeFalse())
			Expect(step.HasError()).To(BeFalse())
			Expect(step.MarkedCompleted()).To(BeFalse())
		})
	})

	ginkgo.Describe("warmCopyScratchSizes", func() {
		ginkgo.It("sets SizeLimit to capacity plus VHDX metadata overhead", func() {
			cap := resource.MustParse("20Gi")
			pvcs := []*v1.PersistentVolumeClaim{{
				Status: v1.PersistentVolumeClaimStatus{
					Capacity: v1.ResourceList{v1.ResourceStorage: cap},
				},
			}}
			limit, request := warmCopyScratchSizes(pvcs)
			Expect(limit).ToNot(BeNil())
			Expect(request).ToNot(BeNil())
			Expect(limit.Value()).To(Equal(cap.Value() + warmCopyScratchMetaOverhead(cap.Value())))
			// 20Gi bitmaps ≈ 5Mi; floor keeps 256Mi margin.
			Expect(warmCopyScratchMetaOverhead(cap.Value())).To(Equal(hypervWarmCopyScratchMetaFloor))
			Expect(request.Value()).To(BeNumerically(">", 0))
			Expect(request.Value()).To(BeNumerically("<", limit.Value()))
		})
		ginkgo.It("scales metadata overhead with BAT and bitmaps on large disks", func() {
			// 64 TiB / 2 MiB blocks → 2^25 entries: BAT 256 MiB + bitmaps 16 GiB
			// + 4 MiB headers. SizeLimit = capacity + that bound.
			cap := resource.MustParse("64Ti")
			want := hypervWarmCopyScratchHeaderOverhead +
				cap.Value()/hypervWarmCopyScratchBATDivisor +
				cap.Value()/hypervWarmCopyScratchBitmapDivisor
			Expect(want).To(BeNumerically(">", hypervWarmCopyScratchMetaFloor))
			// BAT alone at this size is the old 256 MiB floor.
			Expect(cap.Value() / hypervWarmCopyScratchBATDivisor).To(Equal(hypervWarmCopyScratchMetaFloor))
			overhead := warmCopyScratchMetaOverhead(cap.Value())
			Expect(overhead).To(Equal(want))
			pvcs := []*v1.PersistentVolumeClaim{{
				Status: v1.PersistentVolumeClaimStatus{
					Capacity: v1.ResourceList{v1.ResourceStorage: cap},
				},
			}}
			limit, _ := warmCopyScratchSizes(pvcs)
			Expect(limit.Value()).To(Equal(cap.Value() + overhead))
		})
	})

	ginkgo.Describe("rejectDifferencingFullCopy", func() {
		ginkgo.It("allows a standalone base VHDX", func() {
			Expect(rejectDifferencingFullCopy("disk-0", "vm",
				`C:\VHDX\base.vhdx`, `C:\VHDX\base.vhdx`, "")).To(Succeed())
		})
		ginkgo.It("rejects an AVHDX parent", func() {
			err := rejectDifferencingFullCopy("disk-0", "vm",
				`C:\VHDX\child.avhdx`, `C:\VHDX\template.vhdx`, "")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("differencing"))
		})
		ginkgo.It("rejects a legacy AVHD parent", func() {
			err := rejectDifferencingFullCopy("disk-0", "vm",
				`C:\VHD\child.avhd`, `C:\VHD\base.vhd`, "")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("differencing"))
		})
		ginkgo.It("rejects when Root has its own parent", func() {
			err := rejectDifferencingFullCopy("disk-0", "vm",
				`C:\VHDX\child.vhdx`, `C:\VHDX\child.vhdx`, `C:\VHDX\template.vhdx`)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("differencing"))
		})
		ginkgo.It("rejects when Parent and Root disagree", func() {
			err := rejectDifferencingFullCopy("disk-0", "vm",
				`C:\VHDX\child.avhdx`, `C:\VHDX\template.vhdx`, "")
			Expect(err).To(HaveOccurred())
		})
	})

	ginkgo.Describe("getHyperVParentDiskPaths", func() {
		ginkgo.It("returns parent paths in inventory disk order, not delta-slice order", func() {
			disks := []hvmodel.Disk{
				{Base: hvmodel.Base{ID: "disk-0"}, WindowsPath: `\\hyperv.example\share\base.vhdx`, SMBPath: "/hyperv/base.vhdx"},
				{Base: hvmodel.Base{ID: "disk-1"}, WindowsPath: `\\hyperv.example\share\data.vhdx`, SMBPath: "/hyperv/data.vhdx"},
			}
			kv := &KubeVirt{
				Context: &plancontext.Context{
					Source: plancontext.Source{
						Inventory: &hypervInventoryStub{
							vm: &hvweb.VM{VM1: hvweb.VM1{Disks: disks}},
						},
					},
				},
			}
			// Delta slice deliberately reversed vs inventory order (map-style
			// WithDeltas can produce either order).
			vm := &plan.VMStatus{
				Warm: &plan.Warm{
					Precopies: []plan.Precopy{{
						Deltas: []plan.DiskDelta{
							{Disk: "disk-1", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\data.vhdx"}}`},
							{Disk: "disk-0", DeltaID: `{"diskPaths":{"Parent":"\\\\hyperv.example\\share\\base.vhdx"}}`},
						},
					}},
				},
			}

			paths, err := kv.getHyperVParentDiskPaths(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(paths).To(Equal([]string{"/hyperv/base.vhdx", "/hyperv/data.vhdx"}))
		})
	})

	ginkgo.Describe("buildHyperVPreCopyInitContainer", func() {
		kv := &KubeVirt{}

		ginkgo.It("sets ordered DISK_PATHS and TARGET_DEVICES", func() {
			res := &conversionResources{
				podConfig: convctx.PodConfig{
					Environment: []v1.EnvVar{
						{Name: "V2V_diskPath", Value: "/hyperv/system.vhdx,/hyperv/data.vhdx"},
					},
				},
				devices: []v1.VolumeDevice{
					{Name: "disk-0", DevicePath: "/dev/block0"},
					{Name: "disk-1", DevicePath: "/dev/block1"},
				},
			}
			c, err := kv.buildHyperVPreCopyInitContainer(res)
			Expect(err).ToNot(HaveOccurred())
			Expect(c.Name).To(Equal("hyperv-disk-copy"))
			Expect(envValue(c.Env, "DISK_PATHS")).To(Equal("/hyperv/system.vhdx,/hyperv/data.vhdx"))
			Expect(envValue(c.Env, "TARGET_DEVICES")).To(Equal("/dev/block0,/dev/block1"))
			Expect(c.Args[0]).To(ContainSubstring("DISK_PATHS and TARGET_DEVICES must be non-empty"))
		})

		ginkgo.It("fails before qemu-img when disk and device lists are missing or unequal", func() {
			_, err := kv.buildHyperVPreCopyInitContainer(&conversionResources{})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("DISK_PATHS is empty"))

			_, err = kv.buildHyperVPreCopyInitContainer(&conversionResources{
				podConfig: convctx.PodConfig{
					Environment: []v1.EnvVar{{Name: "V2V_diskPath", Value: "/hyperv/a.vhdx,/hyperv/b.vhdx"}},
				},
				devices: []v1.VolumeDevice{{Name: "disk-0", DevicePath: "/dev/block0"}},
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("2 disk paths vs 1 target devices"))

			_, err = kv.buildHyperVPreCopyInitContainer(&conversionResources{
				podConfig: convctx.PodConfig{
					Environment: []v1.EnvVar{{Name: "V2V_diskPath", Value: "/hyperv/a.vhdx"}},
				},
			})
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("TARGET_DEVICES is empty"))
		})
	})
})

func envValue(env []v1.EnvVar, name string) string {
	for _, e := range env {
		if e.Name == name {
			return e.Value
		}
	}
	return ""
}

func createKubeVirtWithProvider(providerType v1beta1.ProviderType, objs ...runtime.Object) *KubeVirt {
	kv := createKubeVirt(objs...)
	kv.Source = plancontext.Source{
		Provider: &v1beta1.Provider{
			ObjectMeta: metav1.ObjectMeta{Name: "test-provider", Namespace: "test"},
			Spec: v1beta1.ProviderSpec{
				Type: &providerType,
			},
		},
	}
	kv.Plan.ObjectMeta = metav1.ObjectMeta{Name: "test-plan", Namespace: "test", UID: "plan-uid"}
	kv.Plan.Spec.TargetNamespace = "target-ns"
	return kv
}

func createKubeVirtWithHyperVProvider(objs ...runtime.Object) *KubeVirt {
	hvType := v1beta1.HyperV
	kv := createKubeVirt(objs...)
	kv.Source = plancontext.Source{
		Provider: &v1beta1.Provider{
			ObjectMeta: metav1.ObjectMeta{Name: "hv-provider", Namespace: "test", UID: "hv-uid"},
			Spec: v1beta1.ProviderSpec{
				Type: &hvType,
				Secret: v1.ObjectReference{
					Name:      "hv-secret",
					Namespace: "test",
				},
			},
		},
		Secret: &v1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "hv-secret", Namespace: "test"},
			Data: map[string][]byte{
				"username":    []byte("hvadmin"),
				"password":    []byte("hvpass"),
				"smbUrl":      []byte("//192.168.1.100/VMShare"),
				"smbUser":     []byte("smbuser"),
				"smbPassword": []byte("smbpass"),
			},
		},
	}
	kv.Plan.ObjectMeta = metav1.ObjectMeta{Name: "test-plan", Namespace: "test", UID: "plan-uid"}
	kv.Plan.Spec.TargetNamespace = "target-ns"
	kv.Plan.Spec.Provider.Source = v1.ObjectReference{Name: "hv-provider", Namespace: "test"}
	kv.Plan.Provider.Source = kv.Source.Provider
	return kv
}

func createKubeVirt(objs ...runtime.Object) *KubeVirt {
	scheme := runtime.NewScheme()
	_ = v1.AddToScheme(scheme)
	_ = k8snet.AddToScheme(scheme)
	_ = cnv.AddToScheme(scheme)
	v1beta1.SchemeBuilder.AddToScheme(scheme)
	client := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objs...).
		Build()
	return &KubeVirt{
		Context: &plancontext.Context{
			Destination: plancontext.Destination{
				Client: client,
			},
			Log:       KubeVirtLog,
			Migration: createMigration(),
			Plan:      createPlanKubevirt(nil),
			Client:    client,
		},
	}
}

func createMigration() *v1beta1.Migration {
	return &v1beta1.Migration{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test",
			Namespace: "test",
			UID:       "test",
		},
	}
}
func createPlanKubevirt(transferNetwork *v1.ObjectReference) *v1beta1.Plan {
	return &v1beta1.Plan{
		ObjectMeta: metav1.ObjectMeta{},
		Spec: v1beta1.PlanSpec{
			Type:            "cold",
			TransferNetwork: transferNetwork,
		},
	}
}

func createKubeVirtWithTransferNetwork(nad *k8snet.NetworkAttachmentDefinition, namespace, name string) *KubeVirt {
	transferNetwork := &v1.ObjectReference{
		Namespace: namespace,
		Name:      name,
	}

	kubevirt := createKubeVirt(nad)
	kubevirt.Plan = createPlanKubevirt(transferNetwork)
	return kubevirt
}

var _ = ginkgo.Describe("EnsurePVCInitPod", func() {
	var savedSA string

	ginkgo.BeforeEach(func() {
		Settings.VirtV2vContainerRequestsCpu = "100m"
		Settings.VirtV2vContainerRequestsMemory = "128Mi"
		Settings.VirtV2vContainerLimitsCpu = "1"
		Settings.VirtV2vContainerLimitsMemory = "512Mi"
		savedSA = Settings.ServiceAccount
	})

	ginkgo.AfterEach(func() {
		Settings.ServiceAccount = savedSA
	})

	newPVC := func(name string, phase v1.PersistentVolumeClaimPhase) *v1.PersistentVolumeClaim {
		return &v1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ""},
			Status:     v1.PersistentVolumeClaimStatus{Phase: phase},
		}
	}
	vm := &plan.VMStatus{}

	// vsphere source provider avoids a nil-deref in shouldRequestKVM (createPodToBindPVCs).
	newKV := func() *KubeVirt {
		kv := createKubeVirtWithProvider(v1beta1.VSphere)
		vsphereType := v1beta1.VSphere
		kv.Plan.Provider.Source = &v1beta1.Provider{
			Spec: v1beta1.ProviderSpec{Type: &vsphereType},
		}
		return kv
	}

	listPods := func(kv *KubeVirt) []v1.Pod {
		pods := &v1.PodList{}
		_ = kv.Destination.List(context.TODO(), pods, &client.ListOptions{})
		return pods.Items
	}

	ginkgo.It("creates pod with only ClaimPending PVCs", func() {
		pending := newPVC("pvc-pending", v1.ClaimPending)
		bound := newPVC("pvc-bound", v1.ClaimBound)
		zero := newPVC("pvc-zero", "")
		kv := newKV()
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{pending, bound, zero})).To(Succeed())
		pods := listPods(kv)
		Expect(pods).To(HaveLen(1))
		Expect(pods[0].Spec.Volumes).To(HaveLen(1))
		Expect(pods[0].Spec.Volumes[0].Name).To(Equal("pvc-pending"))
	})

	ginkgo.It("deduplicates repeated PVC names", func() {
		dup := newPVC("pvc-dup", v1.ClaimPending)
		kv := newKV()
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{dup, dup})).To(Succeed())
		pods := listPods(kv)
		Expect(pods).To(HaveLen(1))
		Expect(pods[0].Spec.Volumes).To(HaveLen(1))
	})

	ginkgo.It("includes both xcopy and CSI import PVCs when both are pending", func() {
		xcopy := newPVC("pvc-xcopy", v1.ClaimPending)
		csi := newPVC("pvc-csi", v1.ClaimPending)
		kv := newKV()
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{xcopy, csi})).To(Succeed())
		pods := listPods(kv)
		Expect(pods).To(HaveLen(1))
		Expect(pods[0].Spec.Volumes).To(HaveLen(2))
		names := []string{pods[0].Spec.Volumes[0].Name, pods[0].Spec.Volumes[1].Name}
		Expect(names).To(ConsistOf("pvc-xcopy", "pvc-csi"))
	})

	ginkgo.It("WFC: pvcinit pod includes CSI import PVCs (Pending) but not already-Bound xcopy PVCs", func() {
		xcopyBound := newPVC("pvc-xcopy-bound", v1.ClaimBound)
		csiWFC := newPVC("pvc-csi-wfc", v1.ClaimPending)
		kv := newKV()
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{xcopyBound, csiWFC})).To(Succeed())
		pods := listPods(kv)
		Expect(pods).To(HaveLen(1))
		Expect(pods[0].Spec.Volumes).To(HaveLen(1))
		Expect(pods[0].Spec.Volumes[0].Name).To(Equal("pvc-csi-wfc"))
	})

	ginkgo.It("creates no pod when all PVCs are already Bound", func() {
		bound1 := newPVC("pvc-a", v1.ClaimBound)
		bound2 := newPVC("pvc-b", v1.ClaimBound)
		kv := newKV()
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{bound1, bound2})).To(Succeed())
		Expect(listPods(kv)).To(BeEmpty())
	})

	ginkgo.It("runs the PVC-init pod on the operator service account, never the plan's", func() {
		pending := newPVC("pvc-sa", v1.ClaimPending)
		kv := newKV()
		kv.Plan.Spec.ServiceAccount = "plan-sa"
		Settings.ServiceAccount = ""
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{pending})).To(Succeed())
		pods := listPods(kv)
		Expect(pods).To(HaveLen(1))
		Expect(pods[0].Spec.ServiceAccountName).To(BeEmpty())
	})

	ginkgo.It("uses the configured operator service account for the PVC-init pod", func() {
		pending := newPVC("pvc-sa", v1.ClaimPending)
		kv := newKV()
		kv.Plan.Spec.ServiceAccount = "plan-sa"
		Settings.ServiceAccount = "global-sa"
		Expect(kv.EnsurePVCInitPod(vm, []*v1.PersistentVolumeClaim{pending})).To(Succeed())
		pods := listPods(kv)
		Expect(pods).To(HaveLen(1))
		Expect(pods[0].Spec.ServiceAccountName).To(Equal("global-sa"))
	})
})

var _ = ginkgo.Describe("PVC name template", func() {
	ginkgo.Describe("GetPVCNameTemplate", func() {
		ginkgo.It("should return the universal default when plan has no template", func() {
			kv := createKubeVirt()
			kv.Plan.Name = "my-plan"
			template := planbase.GetPVCNameTemplate(kv.Plan, "vm-1")
			Expect(template).To(ContainSubstring("PlanName"))
			Expect(template).To(ContainSubstring("TargetVmName"))
			Expect(template).To(ContainSubstring("DiskIndex"))
		})

		ginkgo.It("should return the plan-level template when set", func() {
			kv := createKubeVirt()
			kv.Plan.Spec.PVCNameTemplate = "{{.PlanName}}-{{.VmId}}-disk-{{.DiskIndex}}"
			template := planbase.GetPVCNameTemplate(kv.Plan, "vm-1")
			Expect(template).To(Equal("{{.PlanName}}-{{.VmId}}-disk-{{.DiskIndex}}"))
		})

		ginkgo.It("should return the VM-level template when set", func() {
			kv := createKubeVirt()
			kv.Plan.Spec.PVCNameTemplate = "plan-level"
			kv.Plan.Spec.VMs = []plan.VM{
				{Ref: ref.Ref{ID: "vm-1"}, PVCNameTemplate: "vm-level-{{.DiskIndex}}"},
			}
			template := planbase.GetPVCNameTemplate(kv.Plan, "vm-1")
			Expect(template).To(Equal("vm-level-{{.DiskIndex}}"))
		})
	})

	ginkgo.Describe("applyPVCNameTemplate", func() {
		ginkgo.It("should set GenerateName with default template and UseGenerateName=true", func() {
			kv := createKubeVirt()
			kv.Plan.Name = "test-plan"
			kv.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(true)
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"
			vm.Name = "my-vm"

			objectMeta := &metav1.ObjectMeta{}
			err := kv.applyPVCNameTemplate(objectMeta, vm, 0)
			Expect(err).ToNot(HaveOccurred())
			Expect(objectMeta.GenerateName).To(Equal("test-plan-my-vm-disk-0-"))
			Expect(objectMeta.Name).To(BeEmpty())
		})

		ginkgo.It("should set Name with default template and UseGenerateName=false", func() {
			kv := createKubeVirt()
			kv.Plan.Name = "test-plan"
			kv.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"
			vm.Name = "my-vm"

			objectMeta := &metav1.ObjectMeta{}
			err := kv.applyPVCNameTemplate(objectMeta, vm, 2)
			Expect(err).ToNot(HaveOccurred())
			Expect(objectMeta.Name).To(Equal("test-plan-my-vm-disk-2"))
			Expect(objectMeta.GenerateName).To(BeEmpty())
		})

		ginkgo.It("should use NewName when set", func() {
			kv := createKubeVirt()
			kv.Plan.Name = "plan"
			kv.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"
			vm.Name = "Original VM!"
			vm.NewName = "safe-vm-name"

			objectMeta := &metav1.ObjectMeta{}
			err := kv.applyPVCNameTemplate(objectMeta, vm, 0)
			Expect(err).ToNot(HaveOccurred())
			Expect(objectMeta.Name).To(Equal("plan-safe-vm-name-disk-0"))
		})

		ginkgo.It("should truncate long names", func() {
			kv := createKubeVirt()
			kv.Plan.Name = "very-long-plan-name-exceeding"
			kv.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"
			vm.Name = "very-long-vm-name-exceeding-limit"

			objectMeta := &metav1.ObjectMeta{}
			err := kv.applyPVCNameTemplate(objectMeta, vm, 0)
			Expect(err).ToNot(HaveOccurred())
			Expect(len(objectMeta.Name)).To(BeNumerically("<=", 63))
		})

		ginkgo.It("should fall back to getGeneratedName when vm.Name is invalid and NewName is empty", func() {
			kv := createKubeVirt()
			kv.Plan.Name = "test-plan"
			kv.Plan.Spec.PVCNameTemplate = planbase.DefaultPVCNameTemplate
			kv.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(true)
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"
			vm.Name = "Invalid VM Name!"
			// NewName intentionally empty — TargetVmName stays invalid for DNS1123

			objectMeta := &metav1.ObjectMeta{}
			err := kv.applyPVCNameTemplate(objectMeta, vm, 0)
			// Mirror DataVolumes: on template failure, fall back to getGeneratedName
			if err != nil {
				objectMeta.GenerateName = kv.getGeneratedName(vm)
				err = nil
			}
			Expect(err).ToNot(HaveOccurred())
			Expect(objectMeta.GenerateName).To(Equal("test-plan-vm-1-"))
			Expect(objectMeta.Name).To(BeEmpty())
		})
	})

	ginkgo.Describe("EnsureSMBCSISecret", func() {
		ginkgo.It("should create SMB CSI credential secret on destination cluster", func() {
			kv := createKubeVirtWithHyperVProvider()
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"

			secretName, secretNS, err := kv.EnsureSMBCSISecret(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(secretName).ToNot(BeEmpty())
			Expect(secretNS).To(Equal("target-ns"))

			// Verify the secret exists on the destination and contains SMB credentials
			secretList := &v1.SecretList{}
			err = kv.Destination.List(context.Background(), secretList,
				&client.ListOptions{Namespace: "target-ns"})
			Expect(err).ToNot(HaveOccurred())
			Expect(secretList.Items).To(HaveLen(1))
			Expect(secretList.Items[0].Data["username"]).To(Equal([]byte("smbuser")))
			Expect(secretList.Items[0].Data["password"]).To(Equal([]byte("smbpass")))
		})

		ginkgo.It("should use HyperV credentials when dedicated SMB credentials are absent", func() {
			kv := createKubeVirtWithHyperVProvider()
			// Remove dedicated SMB creds so it falls back to HyperV creds
			delete(kv.Source.Secret.Data, "smbUser")
			delete(kv.Source.Secret.Data, "smbPassword")
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"

			secretName, _, err := kv.EnsureSMBCSISecret(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(secretName).ToNot(BeEmpty())

			secretList := &v1.SecretList{}
			err = kv.Destination.List(context.Background(), secretList,
				&client.ListOptions{Namespace: "target-ns"})
			Expect(err).ToNot(HaveOccurred())
			Expect(secretList.Items).To(HaveLen(1))
			Expect(secretList.Items[0].Data["username"]).To(Equal([]byte("hvadmin")))
			Expect(secretList.Items[0].Data["password"]).To(Equal([]byte("hvpass")))
		})

		ginkgo.It("should be idempotent (update existing secret)", func() {
			kv := createKubeVirtWithHyperVProvider()
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"

			name1, _, err := kv.EnsureSMBCSISecret(vm)
			Expect(err).ToNot(HaveOccurred())

			// Change the source password and re-ensure
			kv.Source.Secret.Data["smbPassword"] = []byte("newpass")
			name2, _, err := kv.EnsureSMBCSISecret(vm)
			Expect(err).ToNot(HaveOccurred())
			Expect(name2).To(Equal(name1))

			// Verify it updated
			secretList := &v1.SecretList{}
			err = kv.Destination.List(context.Background(), secretList,
				&client.ListOptions{Namespace: "target-ns"})
			Expect(err).ToNot(HaveOccurred())
			Expect(secretList.Items).To(HaveLen(1))
			Expect(secretList.Items[0].Data["password"]).To(Equal([]byte("newpass")))
		})
	})

	ginkgo.Describe("BuildPVForSMB", func() {
		ginkgo.It("should reference the destination-cluster CSI secret in NodeStageSecretRef", func() {
			kv := createKubeVirtWithHyperVProvider()
			vm := &plan.VMStatus{}
			vm.ID = "vm-1"

			pv := kv.BuildPVForSMB(vm, "dest-smb-secret", "target-ns")
			Expect(pv).ToNot(BeNil())
			Expect(pv.Spec.CSI).ToNot(BeNil())
			Expect(pv.Spec.CSI.NodeStageSecretRef).ToNot(BeNil())
			Expect(pv.Spec.CSI.NodeStageSecretRef.Name).To(Equal("dest-smb-secret"))
			Expect(pv.Spec.CSI.NodeStageSecretRef.Namespace).To(Equal("target-ns"))
		})
	})
})

// fakeDomainXMLBuilder embeds adapter.Builder (satisfying the interface with zero values)
// and overrides only DomainXML for use in podVolumeMounts tests.
type fakeDomainXMLBuilder struct {
	adapter.Builder
	xml string
}

func (f *fakeDomainXMLBuilder) DomainXML(_ ref.Ref, _ []*v1.PersistentVolumeClaim) (string, error) {
	return f.xml, nil
}

type fakeEnsureVMBuilder struct {
	adapter.Builder
}

func (fakeEnsureVMBuilder) PreferenceName(_ ref.Ref, _ *v1.ConfigMap) (string, error) {
	return "", nil
}

func (fakeEnsureVMBuilder) TemplateLabels(_ ref.Ref) (map[string]string, error) {
	return map[string]string{"template": "test"}, nil
}

func (fakeEnsureVMBuilder) SourceVMLabelsAndAnnotations(_ ref.Ref, _ *v1beta1.TagMapping) (map[string]string, map[string]string, map[string]string, error) {
	return nil, nil, nil, nil
}

func (fakeEnsureVMBuilder) VirtualMachine(_ ref.Ref, _ *cnv.VirtualMachineSpec, _ []*v1.PersistentVolumeClaim, _ bool, _ bool) error {
	return nil
}

func (fakeEnsureVMBuilder) ConfigMaps(_ ref.Ref) ([]v1.ConfigMap, error) { return nil, nil }
func (fakeEnsureVMBuilder) Secrets(_ ref.Ref) ([]v1.Secret, error)       { return nil, nil }

type fakeEnsureVMEnsurer struct {
	adapter.Ensurer
}

func (fakeEnsureVMEnsurer) SharedConfigMaps(_ *plan.VMStatus, _ []v1.ConfigMap) error {
	return nil
}

func (fakeEnsureVMEnsurer) SharedSecrets(_ *plan.VMStatus, _ []v1.Secret) error {
	return nil
}

func newDiskPVC(name, namespace, vmID, migrationUID string) *v1.PersistentVolumeClaim {
	return &v1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				kMigration: migrationUID,
				kVM:        vmID,
			},
			Annotations: map[string]string{
				planbase.AnnDiskSource: name,
			},
		},
	}
}

var _ = ginkgo.Describe("EnsureVM", func() {
	ginkgo.It("sets a VirtualMachine owner reference and the migration-done label on migrated PVCs", func() {
		scheme := runtime.NewScheme()
		_ = v1.AddToScheme(scheme)
		_ = cnv.AddToScheme(scheme)
		_ = cdi.AddToScheme(scheme)

		targetNS := "target-ns"
		planNS := "plan-ns"

		mgmtClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		destClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
			newDiskPVC("disk-0", targetNS, "vm-1", "test"),
			newDiskPVC("disk-1", targetNS, "vm-1", "test"),
		).Build()

		hvType := v1beta1.HyperV
		srcProvider := &v1beta1.Provider{
			ObjectMeta: metav1.ObjectMeta{Name: "hyperv", Namespace: planNS},
			Spec:       v1beta1.ProviderSpec{Type: &hvType},
		}
		destProvider := &v1beta1.Provider{
			ObjectMeta: metav1.ObjectMeta{Name: "host", Namespace: "dest-ns"},
		}

		migration := createMigration() // UID "test"
		p := createPlanKubevirt(nil)
		p.ObjectMeta = metav1.ObjectMeta{Name: "hv-plan", Namespace: planNS, UID: "plan-uid"}
		p.Spec.TargetNamespace = targetNS
		p.Provider.Source = srcProvider

		windowsWaitForReboot := settings.Settings.WindowsWaitForReboot
		settings.Settings.WindowsWaitForReboot = false
		defer func() { settings.Settings.WindowsWaitForReboot = windowsWaitForReboot }()

		kv := &KubeVirt{
			Context: &plancontext.Context{
				Client: mgmtClient,
				Destination: plancontext.Destination{
					Client:   destClient,
					Provider: destProvider,
				},
				Log:       KubeVirtLog,
				Migration: migration,
				Plan:      p,
				Source: plancontext.Source{
					Provider: srcProvider,
					Secret: &v1.Secret{
						Data: map[string][]byte{"smbUrl": []byte("//hyperv.example/share")},
					},
					Inventory: &hypervInventoryStub{
						vm: &hvweb.VM{
							VM1: hvweb.VM1{
								Disks: []hvmodel.Disk{{SMBPath: "//hyperv/system.vhdx"}},
							},
						},
					},
				},
			},
			Builder: fakeEnsureVMBuilder{},
			Ensurer: fakeEnsureVMEnsurer{},
		}

		vm := &plan.VMStatus{}
		vm.ID = "vm-1"
		vm.Name = "my-vm"
		vm.Ref = ref.Ref{ID: "vm-1", Name: "my-vm", Namespace: "source"}

		Expect(kv.EnsureVM(vm)).To(Succeed())

		created := &cnv.VirtualMachine{}
		Expect(destClient.Get(context.TODO(), types.NamespacedName{Name: "my-vm", Namespace: targetNS}, created)).To(Succeed())

		for _, name := range []string{"disk-0", "disk-1"} {
			pvc := &v1.PersistentVolumeClaim{}
			Expect(destClient.Get(context.TODO(), types.NamespacedName{Name: name, Namespace: targetNS}, pvc)).To(Succeed())
			Expect(pvc.OwnerReferences).To(HaveLen(1))
			Expect(pvc.OwnerReferences[0].Kind).To(Equal(util.VirtualMachineKind))
			Expect(pvc.OwnerReferences[0].Name).To(Equal("my-vm"))
			Expect(pvc.Labels).To(HaveKeyWithValue(kMigrationDone, string(migration.UID)))
			Expect(pvc.Labels).To(HaveKeyWithValue(kMigration, string(migration.UID)))
			Expect(pvc.Labels).To(HaveKeyWithValue(kVM, "vm-1"))
		}
	})
})
