package conversion

import (
	"context"
	"fmt"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	. "github.com/onsi/gomega"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func testEnsurer(t *testing.T, objs ...runtime.Object) *Ensurer {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme core: %v", err)
	}
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objs...).
		Build()
	return &Ensurer{
		Client:            cl,
		DestinationClient: cl,
		localDestination:  true,
		Log:               logging.WithName("test"),
	}
}

func pvcWithMode(name, ns string, mode core.PersistentVolumeMode) *core.PersistentVolumeClaim {
	return &core.PersistentVolumeClaim{
		ObjectMeta: meta.ObjectMeta{Name: name, Namespace: ns},
		Spec:       core.PersistentVolumeClaimSpec{VolumeMode: &mode},
	}
}

func pvcFilesystem(name, ns string) *core.PersistentVolumeClaim {
	return pvcWithMode(name, ns, core.PersistentVolumeFilesystem)
}

func pvcBlock(name, ns string) *core.PersistentVolumeClaim {
	return pvcWithMode(name, ns, core.PersistentVolumeBlock)
}

// conversionWithSnapshot builds a minimal DeepInspection Conversion whose
// controller-owned snapshot has the given MoRef. Pass moref="" to simulate a
// state where snapshot creation has not yet completed.
func conversionWithSnapshot(moref string) *api.Conversion {
	conv := &api.Conversion{
		ObjectMeta: meta.ObjectMeta{Name: "test-conv", Namespace: "default"},
		Spec: api.ConversionSpec{
			Type: api.DeepInspection,
			// No SNAPSHOT_MOREF in Settings → controller owns the snapshot.
			Connection: api.Connection{
				Secret: core.ObjectReference{
					Name:      "vsphere-secret",
					Namespace: "default",
				},
			},
		},
		Status: api.ConversionStatus{
			Snapshot: &api.SnapshotStatus{
				Owned: true,
				Moref: moref,
			},
		},
	}
	return conv
}

// TestRemoveOwnedSnapshot_Guards verifies that RemoveOwnedSnapshot returns
// (true, nil) immediately — without contacting vSphere — for all cases where
// there is nothing to clean up. This is the guard logic that protects the
// happy-path (SNAPSHOT_MOREF supplied by caller, non-DeepInspection types, or
// snapshot not yet created) from triggering an unnecessary removal.
func TestRemoveOwnedSnapshot_Guards(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name     string
		conv     *api.Conversion
		wantDone bool
		wantErr  bool
	}{
		{
			name: "non-DeepInspection type is a no-op",
			conv: &api.Conversion{
				Spec:   api.ConversionSpec{Type: api.Remote},
				Status: api.ConversionStatus{Snapshot: &api.SnapshotStatus{Moref: "snapshot-1", Owned: true}},
			},
			wantDone: true,
		},
		{
			// SNAPSHOT_MOREF in settings means the caller owns the snapshot;
			// Status.Snapshot.Owned is false as runPhasePending would set it.
			name: "snapshot not owned by controller (SNAPSHOT_MOREF was supplied)",
			conv: &api.Conversion{
				ObjectMeta: meta.ObjectMeta{Name: "test-conv", Namespace: "default"},
				Spec: api.ConversionSpec{
					Type:     api.DeepInspection,
					Settings: map[string]string{api.SpecSettingsSnapshotMorefKey: "snapshot-2"},
				},
				Status: api.ConversionStatus{
					Snapshot: &api.SnapshotStatus{Owned: false, Moref: "snapshot-2"},
				},
			},
			wantDone: true,
		},
		{
			name:     "snapshot status is nil",
			conv:     &api.Conversion{Spec: api.ConversionSpec{Type: api.DeepInspection}},
			wantDone: true,
		},
		{
			name: "snapshot moref is empty (creation not yet completed)",
			conv: conversionWithSnapshot(""),
			// moref="" → nothing to remove yet
			wantDone: true,
		},
		{
			name: "moref set but connection secret name is empty",
			conv: func() *api.Conversion {
				c := conversionWithSnapshot("snapshot-3")
				c.Spec.Connection.Secret.Name = ""
				return c
			}(),
			// must not attempt vSphere; returns error to surface misconfiguration
			wantDone: false,
			wantErr:  true,
		},
		{
			name: "moref set but connection secret namespace is empty",
			conv: func() *api.Conversion {
				c := conversionWithSnapshot("snapshot-4")
				c.Spec.Connection.Secret.Namespace = ""
				return c
			}(),
			wantDone: false,
			wantErr:  true,
		},
		{
			// Secret ref is fully set but the secret does not exist in the cluster.
			// testEnsurer uses an empty fake client so e.Client.Get returns not-found.
			name:     "moref set, valid secret ref, but secret not found in cluster",
			conv:     conversionWithSnapshot("snapshot-5"),
			wantDone: false,
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := testEnsurer(t) // no pre-existing k8s objects needed for guard cases
			done, err := e.RemoveOwnedSnapshot(ctx, tt.conv)

			if tt.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if done != tt.wantDone {
				t.Errorf("done = %v, want %v", done, tt.wantDone)
			}
		})
	}
}

