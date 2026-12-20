package vsphere

import (
	"context"
	"encoding/base64"

	v1beta1 "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	appliancectrl "github.com/kubev2v/forklift/pkg/controller/copyappliance"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	model "github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/vmware/govmomi/vim25/types"
	v1 "k8s.io/api/apps/v1"
	core "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	storagev1 "k8s.io/api/storage/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	cnv "kubevirt.io/api/core/v1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

var builderLog = logging.WithName("vsphere-builder-test")

var _ = Describe("shouldIncludeNetwork", func() {
	manual := string(types.NetIpConfigInfoIpAddressOriginManual)
	linklayer := string(types.NetIpConfigInfoIpAddressOriginLinklayer)
	dhcp := string(types.NetIpConfigInfoIpAddressOriginDhcp)

	DescribeTable("filters correctly",
		func(ip, origin string, isWindows, expected bool) {
			gn := vsphere.GuestNetwork{IP: ip, Origin: origin, MAC: "00:11:22:33:44:55"}
			Expect(shouldIncludeNetwork(gn, isWindows)).To(Equal(expected))
		},
		// Linux: include everything except link-local
		Entry("Linux manual IPv4", "10.0.0.1", manual, false, true),
		Entry("Linux manual IPv6", "2620:52::1", manual, false, true),
		Entry("Linux DHCP IPv4", "10.0.0.2", dhcp, false, true),
		Entry("Linux SLAAC IPv6", "2620:52::19", linklayer, false, true),
		Entry("Linux link-local IPv4", "169.254.1.1", manual, false, false),
		Entry("Linux link-local IPv6", "fe80::1", manual, false, false),
		// Windows: only manual, never SLAAC
		Entry("Windows manual IPv4", "192.168.1.1", manual, true, true),
		Entry("Windows manual IPv6", "2620:52::baad", manual, true, true),
		Entry("Windows SLAAC IPv6", "2620:52::19", linklayer, true, false),
		Entry("Windows DHCP IPv4", "10.0.0.5", dhcp, true, false),
		Entry("Windows link-local IPv6", "fe80::1", linklayer, true, false),
	)
})

const ManualOrigin = string(types.NetIpConfigInfoIpAddressOriginManual)

var _ = Describe("vSphere builder", func() {
	Context("getSourceDetails", func() {
		It("rejects a standalone compute resource with no vCenter path", func() {
			b := createBuilder()
			vm := defaultVM()
			vm.Host = "host-10"
			b.Source.Inventory = &mockInventory{
				host:    &model.Host{Resource: model.Resource{ID: vm.Host, Path: "/Datacenter/host/esx/esx", Parent: vsphere.Ref{Kind: "Cluster", ID: "domain-s8"}}},
				cluster: model.Cluster{Resource: model.Resource{ID: "domain-s8", Variant: vsphere.ComputeResource}},
			}
			_, _, err := b.getSourceDetails(&vm, b.Source.Secret)
			Expect(err).To(MatchError(ContainSubstring(`empty vCenter inventory path for host "host-10" (parent "domain-s8")`)))
		})

		It("allows a direct ESXi connection without an inventory path", func() {
			b := createBuilder()
			vm := defaultVM()
			b.Source.Inventory = &mockInventory{host: &model.Host{}}
			b.Source.Provider.Spec.Settings = map[string]string{v1beta1.SDK: v1beta1.ESXI}
			uri, _, err := b.getSourceDetails(&vm, b.Source.Secret)
			Expect(err).NotTo(HaveOccurred())
			Expect(uri.Scheme).To(Equal("esx"))
			Expect(uri.Path).To(BeEmpty())
		})
	})

	Context("PopulatorVolumes", func() {
		It("should created new secret with the provider secret and the storage secret data", func() {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "storage-test-secret", Namespace: "test"},
					Data: map[string][]byte{
						"storagekey": []byte("storageval"),
					},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "migration-test-secret", Namespace: "test"},
					Data: map[string][]byte{
						"providerkey": []byte("providerval"),
					},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-private", Namespace: "test"},
					Data: map[string][]byte{
						"private-key": []byte("fake-private-key"),
					},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-public", Namespace: "test"},
					Data: map[string][]byte{
						"public-key": []byte("fake-public-key"),
					},
				},
				&core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{Name: "test-pvc", Namespace: "test"},
				},
			)

			// Execute
			pvc := &core.PersistentVolumeClaim{
				ObjectMeta: meta.ObjectMeta{Name: "test-pvc", Namespace: "test"},
			}
			err := builder.mergeSecrets("migration-test-secret", "test", "storage-test-secret", "test", "merged-test-secret", pvc, "", false)
			underTest := core.Secret{}
			errGet := builder.Destination.Get(context.Background(), client.ObjectKey{
				Name:      "merged-test-secret",
				Namespace: "test"}, &underTest)

			// Assert
			Expect(err).NotTo(HaveOccurred())
			Expect(errGet).NotTo(HaveOccurred())
			Expect(underTest.Data).To(HaveLen(4))
			Expect(underTest.Data).To(HaveKeyWithValue("storagekey", []byte("storageval")))
			Expect(underTest.Data).To(HaveKeyWithValue("providerkey", []byte("providerval")))
			Expect(underTest.Data).To(HaveKeyWithValue("GOVMOMI_HOSTNAME", []byte("vcenter.test.example.com")))
			// The worker takes its rescan lock where it runs, so it never
			// needs a grant in the namespace Forklift is installed in.
			Expect(underTest.Data).To(HaveKeyWithValue("HOST_LEASE_NAMESPACE", []byte("test")))
			// The vib clone method does not use the provider's SSH key, so the
			// key is not delivered to the target namespace.
			Expect(underTest.Data).NotTo(HaveKey("SSH_PRIVATE_KEY"))
			Expect(underTest.Data).NotTo(HaveKey("SSH_PUBLIC_KEY"))
			Expect(underTest.OwnerReferences).To(HaveLen(1))
			Expect(underTest.OwnerReferences[0].Name).To(Equal("test-pvc"))
		})

		DescribeTable("should only deliver the provider SSH key to the clone method that uses it",
			func(cloneMethod string, nfsCopy bool, expectKeys bool) {
				builder := createBuilder(
					&core.Secret{
						ObjectMeta: meta.ObjectMeta{Name: "storage-test-secret", Namespace: "test"},
					},
					&core.Secret{
						ObjectMeta: meta.ObjectMeta{Name: "migration-test-secret", Namespace: "test"},
					},
					&core.Secret{
						ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-private", Namespace: "test"},
						Data:       map[string][]byte{"private-key": []byte("fake-private-key")},
					},
					&core.Secret{
						ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-public", Namespace: "test"},
						Data:       map[string][]byte{"public-key": []byte("fake-public-key")},
					},
				)
				builder.Source.Provider.Spec.Settings = map[string]string{v1beta1.ESXiCloneMethod: cloneMethod}

				pvc := &core.PersistentVolumeClaim{
					ObjectMeta: meta.ObjectMeta{Name: "test-pvc", Namespace: "test"},
				}
				err := builder.mergeSecrets("migration-test-secret", "test", "storage-test-secret", "test", "merged-test-secret", pvc, "", nfsCopy)
				Expect(err).NotTo(HaveOccurred())

				underTest := core.Secret{}
				Expect(builder.Destination.Get(context.Background(), client.ObjectKey{
					Name:      "merged-test-secret",
					Namespace: "test"}, &underTest)).To(Succeed())

				if expectKeys {
					Expect(underTest.Data).To(HaveKeyWithValue("SSH_PRIVATE_KEY", []byte(base64.StdEncoding.EncodeToString([]byte("fake-private-key")))))
					Expect(underTest.Data).To(HaveKey("SSH_PUBLIC_KEY"))
					return
				}
				Expect(underTest.Data).NotTo(HaveKey("SSH_PRIVATE_KEY"))
				Expect(underTest.Data).NotTo(HaveKey("SSH_PUBLIC_KEY"))
			},
			Entry("ssh clone method", v1beta1.ESXiCloneMethodSSH, false, true),
			Entry("vib clone method", v1beta1.ESXiCloneMethodVIB, false, false),
			Entry("nfs copy ignores the clone method", v1beta1.ESXiCloneMethodSSH, true, false),
		)

		It("should refuse PopulatorVolumes when the storage map version differs from the migration stamp", func() {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data:       map[string][]byte{"foo": []byte("bar")},
				},
			)
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-1"}},
				vm: model.VM{VM1: model.VM1{
					VM0:   model.VM0{ID: "test-vm-id", Name: "test"},
					Disks: []vsphere.Disk{{Datastore: vsphere.Ref{ID: "ds-1"}, File: "[ds] a.vmdk", Bus: vsphere.SCSI, Capacity: 1 << 30, Key: 2000}},
				}},
			}
			storageMap := &v1beta1.StorageMap{
				ObjectMeta: meta.ObjectMeta{Name: "shared", Namespace: "test", ResourceVersion: "9"},
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map: []v1beta1.StoragePair{{
						Source:      ref.Ref{ID: "ds-1"},
						Destination: v1beta1.DestinationStorage{StorageClass: "test-sc"},
						OffloadPlugin: &v1beta1.OffloadPlugin{
							VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
								StorageVendorProduct: "test-vendor",
								SecretRef:            "test-secret",
							},
						},
					}},
				},
			}
			builder.Map.Storage = storageMap
			builder.Migration.Annotations = map[string]string{
				v1beta1.AnnAuthorizedStorageMapVersion: "test/shared:8",
			}
			_, err := builder.PopulatorVolumes(ref.Ref{ID: "test-vm-id"}, nil, "test-secret")
			Expect(err).To(MatchError(ContainSubstring("changed since this migration was authorized")))
		})

		It("should refuse PopulatorVolumes when the storage map providers disagree with the plan", func() {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data:       map[string][]byte{"foo": []byte("bar")},
				},
			)
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-1"}},
				vm: model.VM{VM1: model.VM1{
					VM0:   model.VM0{ID: "test-vm-id", Name: "test"},
					Disks: []vsphere.Disk{{Datastore: vsphere.Ref{ID: "ds-1"}, File: "[ds] a.vmdk", Bus: vsphere.SCSI, Capacity: 1 << 30, Key: 2000}},
				}},
			}
			builder.Map.Storage = &v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: provider.Pair{
						Source:      core.ObjectReference{Name: "other-vsphere", Namespace: "other"},
						Destination: core.ObjectReference{Name: "test-openshift", Namespace: "test"},
					},
					Map: []v1beta1.StoragePair{{
						Source:      ref.Ref{ID: "ds-1"},
						Destination: v1beta1.DestinationStorage{StorageClass: "test-sc"},
						OffloadPlugin: &v1beta1.OffloadPlugin{
							VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
								StorageVendorProduct: "test-vendor",
								SecretRef:            "test-secret",
							},
						},
					}},
				},
			}
			_, err := builder.PopulatorVolumes(ref.Ref{ID: "test-vm-id"}, nil, "test-secret")
			Expect(err).To(MatchError(ContainSubstring("different provider pair")))
		})

		It("should add lease verbs to an existing populator role on upgrade", func() {
			builder := createBuilder(
				&rbacv1.Role{
					ObjectMeta: meta.ObjectMeta{Name: "populator-pvc-reader", Namespace: "test"},
					Rules: []rbacv1.PolicyRule{{
						APIGroups: []string{""},
						Resources: []string{"persistentvolumeclaims"},
						Verbs:     []string{"get", "list", "watch"},
					}},
				},
			)
			Expect(builder.ensurePopulatorServiceAccount("test")).To(Succeed())

			role := &rbacv1.Role{}
			Expect(builder.Destination.Get(context.Background(), client.ObjectKey{
				Name: "populator-pvc-reader", Namespace: "test"}, role)).To(Succeed())
			Expect(role.Rules).To(ContainElement(rbacv1.PolicyRule{
				APIGroups: []string{"coordination.k8s.io"},
				Resources: []string{"leases"},
				Verbs:     []string{"get", "list", "watch", "create", "update", "patch"},
			}))
		})

		It("should strip leftover SSH keys when updating a disk secret for vib", func() {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "storage-test-secret", Namespace: "test"},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "migration-test-secret", Namespace: "test"},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "merged-test-secret", Namespace: "test"},
					Data: map[string][]byte{
						"SSH_PRIVATE_KEY": []byte("stale-private"),
						"SSH_PUBLIC_KEY":  []byte("stale-public"),
						"providerkey":     []byte("old"),
					},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-private", Namespace: "test"},
					Data:       map[string][]byte{"private-key": []byte("fake-private-key")},
				},
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-public", Namespace: "test"},
					Data:       map[string][]byte{"public-key": []byte("fake-public-key")},
				},
			)
			builder.Source.Provider.Spec.Settings = map[string]string{v1beta1.ESXiCloneMethod: v1beta1.ESXiCloneMethodVIB}

			pvc := &core.PersistentVolumeClaim{
				ObjectMeta: meta.ObjectMeta{Name: "test-pvc", Namespace: "test"},
			}
			Expect(builder.mergeSecrets("migration-test-secret", "test", "storage-test-secret", "test", "merged-test-secret", pvc, "", false)).To(Succeed())

			underTest := core.Secret{}
			Expect(builder.Destination.Get(context.Background(), client.ObjectKey{
				Name: "merged-test-secret", Namespace: "test"}, &underTest)).To(Succeed())
			Expect(underTest.Data).NotTo(HaveKey("SSH_PRIVATE_KEY"))
			Expect(underTest.Data).NotTo(HaveKey("SSH_PUBLIC_KEY"))
		})

		It("should set default access mode to ReadWriteMany for block volumes", func() {
			// Setup
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data: map[string][]byte{
						"foo": []byte("bar"),
					},
				},
			)
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{
						ID:   "test-vm-id",
						Name: "test",
					},
					Disks: []vsphere.Disk{
						{
							Datastore: vsphere.Ref{ID: "ds-1"},
							File:      "[datastore1] vm-123/vm-123.vmdk",
							Bus:       vsphere.SCSI,
							Capacity:  1024 * 1024 * 1024, // 1 GiB
							Key:       2000,
						},
					},
				},
			}

			dsMap := []v1beta1.StoragePair{
				{
					Source: ref.Ref{ID: "ds-1"},
					Destination: v1beta1.DestinationStorage{
						StorageClass: "test-sc",
					},
					OffloadPlugin: &v1beta1.OffloadPlugin{
						VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
							StorageVendorProduct: "test-vendor",
							SecretRef:            "test-secret",
						},
					},
				},
			}
			storageMap := v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map:      dsMap,
				},
			}
			annotations := map[string]string{"test-annotation": "true"}
			secretName := "test-secret"

			// Mock inventory
			inventory := &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-1"}},
				vm: vm,
			}
			builder.Source.Inventory = inventory
			builder.Map.Storage = &storageMap

			// Execute
			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, annotations, secretName)

			// Assert
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			pvc := pvcs[0]
			Expect(pvc.Spec.AccessModes).To(ContainElement(core.ReadWriteMany))
			Expect(pvc.Spec.VolumeMode).To(Equal(ptr.To(core.PersistentVolumeBlock)))
		})
		It("should set default PVC template name", func() {
			// Setup
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data: map[string][]byte{
						"foo": []byte("bar"),
					},
				},
			)
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{
						ID:   "test-vm-id",
						Name: "customer-frontend-server",
					},
					Disks: []vsphere.Disk{
						{
							Datastore: vsphere.Ref{ID: "ds-1"},
							File:      "[datastore1] vm-123/vm-123.vmdk",
							Bus:       vsphere.SCSI,
							Capacity:  1024 * 1024 * 1024, // 1 GiB
							Key:       2000,
						},
					},
				},
			}

			dsMap := []v1beta1.StoragePair{
				{
					Source: ref.Ref{ID: "ds-1"},
					Destination: v1beta1.DestinationStorage{
						StorageClass: "test-sc",
					},
					OffloadPlugin: &v1beta1.OffloadPlugin{
						VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
							StorageVendorProduct: "test-vendor",
							SecretRef:            "test-secret",
						},
					},
				},
			}
			storageMap := v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map:      dsMap,
				},
			}
			annotations := map[string]string{"test-annotation": "true"}
			secretName := "test-secret"

			// Mock inventory
			inventory := &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-1"}},
				vm: vm,
			}
			builder.Source.Inventory = inventory
			builder.Map.Storage = &storageMap

			// Execute
			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, annotations, secretName)

			// Assert
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			pvc := pvcs[0]
			// Default template: trunc(15,"unit-test-plan-single-vm") = "unit-test-plan-"
			// + "-" + trunc(15,"customer-frontend-server") = "customer-fronte" + "-disk-"
			Expect(pvc.Name).Should(HavePrefix("unit-test-plan--customer-fronte-disk-"))
			Expect(pvc.Spec.DataSourceRef.Kind).To(Equal(v1beta1.VSphereXcopyVolumePopulatorKind))
			Expect(pvc.Spec.DataSourceRef.APIGroup).To(Equal(&v1beta1.SchemeGroupVersion.Group))
			Expect(pvc.Spec.DataSourceRef.Name).To(Equal(pvc.Name))
		})
		DescribeTable("uses a Filesystem volume without ESXi credentials for the NFS offload plugin", func(method string) {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data:       map[string][]byte{"foo": []byte("bar")},
				},
			)
			builder.Plan.Spec.OffloadPopulatorPriorityClassName = "xcopy-migration"
			builder.Source.Provider.Spec.Settings = map[string]string{v1beta1.ESXiCloneMethod: method}
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{
						ID:   "test-vm-id",
						Name: "nfs-source-vm",
					},
					Disks: []vsphere.Disk{
						{
							Datastore: vsphere.Ref{ID: "ds-nfs"},
							File:      "[nfs-ds] vm-123/vm-123.vmdk",
							Bus:       vsphere.SCSI,
							Capacity:  1024 * 1024 * 1024, // 1 GiB
							Key:       2000,
						},
					},
				},
			}

			storageMap := v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map: []v1beta1.StoragePair{
						{
							Source:      ref.Ref{ID: "ds-nfs"},
							Destination: v1beta1.DestinationStorage{StorageClass: "fa-file-sc"},
							OffloadPlugin: &v1beta1.OffloadPlugin{
								VSphereNfsCopyPluginConfig: &v1beta1.VSphereNfsCopyPluginConfig{
									StorageVendorProduct: "pureFlashArray",
									SecretRef:            "test-secret",
								},
							},
						},
					},
				},
			}

			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-nfs"}, Type: "NFS41"},
				vm: vm,
			}
			builder.Map.Storage = &storageMap

			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, map[string]string{}, "test-secret")

			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			pvc := pvcs[0]
			Expect(pvc.Spec.DataSourceRef.Kind).To(Equal(v1beta1.VSphereXcopyVolumePopulatorKind))
			Expect(pvc.Spec.DataSourceRef.APIGroup).To(Equal(&v1beta1.SchemeGroupVersion.Group))
			// The array copies into an NFS export, which is a Filesystem volume.
			Expect(pvc.Spec.VolumeMode).To(Equal(ptr.To(core.PersistentVolumeFilesystem)))
			populator := &v1beta1.VSphereXcopyVolumePopulator{}
			err = builder.Destination.Get(context.TODO(), client.ObjectKey{Name: pvc.Name, Namespace: pvc.Namespace}, populator)
			Expect(err).NotTo(HaveOccurred())
			Expect(populator.Spec.PriorityClassName).To(BeEmpty())
			Expect(populator.Spec.MigrationHost).To(BeEmpty())
			diskSecret := &core.Secret{}
			Expect(builder.Destination.Get(context.TODO(), client.ObjectKey{Name: populator.Spec.SecretName, Namespace: populator.Namespace}, diskSecret)).To(Succeed())
			Expect(diskSecret.Data).NotTo(HaveKey("ESXI_CLONE_METHOD"))
			Expect(diskSecret.Data).NotTo(HaveKey("ESXI_HOST_ADDRESS"))
		},
			Entry("with the vib setting", v1beta1.ESXiCloneMethodVIB),
			Entry("with the ssh setting", v1beta1.ESXiCloneMethodSSH),
			Entry("with the api setting", v1beta1.ESXiCloneMethodAPI),
		)
		It("should sanitize invalid VM names via ChangeVmName fallback in setPVCNameFromTemplate", func() {
			builder := createBuilder()
			builder.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
			vm := &model.VM{
				VM1: model.VM1{
					VM0: model.VM0{
						ID:   "test-vm-id",
						Name: "My VM With Spaces",
					},
				},
			}
			disk := vsphere.Disk{
				File: "[datastore1] vm-123/vm-123.vmdk",
				Key:  2000,
			}
			objectMeta := &meta.ObjectMeta{}

			err := builder.setPVCNameFromTemplate(objectMeta, vm, 0, disk)
			Expect(err).NotTo(HaveOccurred())
			// ChangeVmName("My VM With Spaces") -> "my-vm-with-spaces"; trunc 15 -> "my-vm-with-spac"
			Expect(objectMeta.Name).To(Equal("unit-test-plan--my-vm-with-spac-disk-0"))
			Expect(objectMeta.GenerateName).To(BeEmpty())
		})
		It("should replace dots in migration status target name for PVC templates", func() {
			builder := createBuilder()
			builder.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
			builder.Plan.Status.Migration.VMs = []*plan.VMStatus{{
				VM:      plan.VM{Ref: ref.Ref{ID: "test-vm-id"}},
				NewName: "mtv.redhat.com",
			}}
			vm := &model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "test-vm-id", Name: "source-vm"},
				},
			}
			objectMeta := &meta.ObjectMeta{}

			err := builder.setPVCNameFromTemplate(objectMeta, vm, 0, vsphere.Disk{})

			Expect(err).NotTo(HaveOccurred())
			Expect(objectMeta.Name).To(Equal("unit-test-plan--mtv-redhat-com-disk-0"))
		})

		It("should honor explicit AccessMode StorageMap and ignore VolumeMode from StorageMap", func() {
			builder := createBuilder(&core.Secret{ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"}})
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-2", Name: "vm"},
					Disks: []vsphere.Disk{
						{
							Datastore: vsphere.Ref{ID: "ds-2"},
							File:      "[datastore2] vm-2/vm-2.vmdk",
							Bus:       vsphere.SCSI, Capacity: 1 << 20, Key: 2000,
						},
					},
				},
			}
			builder.Source.Inventory = &mockInventory{ds: model.Datastore{Resource: model.Resource{ID: "ds-2"}}, vm: vm}
			builder.Map.Storage = &v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map: []v1beta1.StoragePair{{
						Source: ref.Ref{ID: "ds-2"},
						Destination: v1beta1.DestinationStorage{
							StorageClass: "test-sc",
							AccessMode:   core.ReadWriteOnce,
							VolumeMode:   core.PersistentVolumeFilesystem,
						},
						OffloadPlugin: &v1beta1.OffloadPlugin{
							VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
								StorageVendorProduct: "test-vendor",
								SecretRef:            "test-secret",
							},
						},
					}},
				},
			}
			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, nil, "test-secret")
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			Expect(pvcs[0].Spec.AccessModes).To(ConsistOf(core.ReadWriteOnce))
			Expect(pvcs[0].Spec.VolumeMode).To(Equal(ptr.To(core.PersistentVolumeBlock)))
		})

		DescribeTable("selects the host and credentials without dedicatedMigrationHosts", func(method string) {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data:       map[string][]byte{"user": []byte("root"), "password": []byte("host-password")},
				},
			)
			builder.Plan.Spec.OffloadPopulatorPriorityClassName = "xcopy-migration"
			builder.Source.Provider.Spec.Settings = map[string]string{v1beta1.ESXiCloneMethod: method}
			builder.hosts = map[string]*v1beta1.Host{"vm-host": readyHost(&v1beta1.Host{ObjectMeta: meta.ObjectMeta{Name: "esxi-host", Namespace: "test"}, Spec: v1beta1.HostSpec{IpAddress: "10.0.0.10", Secret: core.ObjectReference{Name: "test-secret", Namespace: "test"}}})}
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{
						ID:   "test-vm-id",
						Name: "test",
					},
					Host: "vm-host",
					Disks: []vsphere.Disk{
						{
							Datastore: vsphere.Ref{ID: "ds-1"},
							File:      "[datastore1] vm-123/vm-123.vmdk",
							Bus:       vsphere.SCSI,
							Capacity:  1024 * 1024 * 1024,
							Key:       2000,
						},
					},
				},
			}

			dsMap := []v1beta1.StoragePair{
				{
					Source: ref.Ref{ID: "ds-1"},
					Destination: v1beta1.DestinationStorage{
						StorageClass: "test-sc",
					},
					OffloadPlugin: &v1beta1.OffloadPlugin{
						VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
							StorageVendorProduct: "test-vendor",
							SecretRef:            "test-secret",
						},
					},
				},
			}
			storageMap := v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map:      dsMap,
				},
			}
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-1"}},
				vm: vm,
			}
			builder.Map.Storage = &storageMap

			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, map[string]string{"test-annotation": "true"}, "test-secret")
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))

			populator := &v1beta1.VSphereXcopyVolumePopulator{}
			err = builder.Destination.Get(context.TODO(), client.ObjectKey{Name: pvcs[0].Name, Namespace: pvcs[0].Namespace}, populator)
			Expect(err).NotTo(HaveOccurred())
			Expect(populator.Spec.PriorityClassName).To(Equal("xcopy-migration"))
			diskSecret := &core.Secret{}
			Expect(builder.Destination.Get(context.TODO(), client.ObjectKey{Name: populator.Spec.SecretName, Namespace: populator.Namespace}, diskSecret)).To(Succeed())
			if method == v1beta1.ESXiCloneMethodAPI {
				Expect(populator.Spec.MigrationHost).To(Equal("vm-host"))
				Expect(diskSecret.Data).To(HaveKeyWithValue("ESXI_HOST_ADDRESS", []byte("10.0.0.10")))
				Expect(diskSecret.Data).To(HaveKeyWithValue("ESXI_HOST_PASSWORD", []byte("host-password")))
			} else {
				Expect(populator.Spec.MigrationHost).To(BeEmpty())
				Expect(diskSecret.Data).NotTo(HaveKey("ESXI_HOST_ADDRESS"))
			}
		},
			Entry("vib follows the VM", v1beta1.ESXiCloneMethodVIB),
			Entry("ssh follows the VM", v1beta1.ESXiCloneMethodSSH),
			Entry("api pins the VM host", v1beta1.ESXiCloneMethodAPI),
		)

		It("should set migrationHost when dedicatedMigrationHosts is set in storage mapping", func() {
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
				},
			)
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{
						ID:   "test-vm-id",
						Name: "test",
					},
					Disks: []vsphere.Disk{
						{
							Datastore: vsphere.Ref{ID: "ds-1"},
							File:      "[datastore1] vm-123/vm-123.vmdk",
							Bus:       vsphere.SCSI,
							Capacity:  1024 * 1024 * 1024,
							Key:       2000,
						},
					},
				},
			}

			dsMap := []v1beta1.StoragePair{
				{
					Source: ref.Ref{ID: "ds-1"},
					Destination: v1beta1.DestinationStorage{
						StorageClass: "test-sc",
					},
					OffloadPlugin: &v1beta1.OffloadPlugin{
						VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
							StorageVendorProduct:    "test-vendor",
							SecretRef:               "test-secret",
							DedicatedMigrationHosts: []string{"host1", "host2"},
						},
					},
				},
			}
			storageMap := v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map:      dsMap,
				},
			}
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: "ds-1"}},
				vm: vm,
			}
			builder.Map.Storage = &storageMap

			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, map[string]string{"test-annotation": "true"}, "test-secret")
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))

			populator := &v1beta1.VSphereXcopyVolumePopulator{}
			err = builder.Destination.Get(context.TODO(), client.ObjectKey{Name: pvcs[0].Name, Namespace: pvcs[0].Namespace}, populator)
			Expect(err).NotTo(HaveOccurred())
			Expect(populator.Spec.MigrationHost).To(BeElementOf("host1", "host2"))
		})
	})

	Context("formatHostAddress", func() {
		DescribeTable("should format addresses correctly", func(address string, expected string) {
			result := formatHostAddress(address)
			Expect(result).To(Equal(expected))
		},
			Entry("IPv4 address (no brackets)",
				"192.168.1.100",
				"192.168.1.100",
			),
			Entry("IPv6 address (add brackets)",
				"2001:db8::1",
				"[2001:db8::1]",
			),
			Entry("Invalid/Hostname (no change)",
				"not-an-ip",
				"not-an-ip",
			),
		)
	})

	Context("SourceVMLabelsAndAnnotations", func() {
		It("should convert all tags to labels when no tagMapping is provided", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "owner", Description: "platform-team"},
					{Name: "environment", Description: "production"},
					{Name: "cost-center", Description: "cc-123"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			labels, annotations, sanitizationReport, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(3))
			Expect(labels["vsphere.forklift.konveyor.io/owner"]).To(Equal("platform-team"))
			Expect(labels["vsphere.forklift.konveyor.io/environment"]).To(Equal("production"))
			Expect(labels["vsphere.forklift.konveyor.io/cost-center"]).To(Equal("cc-123"))
			Expect(annotations).To(BeEmpty())
			Expect(sanitizationReport).To(BeEmpty())
		})

		It("should convert only specified tags to labels when tagMapping is provided", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "owner", Description: "platform-team"},
					{Name: "environment", Description: "production"},
					{Name: "cost-center", Description: "cc-123"},
					{Name: "internal-tag", Description: "should-be-ignored"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			tagMapping := &v1beta1.TagMapping{
				LabelTags: []string{"owner", "cost-center"},
			}
			labels, annotations, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, tagMapping)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(2))
			Expect(labels["vsphere.forklift.konveyor.io/owner"]).To(Equal("platform-team"))
			Expect(labels["vsphere.forklift.konveyor.io/cost-center"]).To(Equal("cc-123"))
			Expect(labels).NotTo(HaveKey("vsphere.forklift.konveyor.io/environment"))
			Expect(labels).NotTo(HaveKey("vsphere.forklift.konveyor.io/internal-tag"))
			Expect(annotations).To(BeEmpty())
		})

		It("should match tag names case-insensitively", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "Owner", Description: "platform-team"},
					{Name: "ENVIRONMENT", Description: "production"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			tagMapping := &v1beta1.TagMapping{
				LabelTags: []string{"owner", "environment"},
			}
			labels, _, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, tagMapping)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(2))
			Expect(labels["vsphere.forklift.konveyor.io/Owner"]).To(Equal("platform-team"))
			Expect(labels["vsphere.forklift.konveyor.io/ENVIRONMENT"]).To(Equal("production"))
		})

		It("should convert custom attributes to annotations", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				CustomValues: []vsphere.CustomFieldValue{
					{Key: 100, Value: "my-application"},
					{Key: 101, Value: "v1.2.3"},
				},
			}
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				customDefs: []model.CustomFieldDef{
					{Key: 100, Name: "app-name"},
					{Key: 101, Name: "app-version"},
				},
			}

			labels, annotations, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(BeEmpty())
			Expect(annotations).To(HaveLen(2))
			Expect(annotations["vsphere.forklift.konveyor.io/app-name"]).To(Equal("my-application"))
			Expect(annotations["vsphere.forklift.konveyor.io/app-version"]).To(Equal("v1.2.3"))
		})

		It("should sanitize invalid tag names and descriptions and report them", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "invalid tag name", Description: "invalid description value"},
					{Name: "valid-tag", Description: "valid-value"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			labels, _, sanitizationReport, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(2))
			Expect(labels["vsphere.forklift.konveyor.io/invalid_tag_name"]).To(Equal("invalid_description_value"))
			Expect(labels["vsphere.forklift.konveyor.io/valid-tag"]).To(Equal("valid-value"))
			Expect(sanitizationReport).To(HaveLen(2))
			Expect(sanitizationReport["tag.name.invalid tag name"]).To(Equal("invalid_tag_name"))
			Expect(sanitizationReport["tag.value.invalid tag name"]).To(Equal("invalid_description_value"))
		})

		It("should skip tags with empty names after sanitization", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "", Description: "no-name"},
					{Name: "valid-tag", Description: "valid-value"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			labels, _, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(1))
			Expect(labels["vsphere.forklift.konveyor.io/valid-tag"]).To(Equal("valid-value"))
		})

		It("should convert both tags and custom attributes together", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "owner", Description: "platform-team"},
				},
				CustomValues: []vsphere.CustomFieldValue{
					{Key: 100, Value: "my-application"},
				},
			}
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				customDefs: []model.CustomFieldDef{
					{Key: 100, Name: "app-name"},
				},
			}

			labels, annotations, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(1))
			Expect(labels["vsphere.forklift.konveyor.io/owner"]).To(Equal("platform-team"))
			Expect(annotations).To(HaveLen(1))
			Expect(annotations["vsphere.forklift.konveyor.io/app-name"]).To(Equal("my-application"))
		})

		It("should convert no tags to labels when tagMapping.Disabled is true", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "owner", Description: "platform-team"},
					{Name: "environment", Description: "production"},
				},
				CustomValues: []vsphere.CustomFieldValue{
					{Key: 100, Value: "my-application"},
				},
			}
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				customDefs: []model.CustomFieldDef{
					{Key: 100, Name: "app-name"},
				},
			}

			tagMapping := &v1beta1.TagMapping{
				Disabled: true,
			}
			labels, annotations, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, tagMapping)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(BeEmpty())
			Expect(annotations).To(HaveLen(1))
			Expect(annotations["vsphere.forklift.konveyor.io/app-name"]).To(Equal("my-application"))
		})

		It("should ignore LabelTags when tagMapping.Disabled is true", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "owner", Description: "platform-team"},
					{Name: "environment", Description: "production"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			tagMapping := &v1beta1.TagMapping{
				Disabled:  true,
				LabelTags: []string{"owner"},
			}
			labels, _, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, tagMapping)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(BeEmpty())
		})

		It("should convert all tags when tagMapping has empty LabelTags", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				Tags: []vsphere.Tag{
					{Name: "owner", Description: "platform-team"},
					{Name: "environment", Description: "production"},
				},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			tagMapping := &v1beta1.TagMapping{
				LabelTags: []string{},
			}
			labels, _, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, tagMapping)

			Expect(err).NotTo(HaveOccurred())
			Expect(labels).To(HaveLen(2))
			Expect(labels["vsphere.forklift.konveyor.io/owner"]).To(Equal("platform-team"))
			Expect(labels["vsphere.forklift.konveyor.io/environment"]).To(Equal("production"))
		})

		It("should report sanitized custom attribute names", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				CustomValues: []vsphere.CustomFieldValue{
					{Key: 100, Value: "some-value"},
				},
			}
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				customDefs: []model.CustomFieldDef{
					{Key: 100, Name: "invalid attr name"},
				},
			}

			_, annotations, sanitizationReport, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(annotations).To(HaveLen(1))
			Expect(annotations["vsphere.forklift.konveyor.io/invalid_attr_name"]).To(Equal("some-value"))
			Expect(sanitizationReport).To(HaveLen(1))
			Expect(sanitizationReport["customAttribute.name.invalid attr name"]).To(Equal("invalid_attr_name"))
		})

		It("should skip custom attributes whose name sanitizes to empty", func() {
			builder := createBuilder()
			vm := model.VM{
				VM1: model.VM1{
					VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				},
				CustomValues: []vsphere.CustomFieldValue{
					{Key: 100, Value: "should-be-skipped"},
					{Key: 101, Value: "kept"},
				},
			}
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				customDefs: []model.CustomFieldDef{
					{Key: 100, Name: "!@#$"},
					{Key: 101, Name: "valid-attr"},
				},
			}

			_, annotations, _, err := builder.SourceVMLabelsAndAnnotations(ref.Ref{ID: "vm-1"}, nil)

			Expect(err).NotTo(HaveOccurred())
			Expect(annotations).To(HaveLen(1))
			Expect(annotations["vsphere.forklift.konveyor.io/valid-attr"]).To(Equal("kept"))
			Expect(annotations).NotTo(HaveKey("vsphere.forklift.konveyor.io/"))
		})
	})

	builder := createBuilder()
	DescribeTable("should", func(vm *model.VM, outputMap string) {
		Expect(builder.mapMacStaticIps(vm, nil)).Should(Equal(outputMap))
	},
		Entry("no static ips", &model.VM{GuestID: "windows9Guest"}, ""),
		Entry("single static ip", &model.VM{
			GuestID: "windows9Guest",
			GuestNetworks: []vsphere.GuestNetwork{
				{
					MAC:          "00:50:56:83:25:47",
					IP:           "172.29.3.193",
					Origin:       ManualOrigin,
					PrefixLength: 16,
					DNS:          []string{"8.8.8.8"},
				}},
			GuestIpStacks: []vsphere.GuestIpStack{
				{
					Gateway: "172.29.3.1",
					Network: "0.0.0.0",
				}},
		}, "00:50:56:83:25:47:ip:172.29.3.193,172.29.3.1,16,8.8.8.8"),
		Entry("multiple static ips", &model.VM{
			GuestID: "windows9Guest",
			GuestNetworks: []vsphere.GuestNetwork{
				{
					MAC:          "00:50:56:83:25:47",
					IP:           "172.29.3.193",
					Origin:       ManualOrigin,
					PrefixLength: 16,
					DNS:          []string{"8.8.8.8"},
				},
				{
					MAC:          "00:50:56:83:25:47",
					IP:           "2001:db8::97",
					Origin:       ManualOrigin,
					PrefixLength: 64,
					DNS:          []string{"2001:db8:1::1", "2001:db8:1::2", "2001:db8:1::3"},
				},
			},
			GuestIpStacks: []vsphere.GuestIpStack{
				{
					Gateway: "172.29.3.1",
					Network: "0.0.0.0",
				},
				{
					Gateway: "2001:db8::1",
					Network: "::",
				},
			},
		}, "00:50:56:83:25:47:ip:172.29.3.193,172.29.3.1,16,8.8.8.8_00:50:56:83:25:47:ip:2001:db8::97,2001:db8::1,64,2001:db8:1::1,2001:db8:1::2,2001:db8:1::3"),
		Entry("non-static ip", &model.VM{GuestID: "windows9Guest", GuestNetworks: []vsphere.GuestNetwork{{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: string(types.NetIpConfigInfoIpAddressOriginDhcp)}}}, ""),
		Entry("non windows vm", &model.VM{GuestID: "other", GuestNetworks: []vsphere.GuestNetwork{{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin}}}, "00:50:56:83:25:47:ip:172.29.3.193,,0"),
		Entry("no OS vm", &model.VM{GuestNetworks: []vsphere.GuestNetwork{{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin}}}, "00:50:56:83:25:47:ip:172.29.3.193,,0"),
		Entry("multiple nics static ips", &model.VM{
			GuestID: "windows9Guest",
			GuestNetworks: []vsphere.GuestNetwork{
				{
					Device:       "0",
					MAC:          "00:50:56:83:25:47",
					IP:           "172.29.3.193",
					Origin:       ManualOrigin,
					PrefixLength: 16,
					DNS:          []string{"8.8.8.8"},
				},
				{
					Device:       "0",
					MAC:          "00:50:56:83:25:47",
					IP:           "2620:52:9:162e::97",
					Origin:       ManualOrigin,
					PrefixLength: 64,
					DNS:          []string{"2620:52:9:162e::1", "2620:52:9:162e::2", "2620:52:9:162e::3"},
				},
				{
					Device:       "1",
					MAC:          "00:50:56:83:25:48",
					IP:           "172.29.3.192",
					Origin:       ManualOrigin,
					PrefixLength: 24,
					DNS:          []string{"4.4.4.4"},
				},
				{
					Device:       "1",
					MAC:          "00:50:56:83:25:48",
					IP:           "2620:52:9:162e::90",
					Origin:       ManualOrigin,
					PrefixLength: 32,
					DNS:          []string{"2620:52:9:162e::4", "2620:52:9:162e::5", "2620:52:9:162e::6"},
				},
			},
			GuestIpStacks: []vsphere.GuestIpStack{
				{
					Device:  "0",
					Gateway: "172.29.3.2",
					Network: "0.0.0.0",
				},
				{
					Device:  "0",
					Gateway: "2620:52:9:162e::98",
					Network: "::",
				},
				{
					Device:  "1",
					Gateway: "172.29.3.1",
					Network: "0.0.0.0",
				},
				{
					Device:  "1",
					Gateway: "2620:52:9:162e::95",
					Network: "::",
				},
			},
		}, "00:50:56:83:25:47:ip:172.29.3.193,172.29.3.2,16,8.8.8.8_00:50:56:83:25:48:ip:172.29.3.192,172.29.3.1,24,4.4.4.4_00:50:56:83:25:47:ip:2620:52:9:162e::97,2620:52:9:162e::98,64,2620:52:9:162e::1,2620:52:9:162e::2,2620:52:9:162e::3_00:50:56:83:25:48:ip:2620:52:9:162e::90,2620:52:9:162e::95,32,2620:52:9:162e::4,2620:52:9:162e::5,2620:52:9:162e::6"),
	)

	Context("mapMacStaticIps with networkIPMode filtering", func() {
		It("should skip NICs with mode 'none'", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "preserve",
				"00:50:56:83:25:48": "none",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(result).NotTo(ContainSubstring("00:50:56:83:25:48"))
		})

		It("should skip NICs with mode 'dhcp'", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(BeEmpty())
		})

		It("should include NICs not in modeByMAC (backward compat)", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			// NIC not in the map at all — should proceed
			modeByMAC := map[string]string{}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:50:56:83:25:47"))
		})

		It("should include all NICs when modeByMAC is nil", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			result, err := b.mapMacStaticIps(vm, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(result).To(ContainSubstring("00:50:56:83:25:48"))
		})

		It("should preserve only marked NICs in a mixed-mode map", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:49", IP: "172.29.3.195", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "preserve",
				"00:50:56:83:25:48": "dhcp",
				"00:50:56:83:25:49": "none",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(result).NotTo(ContainSubstring("00:50:56:83:25:48"))
			Expect(result).NotTo(ContainSubstring("00:50:56:83:25:49"))
		})

		// Linux-specific DHCP tests: DHCP mode should be INCLUDED for Linux (for udev rules)
		It("should include NICs with mode 'dhcp' on Linux guests", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "rhel8Guest", // Linux guest
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// DHCP on Linux should include the MAC:IP mapping (for udev rules)
			Expect(result).To(ContainSubstring("00:50:56:83:25:47"))
		})

		It("should skip mode 'dhcp' only on Windows guests", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest", // Windows guest
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// DHCP on Windows should be skipped (Windows handles DHCP natively)
			Expect(result).To(BeEmpty())
		})

		It("should handle mixed modes correctly for Linux", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "rhel7Guest", // Linux guest
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:49", IP: "172.29.3.195", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "preserve",
				"00:50:56:83:25:48": "dhcp",
				"00:50:56:83:25:49": "none",
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// On Linux: preserve YES, dhcp YES (for udev rules), none NO
			Expect(result).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(result).To(ContainSubstring("00:50:56:83:25:48"))
			Expect(result).NotTo(ContainSubstring("00:50:56:83:25:49"))
		})

		It("should include both preserve and DHCP NICs in mixed modes", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "rhel7Guest", // Linux guest
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",     // DHCP
				"00:50:56:83:25:48": "preserve", // PRESERVE
			}
			result, err := b.mapMacStaticIps(vm, modeByMAC)
			Expect(err).NotTo(HaveOccurred())
			// Mixed modes: include both preserve and DHCP (Linux) for udev naming
			Expect(result).To(ContainSubstring("00:50:56:83:25:47")) // DHCP included for udev naming
			Expect(result).To(ContainSubstring("172.29.3.193"))      // DHCP IP included for udev naming
			Expect(result).To(ContainSubstring("00:50:56:83:25:48")) // PRESERVE included
			Expect(result).To(ContainSubstring("172.29.3.194"))      // PRESERVE IP included
		})
	})

	// Tests covering PodEnvironment env-var logic for DHCP/preserve/mixed modes.
	// Exercises ResolveNICModes → HasPreserveMode/HasDHCPMode → mapMacStaticIps → env construction.
	Context("PodEnvironment env vars for networkIPMode", func() {
		// Helper: mirrors PodEnvironment env-var construction for a given mode map.
		buildEnvVars := func(b *Builder, vm *model.VM, modeByMAC map[string]string) []core.EnvVar {
			var env []core.EnvVar
			shouldPreserve := planbase.HasPreserveMode(modeByMAC) ||
				(b.Plan.Spec.PreserveStaticIPs && len(modeByMAC) == 0)
			if shouldPreserve || planbase.HasDHCPMode(modeByMAC) {
				macsToIps, err := b.mapMacStaticIps(vm, modeByMAC)
				Expect(err).NotTo(HaveOccurred())
				if macsToIps != "" {
					if shouldPreserve {
						env = append(env, core.EnvVar{Name: "V2V_preserveStaticIPs", Value: "true"})
					}
					env = append(env, core.EnvVar{Name: "V2V_staticIPs", Value: macsToIps})
				}
			}
			return env
		}

		findEnv := func(env []core.EnvVar, name string) (string, bool) {
			for _, e := range env {
				if e.Name == name {
					return e.Value, true
				}
			}
			return "", false
		}

		It("DHCP-only Linux: V2V_staticIPs present, V2V_preserveStaticIPs absent", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "rhel8Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",
			}
			env := buildEnvVars(b, vm, modeByMAC)
			val, found := findEnv(env, "V2V_staticIPs")
			Expect(found).To(BeTrue(), "V2V_staticIPs should be present for Linux DHCP")
			Expect(val).To(ContainSubstring("00:50:56:83:25:47"))
			_, found = findEnv(env, "V2V_preserveStaticIPs")
			Expect(found).To(BeFalse(), "V2V_preserveStaticIPs should be absent for DHCP-only")
		})

		It("DHCP-only Windows: no V2V_staticIPs, no V2V_preserveStaticIPs", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "windows9Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",
			}
			env := buildEnvVars(b, vm, modeByMAC)
			_, found := findEnv(env, "V2V_staticIPs")
			Expect(found).To(BeFalse(), "V2V_staticIPs should be absent for Windows DHCP")
			_, found = findEnv(env, "V2V_preserveStaticIPs")
			Expect(found).To(BeFalse(), "V2V_preserveStaticIPs should be absent for Windows DHCP")
		})

		It("Mixed preserve+DHCP Linux: V2V_staticIPs has both, V2V_preserveStaticIPs present", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "rhel7Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
					{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
				},
				GuestIpStacks: []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "dhcp",
				"00:50:56:83:25:48": "preserve",
			}
			env := buildEnvVars(b, vm, modeByMAC)
			val, found := findEnv(env, "V2V_staticIPs")
			Expect(found).To(BeTrue(), "V2V_staticIPs should be present in mixed mode")
			Expect(val).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(val).To(ContainSubstring("00:50:56:83:25:48"))
			_, found = findEnv(env, "V2V_preserveStaticIPs")
			Expect(found).To(BeTrue(), "V2V_preserveStaticIPs should be present when preserve exists")
		})

		It("no preserve, no DHCP (none-only): no env vars set", func() {
			b := createBuilder()
			vm := &model.VM{
				GuestID: "rhel8Guest",
				GuestNetworks: []vsphere.GuestNetwork{
					{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				},
			}
			modeByMAC := map[string]string{
				"00:50:56:83:25:47": "none",
			}
			env := buildEnvVars(b, vm, modeByMAC)
			Expect(env).To(BeEmpty(), "no env vars when all modes are none")
		})
	})

	Context("PodEnvironment with a name-based NetworkMap", func() {
		staticIPsEnv := func(env []core.EnvVar) (string, bool) {
			for _, e := range env {
				if e.Name == "V2V_staticIPs" {
					return e.Value, true
				}
			}
			return "", false
		}
		hasPreserveFlagEnv := func(env []core.EnvVar) bool {
			for _, e := range env {
				if e.Name == "V2V_preserveStaticIPs" && e.Value == "true" {
					return true
				}
			}
			return false
		}
		excludeDiskBusAddressesEnv := func(env []core.EnvVar) (string, bool) {
			for _, e := range env {
				if e.Name == "V2V_excludeDiskBusAddresses" {
					return e.Value, true
				}
			}
			return "", false
		}

		It("should populate V2V_staticIPs when the plan requests preservation (Defect A)", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "windows9Guest"
			vm.NICs = []vsphere.NIC{
				{MAC: "00:50:56:83:25:47", Network: vsphere.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []vsphere.GuestNetwork{
				{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
			}
			vm.GuestIpStacks = []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(hasPreserveFlagEnv(env)).To(BeTrue())
		})

		It("should honor a per-network 'preserve' override when the plan-level flag is false", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "windows9Guest"
			vm.NICs = []vsphere.NIC{
				{MAC: "00:50:56:83:25:47", Network: vsphere.Ref{ID: "net-A"}},
				{MAC: "00:50:56:83:25:48", Network: vsphere.Ref{ID: "net-B"}},
			}
			vm.GuestNetworks = []vsphere.GuestNetwork{
				{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
			}
			vm.GuestIpStacks = []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = false
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
					"network-b": {Resource: model.Resource{ID: "net-B"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModePreserve},
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-b"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(staticIPs).NotTo(ContainSubstring("00:50:56:83:25:48"))
			Expect(hasPreserveFlagEnv(env)).To(BeTrue())
		})

		It("should honor a per-network 'none' override on a name-based NetworkMap (Defect B)", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "windows9Guest"
			vm.NICs = []vsphere.NIC{
				{MAC: "00:50:56:83:25:47", Network: vsphere.Ref{ID: "net-A"}},
				{MAC: "00:50:56:83:25:48", Network: vsphere.Ref{ID: "net-B"}},
			}
			vm.GuestNetworks = []vsphere.GuestNetwork{
				{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
				{MAC: "00:50:56:83:25:48", IP: "172.29.3.194", Origin: ManualOrigin, PrefixLength: 16},
			}
			vm.GuestIpStacks = []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
					"network-b": {Resource: model.Resource{ID: "net-B"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}},
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-b"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeNone},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(staticIPs).NotTo(ContainSubstring("00:50:56:83:25:48"))
		})

		It("Linux DHCP override must not set V2V_preserveStaticIPs when the plan-level flag is true", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "rhel8Guest"
			vm.NICs = []vsphere.NIC{
				{MAC: "00:50:56:83:25:47", Network: vsphere.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []vsphere.GuestNetwork{
				{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
			}
			vm.GuestIpStacks = []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeDHCP},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue(), "Linux DHCP still needs V2V_staticIPs for udev naming")
			Expect(staticIPs).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(hasPreserveFlagEnv(env)).To(BeFalse(), "networkIPMode=dhcp must override plan-level PreserveStaticIPs")
		})

		It("ID-based Linux DHCP override must not set V2V_preserveStaticIPs when the plan-level flag is true", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "rhel8Guest"
			vm.NICs = []vsphere.NIC{
				{MAC: "00:50:56:83:25:47", Network: vsphere.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []vsphere.GuestNetwork{
				{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
			}
			vm.GuestIpStacks = []vsphere.GuestIpStack{{Gateway: "172.29.3.1", Network: "0.0.0.0"}}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				networks: map[string]model.Network{
					"net-A": {Resource: model.Resource{ID: "net-A"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{ID: "net-A"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeDHCP},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			staticIPs, found := staticIPsEnv(env)
			Expect(found).To(BeTrue())
			Expect(staticIPs).To(ContainSubstring("00:50:56:83:25:47"))
			Expect(hasPreserveFlagEnv(env)).To(BeFalse(), "networkIPMode=dhcp must override plan-level PreserveStaticIPs")
		})

		It("Windows DHCP override with plan-level preserve must not emit V2V_staticIPs", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "windows9Guest"
			vm.NICs = []vsphere.NIC{
				{MAC: "00:50:56:83:25:47", Network: vsphere.Ref{ID: "net-A"}},
			}
			vm.GuestNetworks = []vsphere.GuestNetwork{
				{MAC: "00:50:56:83:25:47", IP: "172.29.3.193", Origin: ManualOrigin, PrefixLength: 16},
			}

			builder := createBuilder()
			builder.Plan.Spec.PreserveStaticIPs = true
			builder.Source.Inventory = &mockInventory{
				vm: vm,
				networksByName: map[string]model.Network{
					"network-a": {Resource: model.Resource{ID: "net-A"}},
				},
			}
			builder.Map.Network = &v1beta1.NetworkMap{
				Spec: v1beta1.NetworkMapSpec{Map: []v1beta1.NetworkPair{
					{Source: v1beta1.NetworkSourceRef{Ref: ref.Ref{Name: "network-a"}}, Destination: v1beta1.DestinationNetwork{Type: Pod}, NetworkIPMode: v1beta1.NetworkIPModeDHCP},
				}},
			}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			_, found := staticIPsEnv(env)
			Expect(found).To(BeFalse())
			Expect(hasPreserveFlagEnv(env)).To(BeFalse())
		})

		It("should forward excludeDisks bus addresses as V2V_excludeDiskBusAddresses", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "rhel8Guest"
			vm.Disks = []vsphere.Disk{
				{File: "[ds] vm/disk0.vmdk", BusAddress: "scsi0:0"},
				{File: "[ds] vm/disk1.vmdk", BusAddress: "scsi0:1"},
				{File: "[ds] vm/disk2.vmdk", BusAddress: "scsi0:2"},
			}

			builder := createBuilder()
			builder.Plan.Spec.VMs = []plan.VM{
				{Ref: ref.Ref{ID: "vm-1", Name: "test-vm"}, ExcludeDisks: []string{"scsi0:1"}},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			val, found := excludeDiskBusAddressesEnv(env)
			Expect(found).To(BeTrue())
			Expect(val).To(Equal("scsi0:1"))
		})

		It("should not emit V2V_excludeDiskBusAddresses when excludeDisks is unset", func() {
			vm := model.VM{
				VM1: model.VM1{VM0: model.VM0{ID: "vm-1", Name: "test-vm"}},
			}
			vm.GuestID = "rhel8Guest"
			vm.Disks = []vsphere.Disk{
				{File: "[ds] vm/disk0.vmdk", BusAddress: "scsi0:0"},
			}

			builder := createBuilder()
			builder.Plan.Spec.VMs = []plan.VM{
				{Ref: ref.Ref{ID: "vm-1", Name: "test-vm"}},
			}
			builder.Source.Inventory = &mockInventory{vm: vm}

			env, err := builder.PodEnvironment(ref.Ref{ID: "vm-1"}, &core.Secret{})
			Expect(err).NotTo(HaveOccurred())
			_, found := excludeDiskBusAddressesEnv(env)
			Expect(found).To(BeFalse())
		})
	})

	DescribeTable("should", func(disks []vsphere.Disk, output []vsphere.Disk) {
		vm := &model.VM1{}
		vm.Disks = disks
		Expect(vm.SortedDisksAsLibvirt()).Should(Equal(output))
	},
		Entry("sort all disks by buses",
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.IDE},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.IDE},
			},
		),
		Entry("sort IDE and SATA disks by buses",
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.IDE},
				{Key: 1, Bus: vsphere.SATA},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.IDE},
			},
		),
		Entry("sort multiple SATA disks by buses",
			[]vsphere.Disk{
				{Key: 3, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SATA},
			},
		),
		Entry("sort multiple SATA and multiple SCSI disks by buses",
			[]vsphere.Disk{
				{Key: 3, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.SCSI},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 3, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SATA},
			},
		),
		Entry("sort multiple all disks by buses",
			[]vsphere.Disk{
				{Key: 2, Bus: vsphere.IDE},
				{Key: 3, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 3, Bus: vsphere.IDE},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.IDE},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 3, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.IDE},
				{Key: 2, Bus: vsphere.IDE},
				{Key: 3, Bus: vsphere.IDE},
			},
		),
		Entry("sort NVMe disks with other buses",
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.NVME},
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.NVME},
				{Key: 1, Bus: vsphere.SATA},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.NVME},
				{Key: 2, Bus: vsphere.NVME},
			},
		),
		Entry("sort multiple NVMe disks by key",
			[]vsphere.Disk{
				{Key: 3, Bus: vsphere.NVME},
				{Key: 1, Bus: vsphere.NVME},
				{Key: 2, Bus: vsphere.NVME},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.NVME},
				{Key: 2, Bus: vsphere.NVME},
				{Key: 3, Bus: vsphere.NVME},
			},
		),
		Entry("sort all disk types including NVMe",
			[]vsphere.Disk{
				{Key: 2, Bus: vsphere.NVME},
				{Key: 2, Bus: vsphere.IDE},
				{Key: 3, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.NVME},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 3, Bus: vsphere.IDE},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.IDE},
			},
			[]vsphere.Disk{
				{Key: 1, Bus: vsphere.SCSI},
				{Key: 2, Bus: vsphere.SCSI},
				{Key: 3, Bus: vsphere.SCSI},
				{Key: 1, Bus: vsphere.SATA},
				{Key: 2, Bus: vsphere.SATA},
				{Key: 3, Bus: vsphere.SATA},
				{Key: 1, Bus: vsphere.IDE},
				{Key: 2, Bus: vsphere.IDE},
				{Key: 3, Bus: vsphere.IDE},
				{Key: 1, Bus: vsphere.NVME},
				{Key: 2, Bus: vsphere.NVME},
			},
		),
		Entry("sort SCSI disks by controller key then unit when device keys are not monotonic",
			[]vsphere.Disk{
				{Key: 2000, Bus: vsphere.SCSI, ControllerKey: 1001, UnitNumber: 0},
				{Key: 1800, Bus: vsphere.SCSI, ControllerKey: 1000, UnitNumber: 2},
				{Key: 1700, Bus: vsphere.SCSI, ControllerKey: 1000, UnitNumber: 0},
			},
			[]vsphere.Disk{
				{Key: 1700, Bus: vsphere.SCSI, ControllerKey: 1000, UnitNumber: 0},
				{Key: 1800, Bus: vsphere.SCSI, ControllerKey: 1000, UnitNumber: 2},
				{Key: 2000, Bus: vsphere.SCSI, ControllerKey: 1001, UnitNumber: 0},
			},
		),
	)

	DescribeTable("should set instance UUID if available", func(instanceUUID, biosUUID, expectedUUID string) {
		builder := createBuilder(
			&core.Secret{
				ObjectMeta: meta.ObjectMeta{Name: "storage-test-secret", Namespace: "test"},
				Data: map[string][]byte{
					"storagekey": []byte("storageval"),
				},
			},
			&core.Secret{
				ObjectMeta: meta.ObjectMeta{Name: "migration-test-secret", Namespace: "test"},
				Data: map[string][]byte{
					"providerkey": []byte("providerval"),
				},
			},
			&core.Secret{
				ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-private", Namespace: "test"},
				Data: map[string][]byte{
					"private-key": []byte("fake-private-key"),
				},
			},
			&core.Secret{
				ObjectMeta: meta.ObjectMeta{Name: "offload-ssh-keys-test-vsphere-provider-public", Namespace: "test"},
				Data: map[string][]byte{
					"public-key": []byte("fake-public-key"),
				},
			},
			&core.PersistentVolumeClaim{
				ObjectMeta: meta.ObjectMeta{Name: "test-pvc", Namespace: "test"},
			},
		)
		cdiCDI := &cdi.CDI{
			ObjectMeta: meta.ObjectMeta{
				Name: "test-cdi",
			},
		}
		cdiCDI.Status.ObservedVersion = "4.22.1"
		_ = cdi.AddToScheme(builder.Destination.Scheme())
		err := builder.Destination.Create(context.TODO(), cdiCDI)
		Expect(err).ToNot(HaveOccurred())
		vm := model.VM{
			InstanceUUID: instanceUUID,
			UUID:         biosUUID,
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-2", Name: "vm"},
				Disks: []vsphere.Disk{
					{
						Datastore: vsphere.Ref{ID: "ds-2"},
						File:      "[datastore2] vm-2/vm-2.vmdk",
						Bus:       vsphere.SCSI, Capacity: 1 << 20, Key: 2000,
					},
				},
			},
		}
		builder.Source.Inventory = &mockInventory{ds: model.Datastore{Resource: model.Resource{ID: "ds-2"}}, vm: vm}
		builder.Map.Storage = &v1beta1.StorageMap{
			Spec: v1beta1.StorageMapSpec{
				Provider: testOffloadProviders(),
				Map: []v1beta1.StoragePair{{
					Source: ref.Ref{ID: "ds-2"},
					Destination: v1beta1.DestinationStorage{
						StorageClass: "test-sc",
						AccessMode:   core.ReadWriteOnce,
						VolumeMode:   core.PersistentVolumeFilesystem,
					},
					OffloadPlugin: &v1beta1.OffloadPlugin{
						VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
							StorageVendorProduct: "test-vendor",
							SecretRef:            "migration-test-secret",
						},
					},
				}},
			},
		}
		builder.Plan.Spec.Type = v1beta1.MigrationWarm
		builder.Plan.Status.Migration.VMs = []*plan.VMStatus{
			{
				VM: plan.VM{
					Ref: ref.Ref{ID: vm.ID, Name: vm.Name},
				},
				Warm: &plan.Warm{},
			},
		}
		pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, map[string]string{}, "migration-test-secret")
		Expect(err).NotTo(HaveOccurred())
		Expect(pvcs).To(HaveLen(1))
		Expect(pvcs[0].Annotations[planbase.AnnUUID]).To(Equal(expectedUUID))
	},
		Entry("should set instance UUID correctly", "12345", "", "12345"),
		Entry("should set BIOS UUID if instance UUID is missing", "", "54321", "54321"),
	)
})

