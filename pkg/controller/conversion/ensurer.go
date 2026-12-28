package conversion

import (
	"context"
	"errors"
	"fmt"
	"path"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	convctx "github.com/kubev2v/forklift/pkg/controller/conversion/context"
	planutil "github.com/kubev2v/forklift/pkg/controller/plan/util"
	ocp "github.com/kubev2v/forklift/pkg/lib/client/openshift"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Ensurer manages pod lifecycle for a Conversion CR. It holds the
// local (host) client for CR and secret lookups, and a destination
// client for pod and PVC operations on the target cluster.
type Ensurer struct {
	// Client is the local/host k8s client used for reading CRs,
	// providers, and secrets that live on the management cluster.
	Client client.Client
	// DestinationClient is the k8s client for the cluster where pods and
	// PVCs are created. For host providers it equals Client.
	DestinationClient client.Client
	// localDestination is true when pods are created on this cluster
	// (empty Destination or host provider), so Conversion ownerRefs are valid.
	localDestination bool
	Log              logging.LevelLogger
}

// ErrNoPodFound is returned by GetPod / GetPodByLabels when no
// matching pod exists. Callers that treat "not found" as a non-error
// condition should check with errors.Is.
var ErrNoPodFound = errors.New("no matching pod found")

// NewEnsurer builds an Ensurer for the given Conversion CR. When the
// spec references a remote destination provider a remote client is
// constructed automatically otherwise the local client is reused.
func NewEnsurer(localClient client.Client, log logging.LevelLogger, spec api.ConversionSpec) (*Ensurer, error) {
	dest, local, err := resolveDestinationClient(localClient, spec)
	if err != nil {
		return nil, err
	}
	return &Ensurer{
		Client:            localClient,
		DestinationClient: dest,
		localDestination:  local,
		Log:               log,
	}, nil
}

// resolveDestinationClient returns a k8s client for the cluster where
// pods and PVCs should be managed, and whether that cluster is local
// (empty Destination or host provider). Remote providers get a client
// built from the provider URL and secret.
func resolveDestinationClient(localClient client.Client, spec api.ConversionSpec) (client.Client, bool, error) {
	if spec.Destination.Name == "" {
		return localClient, true, nil
	}

	provider := &api.Provider{}
	err := localClient.Get(context.TODO(), types.NamespacedName{
		Namespace: spec.Destination.Namespace,
		Name:      spec.Destination.Name,
	}, provider)
	if err != nil {
		return nil, false, liberr.Wrap(err)
	}

	if provider.IsHost() {
		cl, err := ocp.Client(provider, nil)
		if err != nil {
			return nil, false, err
		}
		return cl, true, nil
	}

	secret := &core.Secret{}
	key, err := provider.SecretKey()
	if err != nil {
		return nil, false, liberr.Wrap(err)
	}
	err = localClient.Get(context.TODO(), key, secret)
	if err != nil {
		return nil, false, liberr.Wrap(err)
	}

	cl, err := ocp.Client(provider, secret)
	if err != nil {
		return nil, false, err
	}
	return cl, false, nil
}

// conversionOwnerRefs owns the pod with the Conversion when GC can work
// (same namespace). Cross-namespace pods still need a finalizer + DeletePod.
func conversionOwnerRefs(conversion *api.Conversion, podNS string) []meta.OwnerReference {
	if conversion.UID == "" || podNS != conversion.Namespace {
		return nil
	}
	return []meta.OwnerReference{
		*meta.NewControllerRef(conversion, api.SchemeGroupVersion.WithKind("Conversion")),
	}
}

// ensurePodOwnerRefs patches Conversion ownership onto an existing local pod
// when cfg carries ownerRefs (create already sets them via Builder). Preserves
// other refs. Optimistic lock + conflict retry so a concurrent ownerRef change
// is not discarded. Used so upgrade-time reuse does not leave ownerless pods.
func (e *Ensurer) ensurePodOwnerRefs(pod *core.Pod, refs []meta.OwnerReference) (*core.Pod, error) {
	if pod == nil || len(refs) == 0 {
		return pod, nil
	}
	key := client.ObjectKeyFromObject(pod)
	for attempt := 0; attempt < 5; attempt++ {
		merged := append([]meta.OwnerReference(nil), pod.OwnerReferences...)
		added := false
		for _, want := range refs {
			found := false
			for _, have := range merged {
				if have.UID == want.UID && have.APIVersion == want.APIVersion && have.Kind == want.Kind {
					found = true
					break
				}
			}
			if !found {
				merged = append(merged, want)
				added = true
			}
		}
		if !added {
			return pod, nil
		}
		base := pod.DeepCopy()
		pod.OwnerReferences = merged
		err := e.DestinationClient.Patch(context.TODO(), pod,
			client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{}))
		if err == nil {
			return pod, nil
		}
		if !k8serr.IsConflict(err) {
			return nil, liberr.Wrap(err)
		}
		fresh := &core.Pod{}
		if gerr := e.DestinationClient.Get(context.TODO(), key, fresh); gerr != nil {
			return nil, liberr.Wrap(gerr)
		}
		pod = fresh
	}
	return nil, liberr.New("timed out patching conversion ownerRefs on pod",
		"namespace", key.Namespace, "name", key.Name)
}