// TestSnapshotOwnedByController checks the predicate that decides whether the
// controller created (and is responsible for removing) the snapshot.
func TestSnapshotOwnedByController(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]string
		want     bool
	}{
		{"no settings map", nil, true},
		{"empty SNAPSHOT_MOREF", map[string]string{api.SpecSettingsSnapshotMorefKey: ""}, true},
		{"whitespace-only SNAPSHOT_MOREF", map[string]string{api.SpecSettingsSnapshotMorefKey: "   "}, true},
		{"SNAPSHOT_MOREF provided", map[string]string{api.SpecSettingsSnapshotMorefKey: "snapshot-42"}, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			conv := &api.Conversion{Spec: api.ConversionSpec{Settings: tt.settings}}
			if got := snapshotOwnedByController(conv); got != tt.want {
				t.Errorf("snapshotOwnedByController = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestVolumesFromDiskRefs(t *testing.T) {
	const ns = "test-ns"
	block := core.PersistentVolumeBlock
	fs := core.PersistentVolumeFilesystem

	tests := []struct {
		name         string
		pvcs         []runtime.Object
		disks        []api.DiskRef
		wantMounts   []core.VolumeMount
		wantDevices  []core.VolumeDevice
		wantVolCount int
		wantErr      bool
	}{
		{
			name: "filesystem defaults when MountPath is empty",
			pvcs: []runtime.Object{pvcFilesystem("disk-a", ns)},
			disks: []api.DiskRef{
				{Name: "disk-a", Namespace: ns},
			},
			wantMounts:   []core.VolumeMount{{Name: "disk-a", MountPath: "/mnt/disks/disk0"}},
			wantVolCount: 1,
		},
		{
			name: "block defaults when DevicePath is empty",
			pvcs: []runtime.Object{pvcBlock("disk-b", ns)},
			disks: []api.DiskRef{
				{Name: "disk-b", Namespace: ns, VolumeMode: &block},
			},
			wantDevices:  []core.VolumeDevice{{Name: "disk-b", DevicePath: "/dev/block0"}},
			wantVolCount: 1,
		},
		{
			name: "HyperV provider mount path honored",
			pvcs: []runtime.Object{pvcFilesystem("win-2019-vhdx", ns)},
			disks: []api.DiskRef{
				{Name: "win-2019-vhdx", Namespace: ns, MountPath: "/hyperv/win-2019.vhdx"},
			},
			wantMounts:   []core.VolumeMount{{Name: "win-2019-vhdx", MountPath: "/hyperv/win-2019.vhdx"}},
			wantVolCount: 1,
		},
		{
			name: "OVA provider mount path honored",
			pvcs: []runtime.Object{pvcFilesystem("ova-disk0", ns)},
			disks: []api.DiskRef{
				{Name: "ova-disk0", Namespace: ns, MountPath: "/ova/disk0.vmdk"},
			},
			wantMounts:   []core.VolumeMount{{Name: "ova-disk0", MountPath: "/ova/disk0.vmdk"}},
			wantVolCount: 1,
		},
		{
			name: "custom DevicePath honored for block device",
			pvcs: []runtime.Object{pvcBlock("blk-disk", ns)},
			disks: []api.DiskRef{
				{Name: "blk-disk", Namespace: ns, VolumeMode: &block, DevicePath: "/dev/custom0"},
			},
			wantDevices:  []core.VolumeDevice{{Name: "blk-disk", DevicePath: "/dev/custom0"}},
			wantVolCount: 1,
		},
		{
			name: "mixed disks with and without explicit paths",
			pvcs: []runtime.Object{
				pvcFilesystem("disk0", ns),
				pvcBlock("disk1", ns),
				pvcFilesystem("disk2", ns),
			},
			disks: []api.DiskRef{
				{Name: "disk0", Namespace: ns, MountPath: "/hyperv/disk0.vhdx"},
				{Name: "disk1", Namespace: ns, VolumeMode: &block},
				{Name: "disk2", Namespace: ns},
			},
			wantMounts: []core.VolumeMount{
				{Name: "disk0", MountPath: "/hyperv/disk0.vhdx"},
				{Name: "disk2", MountPath: "/mnt/disks/disk2"},
			},
			wantDevices:  []core.VolumeDevice{{Name: "disk1", DevicePath: "/dev/block1"}},
			wantVolCount: 3,
		},
		{
			name: "VolumeMode from PVC used when DiskRef has none",
			pvcs: []runtime.Object{pvcBlock("pvc-block", ns)},
			disks: []api.DiskRef{
				{Name: "pvc-block", Namespace: ns, DevicePath: "/dev/mydev"},
			},
			wantDevices:  []core.VolumeDevice{{Name: "pvc-block", DevicePath: "/dev/mydev"}},
			wantVolCount: 1,
		},
		{
			name: "DiskRef VolumeMode overrides PVC VolumeMode",
			pvcs: []runtime.Object{pvcBlock("disk-fs", ns)},
			disks: []api.DiskRef{
				{Name: "disk-fs", Namespace: ns, VolumeMode: &fs, MountPath: "/custom/mount"},
			},
			wantMounts:   []core.VolumeMount{{Name: "disk-fs", MountPath: "/custom/mount"}},
			wantVolCount: 1,
		},
		{
			name:    "missing namespace returns error",
			pvcs:    []runtime.Object{},
			disks:   []api.DiskRef{{Name: "no-ns"}},
			wantErr: true,
		},
		{
			name:    "missing PVC returns error",
			pvcs:    []runtime.Object{},
			disks:   []api.DiskRef{{Name: "gone", Namespace: ns}},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := testEnsurer(t, tt.pvcs...)
			volumes, mounts, devices, err := e.VolumesFromDiskRefs(tt.disks)

			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			if got := len(volumes); got != tt.wantVolCount {
				t.Errorf("volumes count = %d, want %d", got, tt.wantVolCount)
			}

			if len(mounts) != len(tt.wantMounts) {
				t.Fatalf("mounts count = %d, want %d", len(mounts), len(tt.wantMounts))
			}
			for i, want := range tt.wantMounts {
				if mounts[i].Name != want.Name {
					t.Errorf("mount[%d].Name = %q, want %q", i, mounts[i].Name, want.Name)
				}
				if mounts[i].MountPath != want.MountPath {
					t.Errorf("mount[%d].MountPath = %q, want %q", i, mounts[i].MountPath, want.MountPath)
				}
			}

			if len(devices) != len(tt.wantDevices) {
				t.Fatalf("devices count = %d, want %d", len(devices), len(tt.wantDevices))
			}
			for i, want := range tt.wantDevices {
				if devices[i].Name != want.Name {
					t.Errorf("device[%d].Name = %q, want %q", i, devices[i].Name, want.Name)
				}
				if devices[i].DevicePath != want.DevicePath {
					t.Errorf("device[%d].DevicePath = %q, want %q", i, devices[i].DevicePath, want.DevicePath)
				}
			}
		})
	}
}

func TestConversionOwnerRefs(t *testing.T) {
	g := NewWithT(t)

	conversion := &api.Conversion{
		ObjectMeta: meta.ObjectMeta{
			Name:      "di-1",
			Namespace: "mtv-test",
			UID:       types.UID("uid-1"),
		},
	}

	refs := conversionOwnerRefs(conversion, "mtv-test")
	g.Expect(refs).To(HaveLen(1))
	g.Expect(refs[0].Kind).To(Equal("Conversion"))
	g.Expect(refs[0].Name).To(Equal("di-1"))
	g.Expect(refs[0].UID).To(Equal(types.UID("uid-1")))
	g.Expect(refs[0].Controller).ToNot(BeNil())
	g.Expect(*refs[0].Controller).To(BeTrue())

	// Cross-namespace ownerRefs are invalid. Needs a finalizer + DeletePod.
	g.Expect(conversionOwnerRefs(conversion, "other-ns")).To(BeEmpty())

	// NewControllerRef needs a UID. Skip until the Conversion is persisted.
	g.Expect(conversionOwnerRefs(&api.Conversion{
		ObjectMeta: meta.ObjectMeta{Name: "di-1", Namespace: "mtv-test"},
	}, "mtv-test")).To(BeEmpty())
}

// TestEnsurePod_AdoptsOwnerRefsOnReuse patches Conversion ownership onto an
// existing ownerless local pod (upgrade-time reuse). Create already sets refs
// via Builder; reuse must not leave the pod ownerless.
func TestEnsurePod_AdoptsOwnerRefsOnReuse(t *testing.T) {
	g := NewWithT(t)

	conversion := &api.Conversion{
		ObjectMeta: meta.ObjectMeta{
			Name:      "di-1",
			Namespace: "mtv-test",
			UID:       types.UID("uid-1"),
			Labels:    map[string]string{"app": "forklift"},
		},
		Spec: api.ConversionSpec{
			Type:            api.DeepInspection,
			TargetNamespace: "mtv-test",
		},
	}
	existing := &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Name:            "di-1-abc",
			Namespace:       "mtv-test",
			ResourceVersion: "1",
			Labels: map[string]string{
				"app":        "forklift",
				"conversion": "di-1",
			},
		},
	}

	ensurer := testEnsurer(t, existing)
	pod, err := ensurer.EnsurePod(conversion)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(pod.OwnerReferences).To(HaveLen(1))
	g.Expect(pod.OwnerReferences[0].UID).To(Equal(types.UID("uid-1")))
	g.Expect(pod.OwnerReferences[0].Kind).To(Equal("Conversion"))

	// Idempotent: already owned, no duplicate refs.
	pod, err = ensurer.EnsurePod(conversion)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(pod.OwnerReferences).To(HaveLen(1))
}