var _ = Describe("PopulatorOffloadInfo", func() {
	It("should return xcopyUsed when populator CR has the field set", func() {
		populatorCr := &v1beta1.VSphereXcopyVolumePopulator{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pop",
				Namespace: "test",
				Labels: map[string]string{
					"migration": "123",
					"vmdkKey":   "2000",
					"vmID":      "vm-1",
				},
			},
			Spec: v1beta1.VSphereXcopyVolumePopulatorSpec{
				VmId: "vm-1",
			},
			Status: v1beta1.VSphereXcopyVolumePopulatorStatus{
				Progress:  "100",
				XcopyUsed: "1",
			},
		}
		builder := createBuilder(populatorCr)
		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Labels: map[string]string{
					"vmdkKey": "2000",
					"vmID":    "vm-1",
				},
			},
		}

		info, err := builder.PopulatorOffloadInfo(pvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(info).To(HaveKeyWithValue("xcopyUsed", "1"))
	})

	It("should omit xcopyUsed when it is empty", func() {
		populatorCr := &v1beta1.VSphereXcopyVolumePopulator{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pop",
				Namespace: "test",
				Labels: map[string]string{
					"migration": "123",
					"vmdkKey":   "2000",
					"vmID":      "vm-1",
				},
			},
			Spec: v1beta1.VSphereXcopyVolumePopulatorSpec{
				VmId: "vm-1",
			},
			Status: v1beta1.VSphereXcopyVolumePopulatorStatus{
				Progress: "50",
			},
		}
		builder := createBuilder(populatorCr)
		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Labels: map[string]string{
					"vmdkKey": "2000",
					"vmID":    "vm-1",
				},
			},
		}

		info, err := builder.PopulatorOffloadInfo(pvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(info).NotTo(HaveKey("xcopyUsed"))
	})

	It("should return error when populator CR is not found", func() {
		builder := createBuilder()
		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Labels: map[string]string{
					"vmdkKey": "2000",
					"vmID":    "vm-1",
				},
			},
		}

		_, err := builder.PopulatorOffloadInfo(pvc)
		Expect(err).To(HaveOccurred())
	})

	It("should return all completion metric fields when set", func() {
		populatorCr := &v1beta1.VSphereXcopyVolumePopulator{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pop",
				Namespace: "test",
				Labels: map[string]string{
					"migration": "123",
					"vmdkKey":   "2000",
					"vmID":      "vm-1",
				},
			},
			Spec: v1beta1.VSphereXcopyVolumePopulatorSpec{
				VmId: "vm-1",
			},
			Status: v1beta1.VSphereXcopyVolumePopulatorStatus{
				Progress:            "100",
				XcopyUsed:           "1",
				CopyDurationSeconds: "42.5",
				Result:              "success",
				StorageVendor:       "ontap",
				CloneMethod:         "vib",
				StorageProtocol:     "iscsi",
				ProvisionedBytes:    "1.073741824e+10",
				AllocatedBytes:      "5.36870912e+09",
			},
		}
		builder := createBuilder(populatorCr)
		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Labels: map[string]string{
					"vmdkKey": "2000",
					"vmID":    "vm-1",
				},
			},
		}

		info, err := builder.PopulatorOffloadInfo(pvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(info).To(HaveKeyWithValue("xcopyUsed", "1"))
		Expect(info).To(HaveKeyWithValue("copyDurationSeconds", "42.5"))
		Expect(info).To(HaveKeyWithValue("result", "success"))
		Expect(info).To(HaveKeyWithValue("storageVendor", "ontap"))
		Expect(info).To(HaveKeyWithValue("cloneMethod", "vib"))
		Expect(info).To(HaveKeyWithValue("storageProtocol", "iscsi"))
		Expect(info).To(HaveKeyWithValue("provisionedBytes", "1.073741824e+10"))
		Expect(info).To(HaveKeyWithValue("allocatedBytes", "5.36870912e+09"))
	})

	It("should return xcopyUsed=0 when xcopy was not used", func() {
		populatorCr := &v1beta1.VSphereXcopyVolumePopulator{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pop",
				Namespace: "test",
				Labels: map[string]string{
					"migration": "123",
					"vmdkKey":   "2000",
					"vmID":      "vm-1",
				},
			},
			Spec: v1beta1.VSphereXcopyVolumePopulatorSpec{
				VmId: "vm-1",
			},
			Status: v1beta1.VSphereXcopyVolumePopulatorStatus{
				Progress:  "100",
				XcopyUsed: "0",
			},
		}
		builder := createBuilder(populatorCr)
		pvc := &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Labels: map[string]string{
					"vmdkKey": "2000",
					"vmID":    "vm-1",
				},
			},
		}

		info, err := builder.PopulatorOffloadInfo(pvc)
		Expect(err).NotTo(HaveOccurred())
		Expect(info).To(HaveKeyWithValue("xcopyUsed", "0"))
	})
})