// EnsurePod creates the pod for the Conversion CR if it does not already exist
// and returns it. Returns error when the conversion type is not recognised.
func (e *Ensurer) EnsurePod(conversion *api.Conversion) (*core.Pod, error) {
	cfg := convctx.PodConfigFromSpec(conversion)
	if e.localDestination {
		cfg.OwnerReferences = conversionOwnerRefs(conversion, cfg.TargetNamespace)
	}

	switch conversion.Spec.Type {
	case api.Remote, api.InPlace:
		return e.ensureVirtV2vPodFromSpec(conversion, cfg, convctx.VirtV2vConversionPod)
	case api.Inspection:
		return e.ensureVirtV2vPodFromSpec(conversion, cfg, convctx.VirtV2vInspectionPod)
	case api.DeepInspection:
		return e.ensureDeepInspectionPodFromSpec(conversion, cfg)
	default:
		return nil, fmt.Errorf("unsupported conversion type: %q", conversion.Spec.Type)
	}
}

// ensureDeepInspectionPodFromSpec creates the deep inspection pod for a Conversion
// CR if one does not already exist and returns it.
func (e *Ensurer) ensureDeepInspectionPodFromSpec(conversion *api.Conversion, cfg convctx.PodConfig) (pod *core.Pod, err error) {
	if conversion.Status.Snapshot != nil && conversion.Status.Snapshot.Moref != "" {
		cfg.DeepInspectionSnapshotMoref = conversion.Status.Snapshot.Moref
	}
	pod, err = e.GetPod(conversion, cfg.PodLabels)
	if err != nil && !errors.Is(err, ErrNoPodFound) {
		return nil, err
	}
	if pod != nil {
		return e.ensurePodOwnerRefs(pod, cfg.OwnerReferences)
	}

	secret := &core.Secret{}
	if conversion.Spec.Connection.Secret.Name != "" {
		err = e.DestinationClient.Get(context.TODO(), types.NamespacedName{
			Namespace: conversion.Spec.Connection.Secret.Namespace,
			Name:      conversion.Spec.Connection.Secret.Name,
		}, secret)
		if err != nil {
			return nil, liberr.Wrap(err)
		}
	}

	vm := &plan.VMStatus{}
	vm.Ref = conversion.Spec.VM

	volumes, mounts, devices, err := e.VolumesFromDiskRefs(conversion.Spec.Disks)
	if err != nil {
		return nil, err
	}

	if diskEnc := conversion.Spec.DiskEncryption; diskEnc != nil && diskEnc.Type == api.DiskEncryptionTypeLUKS && diskEnc.Secret.Name != "" {
		volumes = append(volumes, core.Volume{
			Name: "luks",
			VolumeSource: core.VolumeSource{
				Secret: &core.SecretVolumeSource{SecretName: diskEnc.Secret.Name},
			},
		})
		mounts = append(mounts, core.VolumeMount{
			Name:      "luks",
			MountPath: "/etc/luks",
			ReadOnly:  true,
		})
	}

	volumes, mounts = appendExtraVolumes(conversion.Spec, volumes, mounts)

	builder := &Builder{Config: cfg}
	pod, err = builder.BuildDeepInspectionPod(vm, volumes, mounts, devices, secret)
	if err != nil {
		return nil, err
	}
	if pod == nil {
		return nil, fmt.Errorf("couldn't prepare deep inspection pod for vm %s", vm.String())
	}

	err = e.DestinationClient.Create(context.TODO(), pod)
	if err != nil {
		return nil, liberr.Wrap(err)
	}

	e.Log.Info(
		"Created deep inspection pod.",
		"pod", path.Join(pod.Namespace, pod.Name),
		"vm", vm.String())
	return pod, nil
}