// TestEnsurePodOwnerRefs_RetriesOnConflict re-reads and merges again when
// another client changes ownerRefs between read and patch.
func TestEnsurePodOwnerRefs_RetriesOnConflict(t *testing.T) {
	g := NewWithT(t)

	otherRef := meta.OwnerReference{
		APIVersion: "v1",
		Kind:       "ConfigMap",
		Name:       "other",
		UID:        types.UID("uid-other"),
	}
	existing := &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Name:            "di-1-abc",
			Namespace:       "mtv-test",
			ResourceVersion: "1",
		},
	}
	conversionRefs := []meta.OwnerReference{
		{
			APIVersion: api.SchemeGroupVersion.String(),
			Kind:       "Conversion",
			Name:       "di-1",
			UID:        types.UID("uid-1"),
		},
	}

	patches := 0
	scheme := runtime.NewScheme()
	g.Expect(core.AddToScheme(scheme)).To(Succeed())
	cl := fake.NewClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(existing).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				patches++
				if patches == 1 {
					stored := &core.Pod{}
					if err := c.Get(ctx, client.ObjectKeyFromObject(obj), stored); err != nil {
						return err
					}
					// Concurrent writer lands first. Keep the stored RV so
					// Update succeeds, then surface Conflict to the caller.
					stored.OwnerReferences = append(append([]meta.OwnerReference(nil), stored.OwnerReferences...), otherRef)
					if err := c.Update(ctx, stored); err != nil {
						return err
					}
					return k8serr.NewConflict(
						schema.GroupResource{Group: "", Resource: "pods"},
						stored.Name,
						fmt.Errorf("concurrent ownerRef update"),
					)
				}
				return c.Patch(ctx, obj, patch, opts...)
			},
		}).
		Build()

	ensurer := &Ensurer{
		Client:            cl,
		DestinationClient: cl,
		localDestination:  true,
		Log:               logging.WithName("test"),
	}
	pod, err := ensurer.ensurePodOwnerRefs(existing.DeepCopy(), conversionRefs)
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(patches).To(Equal(2))
	g.Expect(pod.OwnerReferences).To(HaveLen(2))
	uids := []types.UID{pod.OwnerReferences[0].UID, pod.OwnerReferences[1].UID}
	g.Expect(uids).To(ConsistOf(types.UID("uid-other"), types.UID("uid-1")))
}