var _ = Describe("mapDisks SCSI reservation", func() {
	var builder *Builder

	BeforeEach(func() {
		builder = createBuilder()
	})

	buildPVC := func(diskFile string) *core.PersistentVolumeClaim {
		return &core.PersistentVolumeClaim{
			ObjectMeta: meta.ObjectMeta{
				Name:      "test-pvc",
				Namespace: "test",
				Annotations: map[string]string{
					"forklift.konveyor.io/disk-source": diskFile,
				},
			},
		}
	}

	It("should set Reservation and ErrorPolicy on shared RDM LUN disk when scsiReservation is enabled", func() {
		builder.Plan.Spec.RDMAsLun = true
		builder.Plan.Spec.SCSIReservation = true
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      true,
						Shared:   true,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		Expect(spec.Template.Spec.Domain.Devices.Disks).To(HaveLen(1))
		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).NotTo(BeNil())
		Expect(disk.LUN.Bus).To(Equal(cnv.DiskBusSCSI))
		Expect(disk.LUN.Reservation).To(BeTrue())
		Expect(disk.Shareable).To(Equal(ptr.To(true)))
		Expect(disk.ErrorPolicy).To(Equal(ptr.To(cnv.DiskErrorPolicyReport)))
	})

	It("should NOT set Reservation when disk is RDM+LUN but not shared", func() {
		builder.Plan.Spec.RDMAsLun = true
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      true,
						Shared:   false,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).NotTo(BeNil())
		Expect(disk.LUN.Reservation).To(BeFalse())
		Expect(disk.Shareable).To(BeNil())
		Expect(disk.ErrorPolicy).To(BeNil())
	})

	It("should NOT set LUN or Reservation when disk is shared but not RDM", func() {
		builder.Plan.Spec.RDMAsLun = true
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      false,
						Shared:   true,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).To(BeNil())
		Expect(disk.Disk).NotTo(BeNil())
		Expect(disk.Shareable).To(Equal(ptr.To(true)))
		Expect(disk.ErrorPolicy).To(BeNil())
	})

	It("should NOT set Reservation when rdmAsLun is false", func() {
		builder.Plan.Spec.RDMAsLun = false
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      true,
						Shared:   true,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).To(BeNil())
		Expect(disk.Disk).NotTo(BeNil())
		Expect(disk.Shareable).To(Equal(ptr.To(true)))
		Expect(disk.ErrorPolicy).To(BeNil())
	})

	It("should NOT set Reservation on shared RDM LUN disk when scsiReservation flag is disabled (default)", func() {
		builder.Plan.Spec.RDMAsLun = true
		// SCSIReservation defaults to false — reservation must stay off
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      true,
						Shared:   true,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).NotTo(BeNil())
		Expect(disk.LUN.Reservation).To(BeFalse())
		Expect(disk.Shareable).To(Equal(ptr.To(true)))
	})

	It("should set Reservation when VM-level scsiReservation overrides a disabled plan-level flag", func() {
		builder.Plan.Spec.RDMAsLun = true
		builder.Plan.Spec.SCSIReservation = false
		scsiReservation := true
		builder.Plan.Spec.VMs = []plan.VM{
			{
				Ref:             ref.Ref{ID: "vm-1"},
				SCSIReservation: &scsiReservation,
			},
		}
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      true,
						Shared:   true,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).NotTo(BeNil())
		Expect(disk.LUN.Reservation).To(BeTrue())
		Expect(disk.Shareable).To(Equal(ptr.To(true)))
		Expect(disk.ErrorPolicy).To(Equal(ptr.To(cnv.DiskErrorPolicyReport)))
	})

	It("should NOT set Reservation when VM-level scsiReservation overrides an enabled plan-level flag", func() {
		builder.Plan.Spec.RDMAsLun = true
		builder.Plan.Spec.SCSIReservation = true
		scsiReservation := false
		builder.Plan.Spec.VMs = []plan.VM{
			{
				Ref:             ref.Ref{ID: "vm-1"},
				SCSIReservation: &scsiReservation,
			},
		}
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "vm-1", Name: "test-vm"},
				Disks: []vsphere.Disk{
					{
						Key:      2000,
						File:     "[ds1] vm/disk.vmdk",
						Capacity: 1 << 30,
						RDM:      true,
						Shared:   true,
						Bus:      vsphere.SCSI,
					},
				},
			},
		}
		pvcs := []*core.PersistentVolumeClaim{buildPVC("[ds1] vm/disk.vmdk")}
		spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

		err := builder.mapDisks(vm, ref.Ref{ID: "vm-1"}, pvcs, spec, false)
		Expect(err).NotTo(HaveOccurred())

		disk := spec.Template.Spec.Domain.Devices.Disks[0]
		Expect(disk.LUN).NotTo(BeNil())
		Expect(disk.LUN.Reservation).To(BeFalse())
		Expect(disk.Shareable).To(Equal(ptr.To(true)))
	})
})