// ensureVirtV2vPodFromSpec creates the virt-v2v pod for a Conversion
// CR if one does not already exist and returns it.
func (e *Ensurer) ensureVirtV2vPodFromSpec(conversion *api.Conversion, cfg convctx.PodConfig, podType convctx.V2vPodType) (pod *core.Pod, err error) {
	pod, err = e.GetPod(conversion, cfg.PodLabels)
	if err != nil && !errors.Is(err, ErrNoPodFound) {
		return nil, err
	}
	if pod != nil {
		return e.ensurePodOwnerRefs(pod, cfg.OwnerReferences)
	}

	secret := &core.Secret{}
	if conversion.Spec.Connection.Secret.Name != "" {
		err = e.DestinationClient.Get(context.TODO(), types.NamespacedName{
			Namespace: conversion.Spec.Connection.Secret.Namespace,
			Name:      conversion.Spec.Connection.Secret.Name,
		}, secret)
		if err != nil {
			return nil, liberr.Wrap(err)
		}
	}

	vm := &plan.VMStatus{}
	vm.Ref = conversion.Spec.VM

	volumes, mounts, devices, err := e.VolumesFromDiskRefs(conversion.Spec.Disks)
	if err != nil {
		return nil, err
	}

	if shift, sErr := e.anyNetAppShiftDisk(conversion.Spec.Disks); sErr != nil {
		e.Log.Error(sErr, "Could not check for NetApp Shift PVCs; skipping init container.")
	} else if shift {
		cfg.ExtraInitContainers = append(cfg.ExtraInitContainers,
			NetAppShiftDiskPermsInitContainer(mounts, cfg.Image))
	}

	volumes = append(volumes, core.Volume{
		Name:         convctx.VddkVolumeName,
		VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}},
	})
	mounts = append(mounts, core.VolumeMount{
		Name:      convctx.VddkVolumeName,
		MountPath: "/opt",
	})

	if diskEnc := conversion.Spec.DiskEncryption; diskEnc != nil && diskEnc.Type == api.DiskEncryptionTypeLUKS && diskEnc.Secret.Name != "" {
		volumes = append(volumes, core.Volume{
			Name: "luks",
			VolumeSource: core.VolumeSource{
				Secret: &core.SecretVolumeSource{SecretName: diskEnc.Secret.Name},
			},
		})
		mounts = append(mounts, core.VolumeMount{
			Name:      "luks",
			MountPath: "/etc/luks",
			ReadOnly:  true,
		})
	}

	volumes, mounts = appendExtraVolumes(conversion.Spec, volumes, mounts)

	inPlace := conversion.Spec.Type == api.InPlace

	builder := &Builder{Config: cfg}
	pod, err = builder.BuildVirtV2vPod(vm, volumes, mounts, devices, secret, podType, inPlace)
	if err != nil {
		return nil, err
	}
	if pod == nil {
		return nil, fmt.Errorf("couldn't prepare virt-v2v pod for vm %s", vm.String())
	}

	err = e.DestinationClient.Create(context.TODO(), pod)
	if err != nil {
		return nil, liberr.Wrap(err)
	}

	e.Log.Info(
		"Created virt-v2v pod.",
		"pod", path.Join(pod.Namespace, pod.Name),
		"vm", vm.String())
	return pod, nil
}

// GetPod returns the managed pod matching the given labels, or nil.
// It searches on the destination cluster.
func (e *Ensurer) GetPod(conversion *api.Conversion, labels map[string]string) (*core.Pod, error) {
	list := &core.PodList{}
	err := e.DestinationClient.List(context.TODO(), list,
		client.InNamespace(conversion.Spec.TargetNamespace),
		client.MatchingLabels(labels),
	)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	if len(list.Items) == 1 {
		return &list.Items[0], nil
	} else if len(list.Items) > 1 {
		return nil, liberr.New("found multiple pods with the same labels", "labels", labels)
	}
	return nil, ErrNoPodFound
}