var _ = DescribeTable("instance UUID check", func(cdiVersion string, expected bool) {
	builder := createBuilder()
	cdiCDI := &cdi.CDI{
		ObjectMeta: meta.ObjectMeta{
			Name: "test-cdi",
		},
	}
	cdiCDI.Status.ObservedVersion = cdiVersion
	_ = cdi.AddToScheme(builder.Destination.Scheme())
	err := builder.Destination.Create(context.TODO(), cdiCDI)
	Expect(err).ToNot(HaveOccurred())
	Expect(builder.canUseInstanceUUID()).To(Equal(expected))
},
	Entry("should use instance UUIDs on 4.22.1", "4.22.1", true),
	Entry("should use instance UUIDs on 4.22.2", "4.22.2", true),
	Entry("should use instance UUIDs on 4.22.3", "4.22.3", true),
	Entry("should use instance UUIDs on 4.21.9", "4.21.9", true),
	Entry("should use instance UUIDs on 4.21.200", "4.21.200", true),
	Entry("should use instance UUIDs on 4.20.16", "4.20.16", true),
	Entry("should use instance UUIDs on 4.20.17", "4.20.17", true),
	Entry("should use instance UUIDs on 4.23.0", "4.23.0", true),
	Entry("should use instance UUIDs on upstream 1.65.0", "1.65.0", true),
	Entry("should not use instance UUIDs on 4.22.0", "4.22.0", false),
	Entry("should not use instance UUIDs on 4.21.2", "4.21.2", false),
	Entry("should not use instance UUIDs on 4.20.0", "4.20.0", false),
	Entry("should not use instance UUIDs on 4.19.0", "4.19.0", false),
	Entry("should not use instance UUIDs on 4.18.5", "4.18.5", false),
)

var _ = Describe("excludeDisks", func() {
	It("should drop disks whose busAddress is listed", func() {
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "test-vm-id", Name: "test"},
				Disks: []vsphere.Disk{
					{File: "[ds] vm/disk0.vmdk", BusAddress: "scsi0:0"},
					{File: "[ds] vm/disk1.vmdk", BusAddress: "scsi0:1"},
					{File: "[ds] vm/disk2.vmdk", BusAddress: "scsi0:2"},
				},
			},
		}
		builder := createBuilder()
		builder.Plan.Spec.VMs = []plan.VM{{
			Ref:          ref.Ref{ID: "test-vm-id"},
			ExcludeDisks: []string{"scsi0:1"},
		}}
		builder.removeExcludedDisks(vm)
		Expect(vm.Disks).To(HaveLen(2))
		Expect(vm.Disks[0].BusAddress).To(Equal("scsi0:0"))
		Expect(vm.Disks[1].BusAddress).To(Equal("scsi0:2"))
	})

	It("should leave disks unchanged when excludeDisks is empty", func() {
		vm := &model.VM{
			VM1: model.VM1{
				VM0: model.VM0{ID: "test-vm-id", Name: "test"},
				Disks: []vsphere.Disk{
					{File: "[ds] vm/disk0.vmdk", BusAddress: "scsi0:0"},
					{File: "[ds] vm/disk1.vmdk", BusAddress: "scsi0:1"},
				},
			},
		}
		builder := createBuilder()
		builder.removeExcludedDisks(vm)
		Expect(vm.Disks).To(HaveLen(2))
	})

	Context("builder methods omit the excluded disk from generated resources", func() {
		const (
			keptDiskFile     = "[ds] vm/disk0.vmdk"
			excludedDiskFile = "[ds] vm/disk1.vmdk"
			excludedBus      = "scsi0:1"
			keptDatastore    = "ds-1"
			csiDatastore     = "ds-csi"
			storageClass     = "test-sc"
		)

		twoDiskVM := func() model.VM {
			return model.VM{
				ConnectionState: string(types.VirtualMachineConnectionStateConnected),
				CpuCount:        2,
				CoresPerSocket:  1,
				MemoryMB:        1024,
				UUID:            "vm-uuid",
				VM1: model.VM1{
					VM0: model.VM0{ID: "test-vm-id", Name: "test"},
					Disks: []vsphere.Disk{
						{
							File:       keptDiskFile,
							BusAddress: "scsi0:0",
							Datastore:  vsphere.Ref{ID: keptDatastore},
							Capacity:   1 << 30,
							Key:        2000,
							Bus:        vsphere.SCSI,
						},
						{
							File:       excludedDiskFile,
							BusAddress: excludedBus,
							Datastore:  vsphere.Ref{ID: keptDatastore},
							Capacity:   2 << 30,
							Key:        2001,
							Bus:        vsphere.SCSI,
						},
					},
				},
			}
		}

		storageMap := func(dsID string, plugin *v1beta1.OffloadPlugin) *v1beta1.StorageMap {
			return &v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map: []v1beta1.StoragePair{{
						Source: ref.Ref{ID: dsID},
						Destination: v1beta1.DestinationStorage{
							StorageClass: storageClass,
						},
						OffloadPlugin: plugin,
					}},
				},
			}
		}

		It("DataVolumes should omit the excluded disk", func() {
			vm := twoDiskVM()
			builder := createBuilder()
			builder.Plan.Spec.VMs[0].ExcludeDisks = []string{excludedBus}
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: keptDatastore}},
				vm: vm,
			}
			builder.Map.Storage = storageMap(keptDatastore, nil)

			dvs, err := builder.DataVolumes(
				ref.Ref{ID: vm.ID},
				&core.Secret{ObjectMeta: meta.ObjectMeta{Name: "test-secret"}},
				nil,
				&cdi.DataVolume{},
				nil,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(dvs).To(HaveLen(1))
			Expect(dvs[0].Annotations[planbase.AnnDiskSource]).To(Equal(keptDiskFile))
		})

		It("VirtualMachine should omit the excluded disk", func() {
			vm := twoDiskVM()
			builder := createBuilder()
			builder.Plan.Spec.VMs[0].ExcludeDisks = []string{excludedBus}
			builder.Source.Inventory = &mockInventory{vm: vm}
			builder.Map.Network = &v1beta1.NetworkMap{}
			pvcs := []*core.PersistentVolumeClaim{
				{
					ObjectMeta: meta.ObjectMeta{
						Name: "pvc-disk0",
						Annotations: map[string]string{
							planbase.AnnDiskSource: keptDiskFile,
						},
					},
				},
				{
					ObjectMeta: meta.ObjectMeta{
						Name: "pvc-disk1",
						Annotations: map[string]string{
							planbase.AnnDiskSource: excludedDiskFile,
						},
					},
				},
			}
			spec := &cnv.VirtualMachineSpec{Template: &cnv.VirtualMachineInstanceTemplateSpec{}}

			err := builder.VirtualMachine(ref.Ref{ID: vm.ID}, spec, pvcs, true, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(spec.Template.Spec.Domain.Devices.Disks).To(HaveLen(1))
			Expect(spec.Template.Spec.Volumes).To(HaveLen(1))
			Expect(spec.Template.Spec.Volumes[0].PersistentVolumeClaim.ClaimName).To(Equal("pvc-disk0"))
		})

		It("Tasks should omit the excluded disk", func() {
			vm := twoDiskVM()
			builder := createBuilder()
			builder.Plan.Spec.VMs[0].ExcludeDisks = []string{excludedBus}
			builder.Source.Inventory = &mockInventory{vm: vm}

			tasks, err := builder.Tasks(ref.Ref{ID: vm.ID})
			Expect(err).NotTo(HaveOccurred())
			Expect(tasks).To(HaveLen(1))
			Expect(tasks[0].Name).To(Equal(keptDiskFile))
		})

		It("PopulatorVolumes should omit the excluded disk", func() {
			vm := twoDiskVM()
			builder := createBuilder(
				&core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-secret", Namespace: "test"},
					Data:       map[string][]byte{"foo": []byte("bar")},
				},
			)
			builder.Plan.Spec.VMs[0].ExcludeDisks = []string{excludedBus}
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{Resource: model.Resource{ID: keptDatastore}},
				vm: vm,
			}
			builder.Map.Storage = storageMap(keptDatastore, &v1beta1.OffloadPlugin{
				VSphereXcopyPluginConfig: &v1beta1.VSphereXcopyPluginConfig{
					StorageVendorProduct: "test-vendor",
					SecretRef:            "test-secret",
				},
			})

			pvcs, err := builder.PopulatorVolumes(ref.Ref{ID: vm.ID}, map[string]string{"test-annotation": "true"}, "test-secret")
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			Expect(pvcs[0].Annotations[planbase.AnnDiskSource]).To(Equal(keptDiskFile))
		})

		It("CsiImportPVCs should omit the excluded disk", func() {
			// CsiImportPVCs only emits PVCs for disks whose datastore has CsiVolumeImport.
			// Mapping CSI onto the excluded disk alone keeps this hermetic: the kept disk
			// is skipped (no CSI plugin), and the excluded disk never reaches the vSphere
			// backing lookup. Without removeExcludedDisks the method would try to connect.
			vm := twoDiskVM()
			vm.Disks[1].Datastore = vsphere.Ref{ID: csiDatastore}
			builder := createBuilder()
			builder.Plan.Spec.VMs[0].ExcludeDisks = []string{excludedBus}
			builder.Source.Inventory = &mockInventory{
				datastores: map[string]model.Datastore{
					keptDatastore: {Resource: model.Resource{ID: keptDatastore}},
					csiDatastore:  {Resource: model.Resource{ID: csiDatastore}},
				},
				vm: vm,
			}
			builder.Map.Storage = &v1beta1.StorageMap{
				Spec: v1beta1.StorageMapSpec{
					Provider: testOffloadProviders(),
					Map: []v1beta1.StoragePair{
						{
							Source:      ref.Ref{ID: keptDatastore},
							Destination: v1beta1.DestinationStorage{StorageClass: storageClass},
						},
						{
							Source:      ref.Ref{ID: csiDatastore},
							Destination: v1beta1.DestinationStorage{StorageClass: storageClass},
							OffloadPlugin: &v1beta1.OffloadPlugin{
								CsiVolumeImport: &v1beta1.CsiVolumeImport{
									SecretRef:            "csi-secret",
									StorageVendorProduct: v1beta1.StorageVendorProductOntap,
								},
							},
						},
					},
				},
			}

			pvcs, err := builder.CsiImportPVCs(ref.Ref{ID: vm.ID}, map[string]string{})
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(BeEmpty())
		})

		It("NetAppShiftPVCs should omit the excluded disk", func() {
			vm := twoDiskVM()
			builder := createBuilder()
			builder.Plan.Spec.VMs[0].ExcludeDisks = []string{excludedBus}
			_ = storagev1.AddToScheme(builder.Destination.Scheme())
			_ = cdi.AddToScheme(builder.Destination.Scheme())
			Expect(builder.Destination.Create(context.TODO(), &storagev1.StorageClass{
				ObjectMeta: meta.ObjectMeta{
					Name: storageClass,
					Annotations: map[string]string{
						v1beta1.AnnotationNetAppShiftStorageClassType: v1beta1.ValueNetAppShiftStorageClassType,
					},
				},
			})).To(Succeed())
			Expect(builder.Destination.Create(context.TODO(), &cdi.CDIConfig{
				ObjectMeta: meta.ObjectMeta{Name: "config"},
				Status: cdi.CDIConfigStatus{
					FilesystemOverhead: &cdi.FilesystemOverhead{
						Global: cdi.Percent("0.055"),
					},
				},
			})).To(Succeed())
			builder.Source.Inventory = &mockInventory{
				ds: model.Datastore{
					Resource:      model.Resource{ID: keptDatastore},
					NasRemotePath: "/vol/share",
					NasRemoteHost: "nfs.example.com",
				},
				vm: vm,
			}
			builder.Map.Storage = storageMap(keptDatastore, nil)

			pvcs, err := builder.NetAppShiftPVCs(ref.Ref{ID: vm.ID}, map[string]string{"migration": "123"})
			Expect(err).NotTo(HaveOccurred())
			Expect(pvcs).To(HaveLen(1))
			Expect(pvcs[0].Annotations[planbase.AnnDiskSource]).To(Equal(keptDiskFile))
			Expect(pvcs[0].Annotations[planbase.AnnNetAppShift]).To(Equal("true"))
		})
	})
})