// DeletePod finds the pod that was created for the Conversion CR and deletes
// it. Returns nil when no pod is found (already gone or never created).
func (e *Ensurer) DeletePod(conversion *api.Conversion) error {
	cfg := convctx.PodConfigFromSpec(conversion)
	pod, err := e.GetPod(conversion, cfg.PodLabels)
	if errors.Is(err, ErrNoPodFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := e.DestinationClient.Delete(context.TODO(), pod); err != nil && !k8serr.IsNotFound(err) {
		return liberr.Wrap(err)
	}
	return nil
}

// RemoveOwnedSnapshot drives async vSphere snapshot removal for a
// controller-owned DeepInspection snapshot. Returns (true, nil) when done or
// when there is nothing to remove. Returns (false, nil) while the vSphere
// task is still in flight; the caller must persist status and requeue.
func (e *Ensurer) RemoveOwnedSnapshot(ctx context.Context, conversion *api.Conversion) (bool, error) {
	if conversion.Spec.Type != api.DeepInspection {
		return true, nil
	}
	if !snapshotOwnedByController(conversion) {
		return true, nil
	}
	if conversion.Status.Snapshot == nil || conversion.Status.Snapshot.Moref == "" {
		return true, nil
	}

	if conversion.Spec.Connection.Secret.Name == "" || conversion.Spec.Connection.Secret.Namespace == "" {
		return false, liberr.New("cannot remove snapshot: connection secret not set",
			"conversion", path.Join(conversion.Namespace, conversion.Name))
	}
	secret := &core.Secret{}
	if err := e.Client.Get(ctx, types.NamespacedName{
		Namespace: conversion.Spec.Connection.Secret.Namespace,
		Name:      conversion.Spec.Connection.Secret.Name,
	}, secret); err != nil {
		return false, liberr.Wrap(err)
	}

	snap := conversion.Status.Snapshot

	snapClient, err := newSnapshotClientFromSecret(ctx, e.Log, secret, conversion.Spec.VM)
	if err != nil {
		return false, err
	}
	defer snapClient.Close()

	if snap.RemoveTaskID == "" {
		// Stage 1: submit removal task.
		taskID, err := snapClient.RemoveSnapshot(snap.Moref)
		if err != nil {
			return false, err
		}
		snap.RemoveTaskID = taskID
		e.Log.Info("Snapshot removal task submitted.",
			"moref", snap.Moref, "taskID", snap.RemoveTaskID,
			"conversion", path.Join(conversion.Namespace, conversion.Name))
		return false, nil
	}

	// Stage 2: poll for completion.
	ready, err := snapClient.CheckRemoveTaskReady(snap.RemoveTaskID)
	if err != nil {
		return false, err
	}
	if !ready {
		return false, nil
	}
	e.Log.Info("Owned snapshot removed.",
		"moref", snap.Moref,
		"conversion", path.Join(conversion.Namespace, conversion.Name))
	conversion.Status.Snapshot = nil
	return true, nil
}

// VolumesFromDiskRefs converts a slice of DiskRef into Kubernetes
// volume, mount, and device entries ready for a pod spec. Each PVC
// is looked up on the destination cluster in the namespace specified
// in the DiskRef so that volume mode can be determined when not
// already set.
func (e *Ensurer) VolumesFromDiskRefs(disks []api.DiskRef) (volumes []core.Volume, mounts []core.VolumeMount, devices []core.VolumeDevice, err error) {
	for i, disk := range disks {
		if disk.Namespace == "" {
			err = fmt.Errorf("spec.disks[%d] (%q): namespace is required", i, disk.Name)
			return
		}

		pvc := &core.PersistentVolumeClaim{}
		err = e.DestinationClient.Get(context.TODO(), types.NamespacedName{
			Namespace: disk.Namespace,
			Name:      disk.Name,
		}, pvc)
		if err != nil {
			err = liberr.Wrap(err)
			return
		}

		volumes = append(volumes, core.Volume{
			Name: disk.Name,
			VolumeSource: core.VolumeSource{
				PersistentVolumeClaim: &core.PersistentVolumeClaimVolumeSource{
					ClaimName: disk.Name,
				},
			},
		})

		volumeMode := disk.VolumeMode
		if volumeMode == nil && pvc.Spec.VolumeMode != nil {
			volumeMode = pvc.Spec.VolumeMode
		}

		if volumeMode != nil && *volumeMode == core.PersistentVolumeBlock {
			devPath := disk.DevicePath
			if devPath == "" {
				devPath = fmt.Sprintf("/dev/block%v", i)
			}
			devices = append(devices, core.VolumeDevice{
				Name:       disk.Name,
				DevicePath: devPath,
			})
		} else {
			mountPath := disk.MountPath
			if mountPath == "" {
				mountPath = fmt.Sprintf("/mnt/disks/disk%v", i)
			}
			mounts = append(mounts, core.VolumeMount{
				Name:      disk.Name,
				MountPath: mountPath,
			})
		}
	}
	return
}

// appendExtraVolumes appends provider-specific storage (e.g. HyperV SMB share,
// OVA NFS share) to the pod volumes and mounts. Names are controller-generated
// and won't collide with disk PVC names.
func appendExtraVolumes(spec api.ConversionSpec, volumes []core.Volume, mounts []core.VolumeMount) ([]core.Volume, []core.VolumeMount) {
	return append(volumes, spec.ExtraVolumes...), append(mounts, spec.ExtraMounts...)
}

// anyNetAppShiftDisk returns true if any disk in the list is backed by a
// NetApp Shift (NFS-offloaded) PVC, by checking PVC annotations on the
// destination cluster.
func (e *Ensurer) anyNetAppShiftDisk(disks []api.DiskRef) (bool, error) {
	for _, disk := range disks {
		if disk.Namespace == "" {
			continue
		}
		pvc := &core.PersistentVolumeClaim{}
		if err := e.DestinationClient.Get(context.TODO(), types.NamespacedName{
			Namespace: disk.Namespace,
			Name:      disk.Name,
		}, pvc); err != nil {
			return false, liberr.Wrap(err)
		}
		if planutil.IsNetAppShiftPersistentVolumeClaim(pvc.Annotations) {
			return true, nil
		}
	}
	return false, nil
}

// EnsureVirtV2vPod creates the conversion or inspection pod if it does
// not already exist. Helper funvtion for the plan pod creation.
func EnsureVirtV2vPod(k8sClient client.Client, log logging.LevelLogger, vm *plan.VMStatus, volumes []core.Volume, mounts []core.VolumeMount, devices []core.VolumeDevice, secret *core.Secret, podType convctx.V2vPodType, inPlace bool, cfg convctx.PodConfig) error {
	existing, err := GetPodByLabels(k8sClient, cfg.TargetNamespace, cfg.PodLabels)
	if err != nil && !errors.Is(err, ErrNoPodFound) {
		return err
	}
	if existing != nil {
		return nil
	}

	builder := &Builder{Config: cfg}
	pod, err := builder.BuildVirtV2vPod(vm, volumes, mounts, devices, secret, podType, inPlace)
	if err != nil {
		return err
	}
	if pod == nil {
		log.Info("Couldn't prepare virt-v2v pod for vm.", "vm", vm.String())
		return nil
	}

	err = k8sClient.Create(context.TODO(), pod)
	if err != nil {
		return liberr.Wrap(err)
	}

	log.Info(
		"Created virt-v2v pod.",
		"pod", path.Join(pod.Namespace, pod.Name),
		"vm", vm.String())
	return nil
}

// GetPodByLabels returns the first pod matching the given labels in
// the namespace or nil.
func GetPodByLabels(k8sClient client.Client, namespace string, labels map[string]string) (*core.Pod, error) {
	list := &core.PodList{}
	err := k8sClient.List(context.TODO(), list,
		client.InNamespace(namespace),
		client.MatchingLabels(labels),
	)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	if len(list.Items) == 1 {
		return &list.Items[0], nil
	} else if len(list.Items) > 1 {
		return nil, liberr.New("found multiple pods with the same labels", "labels", labels)
	}
	return nil, ErrNoPodFound
}

// DiskRefsFromVolumes converts resolved volumes, mounts, devices and PVCs
// into DiskRef entries for a Conversion CR spec.
func DiskRefsFromVolumes(volumes []core.Volume, mounts []core.VolumeMount, devices []core.VolumeDevice, pvcs []*core.PersistentVolumeClaim) []api.DiskRef {
	mountByName := make(map[string]string, len(mounts))
	for _, m := range mounts {
		mountByName[m.Name] = m.MountPath
	}
	deviceByName := make(map[string]string, len(devices))
	for _, d := range devices {
		deviceByName[d.Name] = d.DevicePath
	}

	pvcsByName := make(map[string]*core.PersistentVolumeClaim, len(pvcs))
	for _, pvc := range pvcs {
		pvcsByName[pvc.Name] = pvc
	}

	var refs []api.DiskRef
	for _, vol := range volumes {
		if vol.PersistentVolumeClaim == nil {
			continue
		}
		pvc := pvcsByName[vol.PersistentVolumeClaim.ClaimName]
		if pvc == nil {
			continue
		}
		dr := api.DiskRef{
			Name:       pvc.Name,
			Namespace:  pvc.Namespace,
			MountPath:  mountByName[vol.Name],
			DevicePath: deviceByName[vol.Name],
		}
		if pvc.Spec.VolumeMode != nil {
			mode := *pvc.Spec.VolumeMode
			dr.VolumeMode = &mode
		}
		refs = append(refs, dr)
	}
	return refs
}

// DiskRefsFromNames builds DiskRef entries from disk path names.
func DiskRefsFromNames(diskNames []string) []api.DiskRef {
	refs := make([]api.DiskRef, 0, len(diskNames))
	for _, name := range diskNames {
		refs = append(refs, api.DiskRef{Name: name})
	}
	return refs
}