func ipv4ClusterNetwork() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "config.openshift.io/v1",
		"kind":       "Network",
		"metadata":   map[string]interface{}{"name": "cluster"},
		"status": map[string]interface{}{
			"clusterNetwork": []interface{}{
				map[string]interface{}{"cidr": "10.128.0.0/14"},
			},
		},
	}}
}

func addOpenShiftNetworkToScheme(scheme *runtime.Scheme) {
	gv := schema.GroupVersion{Group: "config.openshift.io", Version: "v1"}
	meta.AddToGroupVersion(scheme, gv)
	scheme.AddKnownTypeWithName(gv.WithKind("Network"), &unstructured.Unstructured{})
	scheme.AddKnownTypeWithName(gv.WithKind("NetworkList"), &unstructured.UnstructuredList{})
}

var _ = Describe("Copy appliance DataVolumes", func() {
	const (
		dsID         = "ds-1"
		diskFile     = "[datastore1] test-vm/disk-0.vmdk"
		storageClass = "test-sc"
		nbdURI       = "nbds://10.0.0.5:10809"
	)

	warmCopyApplianceBuilder := func(objs ...runtime.Object) *Builder {
		settings.Settings.Features.CopyAppliance = true
		settings.Settings.VddkImage = ""

		vm := model.VM{
			ConnectionState: string(types.VirtualMachineConnectionStateConnected),
			UUID:            "vm-uuid",
			VM1: model.VM1{
				VM0: model.VM0{ID: "test-vm-id", Name: "test"},
				Disks: []vsphere.Disk{{
					File:      diskFile,
					Datastore: vsphere.Ref{ID: dsID},
					Capacity:  1 << 30,
					Key:       2000,
					Bus:       vsphere.SCSI,
				}},
			},
		}
		builder := createBuilder(objs...)
		builder.Plan.Spec.Warm = true
		builder.Plan.Provider.Source.Spec.Type = (*v1beta1.ProviderType)(ptr.To(v1beta1.VSphere))
		builder.Source.Inventory = &mockInventory{
			ds: model.Datastore{Resource: model.Resource{ID: dsID}},
			vm: vm,
		}
		builder.Map.Storage = &v1beta1.StorageMap{
			Spec: v1beta1.StorageMapSpec{
				Map: []v1beta1.StoragePair{{
					Source:      ref.Ref{ID: dsID},
					Destination: v1beta1.DestinationStorage{StorageClass: storageClass},
				}},
			},
		}
		return builder
	}

	It("fails warm DataVolumes when the copy appliance is missing", func() {
		builder := warmCopyApplianceBuilder()
		_, err := builder.DataVolumes(
			ref.Ref{ID: "test-vm-id"},
			&core.Secret{ObjectMeta: meta.ObjectMeta{Name: "test-secret"}},
			nil,
			&cdi.DataVolume{},
			nil,
		)
		Expect(err).To(HaveOccurred())
	})

	It("annotates warm DataVolumes with NBD when the copy appliance is ready", func() {
		// Found by its labels. The provider is the one createBuilder makes,
		// whose UID is empty; the migration UID is its "123".
		labeler := appliancectrl.Labeler{}
		appliance := &v1beta1.CopyAppliance{
			ObjectMeta: meta.ObjectMeta{
				Name:      "copy-appliance-abcde",
				Namespace: "test",
				Labels:    labeler.ApplianceLabels(&v1beta1.Provider{}, "123", "test-vm-id"),
			},
			Spec: v1beta1.CopyApplianceSpec{
				AttachDisks: []v1beta1.AttachedDisk{{VMDKPath: diskFile}},
			},
			Status: v1beta1.CopyApplianceStatus{
				Addresses: []v1beta1.ApplianceAddress{{IP: "10.0.0.5"}},
				Exports: []v1beta1.ApplianceExport{{
					VMDKPath: diskFile,
					Port:     10809,
				}},
			},
		}
		builder := warmCopyApplianceBuilder(appliance)
		dvs, err := builder.DataVolumes(
			ref.Ref{ID: "test-vm-id"},
			&core.Secret{ObjectMeta: meta.ObjectMeta{Name: "test-secret"}},
			nil,
			&cdi.DataVolume{},
			nil,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(dvs).To(HaveLen(1))
		Expect(dvs[0].Annotations).To(HaveKeyWithValue(planbase.AnnVddkNbdConnection, nbdURI))
		Expect(dvs[0].Annotations).To(HaveKeyWithValue(planbase.AnnVddkNbdTlsSecret, "test-secret"))
	})
})

var _ = Describe("api clone method host credentials", func() {
	const hostID = "host-36"

	hostCR := func(ip, secretName string) *v1beta1.Host {
		return readyHost(&v1beta1.Host{
			ObjectMeta: meta.ObjectMeta{Name: "esxi-host-36", Namespace: "test"},
			Spec: v1beta1.HostSpec{
				IpAddress: ip,
				Secret:    core.ObjectReference{Name: secretName, Namespace: "test"},
			},
		})
	}

	It("resolves the address and credentials of the pinned host", func() {
		builder := createBuilder(&core.Secret{
			ObjectMeta: meta.ObjectMeta{Name: "esxi-creds", Namespace: "test"},
			Data: map[string][]byte{
				"user":     []byte("root"),
				"password": []byte("s3cret"),
			},
		})
		builder.hosts = map[string]*v1beta1.Host{hostID: hostCR("10.0.0.10", "esxi-creds")}

		address, user, password, err := builder.resolveHostCredentials(hostID)
		Expect(err).ToNot(HaveOccurred())
		Expect(address).To(Equal("10.0.0.10"))
		Expect(string(user)).To(Equal("root"))
		Expect(string(password)).To(Equal("s3cret"))
	})

	DescribeTable("injects the Host secret credentials and TLS configuration", func(insecure string, caKey string) {
		builder := createBuilder(&core.Secret{
			ObjectMeta: meta.ObjectMeta{Name: "esxi-creds", Namespace: "test"},
			Data: map[string][]byte{
				"user":               []byte("root"),
				"password":           []byte("s3cret"),
				"insecureSkipVerify": []byte(insecure),
				caKey:                []byte("host-ca"),
			},
		})
		builder.hosts = map[string]*v1beta1.Host{hostID: hostCR("10.0.0.10", "esxi-creds")}

		secret := &core.Secret{Data: map[string][]byte{}}
		Expect(builder.addHostCredentialsToSecret(secret, hostID)).To(Succeed())
		Expect(secret.Data).To(HaveKeyWithValue("ESXI_HOST_ADDRESS", []byte("10.0.0.10")))
		Expect(secret.Data).To(HaveKeyWithValue("ESXI_HOST_USERNAME", []byte("root")))
		Expect(secret.Data).To(HaveKeyWithValue("ESXI_HOST_PASSWORD", []byte("s3cret")))
		Expect(secret.Data).To(HaveKeyWithValue("ESXI_HOST_INSECURE_SKIP_VERIFY", []byte(insecure)))
		Expect(secret.Data).To(HaveKeyWithValue("ESXI_HOST_CA_CERT", []byte("host-ca")))
	},
		Entry("verified TLS with standard CA field", "false", "ca.crt"),
		Entry("verified TLS with legacy CA field", "false", "cacert"),
		Entry("explicit insecure TLS", "true", "ca.crt"),
	)

	DescribeTable("reports why the host is unusable",
		func(mutate func(b *Builder), id string, expected string) {
			builder := createBuilder(&core.Secret{
				ObjectMeta: meta.ObjectMeta{Name: "esxi-creds", Namespace: "test"},
				Data: map[string][]byte{
					"user":     []byte("root"),
					"password": []byte("s3cret"),
				},
			})
			builder.hosts = map[string]*v1beta1.Host{hostID: hostCR("10.0.0.10", "esxi-creds")}
			mutate(builder)

			_, _, _, err := builder.resolveHostCredentials(id)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(expected))
		},
		Entry("the host could not be determined",
			func(*Builder) {}, "", "could not be determined"),
		Entry("no Host CR exists for the host",
			func(*Builder) {}, "host-99", "no Ready Host CR"),
		Entry("the Host CR has no ipAddress",
			func(b *Builder) {
				b.hosts = map[string]*v1beta1.Host{hostID: hostCR("", "esxi-creds")}
			}, hostID, "empty spec.ipAddress"),
		Entry("the secret has no username",
			func(b *Builder) {
				secret := &core.Secret{}
				Expect(b.Get(context.TODO(), client.ObjectKey{Name: "esxi-creds", Namespace: "test"}, secret)).To(Succeed())
				delete(secret.Data, "user")
				Expect(b.Update(context.TODO(), secret)).To(Succeed())
			}, hostID, "missing 'user' or 'password'"),
		Entry("the secret has no password",
			func(b *Builder) {
				secret := &core.Secret{}
				Expect(b.Get(context.TODO(), client.ObjectKey{Name: "esxi-creds", Namespace: "test"}, secret)).To(Succeed())
				delete(secret.Data, "password")
				Expect(b.Update(context.TODO(), secret)).To(Succeed())
			}, hostID, "missing 'user' or 'password'"),
		Entry("the referenced secret does not exist",
			func(b *Builder) {
				b.hosts = map[string]*v1beta1.Host{hostID: hostCR("10.0.0.10", "missing")}
			}, hostID, "could not be read"),
	)

	It("defaults the clone method to vib when the provider does not set it", func() {
		builder := createBuilder()
		Expect(builder.esxiCloneMethod()).To(Equal(v1beta1.ESXiCloneMethodVIB))

		builder.Source.Provider.Spec.Settings = map[string]string{
			v1beta1.ESXiCloneMethod: v1beta1.ESXiCloneMethodAPI,
		}
		Expect(builder.esxiCloneMethod()).To(Equal(v1beta1.ESXiCloneMethodAPI))
	})
})

// testOffloadProviders matches createPlan / createBuilder provider names so
// offload PopulatorVolumes tests pass the provider-pair gate.
func testOffloadProviders() provider.Pair {
	return provider.Pair{
		Source:      core.ObjectReference{Name: "test-vsphere-provider", Namespace: "test"},
		Destination: core.ObjectReference{Name: "test-openshift", Namespace: "test"},
	}
}

func createBuilder(objs ...runtime.Object) *Builder {
	scheme := runtime.NewScheme()
	_ = v1.AddToScheme(scheme)
	_ = core.AddToScheme(scheme)
	_ = rbacv1.AddToScheme(scheme)
	_ = storagev1.AddToScheme(scheme)
	_ = v1beta1.SchemeBuilder.AddToScheme(scheme)
	addOpenShiftNetworkToScheme(scheme)
	objs = append([]runtime.Object{ipv4ClusterNetwork()}, objs...)

	// Add default copyApplianceTemplate SSH secret for NBD TLS (enabled by default)
	copyApplianceTemplateSecret := &core.Secret{
		ObjectMeta: meta.ObjectMeta{Name: "test-copy-appliance-template-ssh-key", Namespace: "test"},
		Data: map[string][]byte{
			"ca-cert.pem":     []byte("-----BEGIN CERTIFICATE-----\nMIIC...\n-----END CERTIFICATE-----\n"),
			"client-cert.pem": []byte("-----BEGIN CERTIFICATE-----\nMIIC...\n-----END CERTIFICATE-----\n"),
			"client-key.pem":  []byte("-----BEGIN PRIVATE KEY-----\nMIIE...\n-----END PRIVATE KEY-----\n"),
		},
	}
	objs = append(objs, copyApplianceTemplateSecret)

	client := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objs...).
		Build()
	return &Builder{
		Context: &plancontext.Context{
			Destination: plancontext.Destination{
				Client: client,
				Provider: &v1beta1.Provider{
					ObjectMeta: meta.ObjectMeta{Name: "test-openshift", Namespace: "test"},
					Spec: v1beta1.ProviderSpec{
						Type: (*v1beta1.ProviderType)(ptr.To(v1beta1.OpenShift)),
					},
				},
			},
			Source: plancontext.Source{
				Provider: &v1beta1.Provider{
					ObjectMeta: meta.ObjectMeta{Name: "test-vsphere-provider", Namespace: "test"},
					Spec: v1beta1.ProviderSpec{
						Type: (*v1beta1.ProviderType)(ptr.To("vsphere")),
						URL:  "https://vcenter.test.example.com/sdk",
					},
					Status: v1beta1.ProviderStatus{
						CopyApplianceSSHPrivateSecret: "test-copy-appliance-template-ssh-key",
					},
				},
				Inventory: nil,
				Secret: &core.Secret{
					ObjectMeta: meta.ObjectMeta{Name: "test-provider-secret", Namespace: "test"},
				},
			},
			Plan:      createPlan(),
			Migration: &v1beta1.Migration{ObjectMeta: meta.ObjectMeta{UID: k8stypes.UID("123")}},
			Log:       builderLog,
			Client:    client,
		},
	}
}

// readyHost marks the Host Ready and its generation as observed, mirroring
// a fully reconciled Host CR.
func readyHost(host *v1beta1.Host) *v1beta1.Host {
	host.Status.SetCondition(libcnd.Condition{Type: libcnd.Ready, Status: libcnd.True, Category: libcnd.Required})
	host.Status.ObservedGeneration = host.Generation
	return host
}
