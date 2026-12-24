package conversion

import (
	"fmt"
	"maps"
	"strconv"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	convctx "github.com/kubev2v/forklift/pkg/controller/conversion/context"
	"github.com/kubev2v/forklift/pkg/settings"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	qemuUser  = int64(107)
	qemuGroup = int64(107)

	nbdkitNfcPluginSubPath   = "nbdkit-nfc-plugin.so"
	nbdkitNfcPluginMountPath = "/usr/lib64/nbdkit/plugins/nbdkit-nfc-plugin.so"
)

// Builder constructs virt-v2v pod specs from a fully-resolved PodConfig.
// Callers must populate all PodConfig fields before invoking the builder.
type Builder struct {
	Config convctx.PodConfig
}

// BuildVirtV2vPod is the main entry point that builds a complete pod
// for either conversion or inspection, calling the type-specific
// builder for additional settings. All data comes from b.Config.
func (b *Builder) BuildVirtV2vPod(vm *plan.VMStatus, volumes []core.Volume, volumeMounts []core.VolumeMount, volumeDevices []core.VolumeDevice, v2vSecret *core.Secret, podType convctx.V2vPodType, inPlace bool) (pod *core.Pod, err error) {
	pod, environment, err := b.GetVirtV2vPodSpec(vm, volumes, volumeMounts, volumeDevices, v2vSecret, inPlace)
	if err != nil {
		return nil, err
	}

	environment, err = b.BuildV2vPodEnvironment(environment, vm)
	if err != nil {
		return nil, err
	}

	switch podType {
	case convctx.VirtV2vConversionPod:
		err = b.BuildVirtV2vConversionPod(pod, environment, vm)
	case convctx.VirtV2vInspectionPod:
		pod, err = b.BuildVirtV2vInspectionPod(pod, environment, vm)
	}

	return
}

// validateExtraInitContainers rejects extra init containers that set
// lifecycle.stopSignal. StopSignal requires a pod with a non-empty
// .spec.os.name, and setting spec.os.name would constrain scheduling of
// conversion pods, so forklift does not support stopSignal in conversion
// pods. The caller (API server) would otherwise fail pod creation with a
// less actionable message.
func validateExtraInitContainers(containers []core.Container) error {
	for i := range containers {
		lifecycle := containers[i].Lifecycle
		if lifecycle == nil || lifecycle.StopSignal == nil {
			continue
		}
		return fmt.Errorf(
			"extraInitContainers[%d] (name %q) sets lifecycle.stopSignal, which requires a pod with .spec.os.name set; forklift does not support stopSignal in conversion pods",
			i,
			containers[i].Name)
	}
	return nil
}

// streamingSidecar builds the init container that exposes the disk-streaming
// payload (VDDK library and/or nbdkit plugins) through /opt of the shared
// scratch volume: both the VDDK image and the go-nfc image copy their
// payload there at startup.
func streamingSidecar(name, image string) core.Container {
	allowPrivilegeEscalation := false
	return core.Container{
		Name:            name,
		Image:           image,
		ImagePullPolicy: core.PullIfNotPresent,
		VolumeMounts: []core.VolumeMount{
			{Name: convctx.VddkVolumeName, MountPath: "/opt"},
		},
		Resources: core.ResourceRequirements{
			Requests: core.ResourceList{
				core.ResourceCPU:    resource.MustParse("100m"),
				core.ResourceMemory: resource.MustParse("150Mi"),
			},
			Limits: core.ResourceList{
				core.ResourceCPU:    resource.MustParse("1000m"),
				core.ResourceMemory: resource.MustParse("500Mi"),
			},
		},
		SecurityContext: &core.SecurityContext{
			AllowPrivilegeEscalation: &allowPrivilegeEscalation,
			Capabilities:             &core.Capabilities{Drop: []core.Capability{"ALL"}},
		},
	}
}

// nfcPluginOverlayMount overlays the nbdkit-nfc plugin copied by the sidecar
// image into the scratch volume on the nbdkit plugin path, without replacing
// the image's built-in plugin directory.
func nfcPluginOverlayMount() core.VolumeMount {
	return core.VolumeMount{
		Name:      convctx.VddkVolumeName,
		MountPath: nbdkitNfcPluginMountPath,
		SubPath:   nbdkitNfcPluginSubPath,
	}
}

// GetVirtV2vPodSpec builds the barebones pod spec.
func (b *Builder) GetVirtV2vPodSpec(vm *plan.VMStatus, volumes []core.Volume, volumeMounts []core.VolumeMount, volumeDevices []core.VolumeDevice, v2vSecret *core.Secret, inPlace bool) (pod *core.Pod, environment []core.EnvVar, err error) {
	cfg := &b.Config

	fsGroup := qemuGroup
	user := qemuUser
	nonRoot := true
	allowPrivilegeEscalation := false

	if v2vSecret == nil || v2vSecret.Name == "" {
		err = fmt.Errorf("v2vSecret must be a non-nil secret with a non-empty name")
		return
	}
	// Policy: reject lifecycle.stopSignal in extra init containers instead of
	// silently setting pod spec.os.name. stopSignal requires a non-empty
	// spec.os.name, and the OS value affects node scheduling, so conversion
	// pods must opt out explicitly rather than inherit a surprising OS.
	if err = validateExtraInitContainers(cfg.ExtraInitContainers); err != nil {
		return
	}
	volumes = append(volumes, core.Volume{
		Name: "secret-volume",
		VolumeSource: core.VolumeSource{
			Secret: &core.SecretVolumeSource{SecretName: v2vSecret.Name},
		},
	})
	volumeMounts = append(volumeMounts, core.VolumeMount{
		Name:      "secret-volume",
		ReadOnly:  true,
		MountPath: "/etc/secret",
	})

	if cfg.ConversionTempStorageClass != "" && cfg.ConversionTempStorageSize != "" {
		storageClass := cfg.ConversionTempStorageClass
		volumeMode := core.PersistentVolumeFilesystem
		volumes = append(volumes, core.Volume{
			Name: "conversion-temp-storage",
			VolumeSource: core.VolumeSource{
				Ephemeral: &core.EphemeralVolumeSource{
					VolumeClaimTemplate: &core.PersistentVolumeClaimTemplate{
						Spec: core.PersistentVolumeClaimSpec{
							AccessModes:      []core.PersistentVolumeAccessMode{core.ReadWriteOnce},
							StorageClassName: &storageClass,
							VolumeMode:       &volumeMode,
							Resources: core.VolumeResourceRequirements{
								Requests: core.ResourceList{
									core.ResourceStorage: resource.MustParse(cfg.ConversionTempStorageSize),
								},
							},
						},
					},
				},
			},
		})
		volumeMounts = append(volumeMounts, core.VolumeMount{
			Name:      "conversion-temp-storage",
			MountPath: "/var/tmp/virt-v2v",
		})
		environment = append(environment, core.EnvVar{Name: "TMPDIR", Value: "/var/tmp/virt-v2v"})
	}

	if inPlace {
		environment = append(environment, core.EnvVar{Name: "V2V_inPlace", Value: "1"})
	}

	initContainers := append([]core.Container(nil), cfg.ExtraInitContainers...)
	// The vddkImage setting carries either a VDDK image or the go-nfc image
	// (resolved with the GO_NFC_IMAGE fallback); the payload copied into /opt
	// is detected at runtime. Without any streaming image the pod falls back
	// to the legacy libvirt https transport and streams without a sidecar.
	if cfg.VDDKImage != "" {
		initContainers = append(initContainers, streamingSidecar("vddk-side-car", cfg.VDDKImage))
		volumeMounts = append(volumeMounts, nfcPluginOverlayMount())
	}

	annotations := map[string]string{}
	if cfg.TransferNetworkAnnotations != nil {
		maps.Copy(annotations, cfg.TransferNetworkAnnotations)
	}

	seccompProfile := core.SeccompProfile{Type: core.SeccompProfileTypeRuntimeDefault}
	if settings.Settings.OpenShift {
		unshare := "profiles/unshare.json"
		seccompProfile = core.SeccompProfile{
			Type:             core.SeccompProfileTypeLocalhost,
			LocalhostProfile: &unshare,
		}
	}

	podLabels := make(map[string]string)
	if cfg.PodLabels != nil {
		maps.Copy(podLabels, cfg.PodLabels)
	}

	var podNodeSelector map[string]string
	if cfg.PodNodeSelector != nil {
		podNodeSelector = make(map[string]string)
		maps.Copy(podNodeSelector, cfg.PodNodeSelector)
	}
	if cfg.PodAnnotations != nil {
		maps.Copy(annotations, cfg.PodAnnotations)
	}

	pod = &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Namespace:       cfg.TargetNamespace,
			Annotations:     annotations,
			Labels:          podLabels,
			OwnerReferences: cfg.OwnerReferences,
		},
		Spec: core.PodSpec{
			SecurityContext: &core.PodSecurityContext{
				FSGroup:        &fsGroup,
				RunAsUser:      &user,
				RunAsNonRoot:   &nonRoot,
				SeccompProfile: &seccompProfile,
			},
			NodeSelector:   podNodeSelector,
			Affinity:       cfg.Affinity,
			RestartPolicy:  core.RestartPolicyNever,
			InitContainers: initContainers,
			Containers: []core.Container{
				{
					Env:             nil, // set by type-specific builder
					ImagePullPolicy: core.PullAlways,
					Resources: core.ResourceRequirements{
						Requests: core.ResourceList{
							core.ResourceCPU:    resource.MustParse(Settings.VirtV2vContainerRequestsCpu),
							core.ResourceMemory: resource.MustParse(Settings.VirtV2vContainerRequestsMemory),
						},
						Limits: core.ResourceList{
							core.ResourceCPU:    resource.MustParse(Settings.VirtV2vContainerLimitsCpu),
							core.ResourceMemory: resource.MustParse(Settings.VirtV2vContainerLimitsMemory),
						},
					},
					EnvFrom: []core.EnvFromSource{
						{
							Prefix: "V2V_",
							SecretRef: &core.SecretEnvSource{
								LocalObjectReference: core.LocalObjectReference{Name: v2vSecret.Name},
							},
						},
					},
					Image:         convctx.GetVirtV2vImage(cfg),
					VolumeMounts:  volumeMounts,
					VolumeDevices: volumeDevices,
					Ports: []core.ContainerPort{
						{Name: "metrics", ContainerPort: 2112, Protocol: core.ProtocolTCP},
					},
					SecurityContext: &core.SecurityContext{
						AllowPrivilegeEscalation: &allowPrivilegeEscalation,
						Capabilities:             &core.Capabilities{Drop: []core.Capability{"ALL"}},
					},
				},
			},
			Volumes: volumes,
		},
	}

	if sa := convctx.ResolveServiceAccount(cfg); sa != "" {
		pod.Spec.ServiceAccountName = sa
	}
	SetKvmOnPodSpec(&pod.Spec, cfg.RequestKVM)
	return
}

// BuildVirtV2vConversionPod applies conversion-specific settings to a pod.
func (b *Builder) BuildVirtV2vConversionPod(pod *core.Pod, environment []core.EnvVar, vm *plan.VMStatus) error {
	pod.GenerateName = b.Config.GenerateName
	pod.Labels[convctx.LabelApp] = "virt-v2v"
	pod.Spec.Containers[0].Name = "virt-v2v"
	pod.Spec.Containers[0].TerminationMessagePolicy = core.TerminationMessageFallbackToLogsOnError
	pod.Spec.Containers[0].Env = environment
	return nil
}

// BuildVirtV2vInspectionPod applies inspection-specific settings to a pod.
// Inspection env vars must be populated in b.Config.Environment by the caller.
func (b *Builder) BuildVirtV2vInspectionPod(pod *core.Pod, environment []core.EnvVar, vm *plan.VMStatus) (*core.Pod, error) {
	pod.GenerateName = b.Config.GenerateName + "inspection-"
	pod.Labels[convctx.LabelApp] = "virt-v2v-inspection"
	pod.Spec.Containers[0].Name = "virt-v2v-inspection"
	pod.Spec.Containers[0].Env = environment
	return pod, nil
}

// GetDeepInspectionPodSpec builds a pod spec for the deep inspection
func (b *Builder) GetDeepInspectionPodSpec(volumes []core.Volume, volumeMounts []core.VolumeMount, volumeDevices []core.VolumeDevice, secret *core.Secret) (*core.Pod, error) {
	cfg := &b.Config

	img := convctx.GetDeepInspectionImage(cfg)
	if img == "" {
		return nil, fmt.Errorf("deep inspection container image is not set (Conversion spec.image, DEEP_INSPECTION_IMAGE, or DEEP_INSPECTION_IMAGE_XFS when xfsCompatibility is enabled)")
	}
	isHyperV := cfg.IsHyperVSource()
	useNbd := false
	for _, e := range cfg.Environment {
		if e.Name == api.SpecSettingsNbdDisksKey && e.Value != "" {
			useNbd = true
			break
		}
	}
	// Deep inspection has no https legacy fallback: it requires a streaming
	// image (VDDK or go-nfc, resolved through the vddkImage setting).
	if cfg.VDDKImage == "" && !isHyperV && !useNbd {
		return nil, fmt.Errorf("a disk streaming image is required for deep inspection but none is set (Conversion spec.vddkImage, VDDK_IMAGE or GO_NFC_IMAGE)")
	}

	runAsUser := int64(1001)
	fsGroup := int64(1001)
	nonRoot := true
	allowPrivilegeEscalation := false

	if !isHyperV && !useNbd && !vddkVolumeInList(volumes) {
		volumes = append(volumes, core.Volume{
			Name:         convctx.VddkVolumeName,
			VolumeSource: core.VolumeSource{EmptyDir: &core.EmptyDirVolumeSource{}},
		})
		volumeMounts = append(volumeMounts, core.VolumeMount{
			Name:      convctx.VddkVolumeName,
			MountPath: "/opt",
		})
	}

	var initContainers []core.Container
	if !isHyperV && !useNbd && cfg.VDDKImage != "" {
		// Single streaming sidecar: the image carries either the VDDK
		// library or the nbdkit NFC plugin; the payload is detected at
		// runtime by the deep inspection tooling.
		initContainers = append(initContainers, streamingSidecar("vddk-side-car", cfg.VDDKImage))
	}

	if secret != nil && secret.Name != "" {
		volumes = append(volumes, core.Volume{
			Name: "connection-secret",
			VolumeSource: core.VolumeSource{
				Secret: &core.SecretVolumeSource{SecretName: secret.Name},
			},
		})
		volumeMounts = append(volumeMounts, core.VolumeMount{
			Name:      "connection-secret",
			ReadOnly:  true,
			MountPath: "/etc/secret",
		})
	}

	annotations := map[string]string{}
	if cfg.TransferNetworkAnnotations != nil {
		maps.Copy(annotations, cfg.TransferNetworkAnnotations)
	}
	if cfg.PodAnnotations != nil {
		maps.Copy(annotations, cfg.PodAnnotations)
	}

	seccompProfile := core.SeccompProfile{Type: core.SeccompProfileTypeRuntimeDefault}
	if settings.Settings.OpenShift {
		unshare := "profiles/unshare.json"
		seccompProfile = core.SeccompProfile{
			Type:             core.SeccompProfileTypeLocalhost,
			LocalhostProfile: &unshare,
		}
	}

	podLabels := make(map[string]string)
	if cfg.PodLabels != nil {
		maps.Copy(podLabels, cfg.PodLabels)
	}

	var podNodeSelector map[string]string
	if cfg.PodNodeSelector != nil {
		podNodeSelector = make(map[string]string)
		maps.Copy(podNodeSelector, cfg.PodNodeSelector)
	}

	pod := &core.Pod{
		ObjectMeta: meta.ObjectMeta{
			Namespace:       cfg.TargetNamespace,
			Annotations:     annotations,
			Labels:          podLabels,
			OwnerReferences: cfg.OwnerReferences,
		},
		Spec: core.PodSpec{
			SecurityContext: &core.PodSecurityContext{
				FSGroup:        &fsGroup,
				RunAsUser:      &runAsUser,
				RunAsNonRoot:   &nonRoot,
				SeccompProfile: &seccompProfile,
			},
			NodeSelector:   podNodeSelector,
			Affinity:       cfg.Affinity,
			RestartPolicy:  core.RestartPolicyNever,
			InitContainers: initContainers,
			Containers: []core.Container{
				{
					Name:            "deep-inspection",
					Image:           img,
					ImagePullPolicy: core.PullAlways,
					// Sized from ForkliftController deep_inspection_container_* settings
					// (DEEP_INSPECTION_CONTAINER_* env), same pattern as virt-v2v pods.
					Resources: core.ResourceRequirements{
						Requests: core.ResourceList{
							core.ResourceCPU:    resource.MustParse(Settings.DeepInspectionContainerRequestsCpu),
							core.ResourceMemory: resource.MustParse(Settings.DeepInspectionContainerRequestsMemory),
						},
						Limits: core.ResourceList{
							core.ResourceCPU:    resource.MustParse(Settings.DeepInspectionContainerLimitsCpu),
							core.ResourceMemory: resource.MustParse(Settings.DeepInspectionContainerLimitsMemory),
						},
					},
					VolumeMounts:  volumeMounts,
					VolumeDevices: volumeDevices,
					SecurityContext: &core.SecurityContext{
						AllowPrivilegeEscalation: &allowPrivilegeEscalation,
						Capabilities:             &core.Capabilities{Drop: []core.Capability{"ALL"}},
					},
				},
			},
			Volumes: volumes,
		},
	}

	if sa := convctx.ResolveServiceAccount(cfg); sa != "" {
		pod.Spec.ServiceAccountName = sa
	}

	SetKvmOnPodSpec(&pod.Spec, cfg.RequestKVM)

	return pod, nil
}

func vddkVolumeInList(volumes []core.Volume) bool {
	for _, v := range volumes {
		if v.Name == convctx.VddkVolumeName {
			return true
		}
	}
	return false
}

// BuildDeepInspectionPodEnvironment builds environment variables for deep inspection pods.
// Any SNAPSHOT_MOREF already present in Config.Environment is dropped so the
// controller value always takes precedent.
func (b *Builder) BuildDeepInspectionPodEnvironment(vm *plan.VMStatus) []core.EnvVar {
	var env []core.EnvVar
	for _, e := range b.Config.Environment {
		if e.Name != "SNAPSHOT_MOREF" {
			env = append(env, e)
		}
	}
	if vm != nil && vm.ID != "" {
		env = append(env, core.EnvVar{Name: "VM_MOREF", Value: vm.ID})
	}
	if b.Config.DeepInspectionSnapshotMoref != "" {
		env = append(env, core.EnvVar{Name: "SNAPSHOT_MOREF", Value: b.Config.DeepInspectionSnapshotMoref})
	}
	env = b.appendDiskEncryptionEnv(env)
	return env
}

// BuildDeepInspectionPod builds a pod for DeepInspection conversions.
func (b *Builder) BuildDeepInspectionPod(vm *plan.VMStatus, volumes []core.Volume, volumeMounts []core.VolumeMount, volumeDevices []core.VolumeDevice, secret *core.Secret) (*core.Pod, error) {
	pod, err := b.GetDeepInspectionPodSpec(volumes, volumeMounts, volumeDevices, secret)
	if err != nil {
		return nil, err
	}

	pod.GenerateName = b.Config.GenerateName + "deep-inspection-"
	pod.Labels[convctx.LabelApp] = "deep-inspection"
	pod.Spec.Containers[0].Env = b.BuildDeepInspectionPodEnvironment(vm)
	return pod, nil
}

// BuildV2vPodEnvironment appends env vars from PodConfig,
// then adds common variables (memSize, smp, LOCAL_MIGRATION, encryption).
func (b *Builder) BuildV2vPodEnvironment(env []core.EnvVar, vm *plan.VMStatus) ([]core.EnvVar, error) {
	env = append(env, b.Config.Environment...)

	if settings.Settings.VirtV2vMemSize > 0 {
		env = append(env, core.EnvVar{
			Name:  "V2V_memSize",
			Value: strconv.Itoa(settings.Settings.VirtV2vMemSize),
		})
	}
	if settings.Settings.VirtV2vSmp > 0 {
		env = append(env, core.EnvVar{
			Name:  "V2V_smp",
			Value: strconv.Itoa(settings.Settings.VirtV2vSmp),
		})
	}
	if settings.Settings.VsphereVmwareDriverRemoval {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_vsphereVmwareDriverRemoval",
				Value: "true",
			})
	}
	if b.Config.XfsCompatibility {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_xfsCompatibility",
				Value: "true",
			})
	}
	if b.Config.Fstrim {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_fstrim",
				Value: "true",
			})
	}
	if settings.Settings.XfsRepairIgnore {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_xfsRepairIgnore",
				Value: "true",
			})
	}
	if settings.Settings.WindowsRegistryNetworkConfig {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_windowsRegistryNetworkConfig",
				Value: "true",
			})
	}
	if settings.Settings.WindowsWaitForReboot {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_waitForGuestReboot",
				Value: "true",
			})
	}
	if settings.Settings.SplitVirtCustomize {
		env = append(env,
			core.EnvVar{
				Name:  "V2V_splitVirtCustomize",
				Value: "true",
			})
	}

	env = append(env, core.EnvVar{
		Name:  "LOCAL_MIGRATION",
		Value: strconv.FormatBool(b.Config.LocalMigration),
	})
	env = b.appendDiskEncryptionEnv(env)
	return env, nil
}

// appendDiskEncryptionEnv adds V2V_NBDE_CLEVIS=true when the Conversion
// specifies Clevis disk unlocking. For LUKS passphrase unlocking
// the secret is already mounted at /etc/luks by the ensurer so no extra env
// var is needed.
func (b *Builder) appendDiskEncryptionEnv(env []core.EnvVar) []core.EnvVar {
	if b.Config.DiskEncryption != nil && b.Config.DiskEncryption.Type == api.DiskEncryptionTypeClevis {
		env = append(env, core.EnvVar{Name: "V2V_NBDE_CLEVIS", Value: "true"})
	}
	return env
}

// NetAppShiftDiskPermsInitContainer returns an init container that runs as root,
// stages visible entries in shift_temp_dir, moves that directory into .ntaptrash
// for ONTAP async delete, and sets ownership/permissions on NetApp Shift-migrated
// disk images so that virt-v2v can access them as the QEMU user. Hidden names
// are left in place.
func NetAppShiftDiskPermsInitContainer(mounts []core.VolumeMount, image string) core.Container {
	script := fmt.Sprintf(`
set -e
for m in /mnt/disks/disk*; do
  if [ -f "$m/disk.img" ]; then
    cd "$m"
    mkdir -p shift_temp_dir
    for entry in *; do
      [ -e "$entry" ] || continue
      case "$entry" in
        .*|disk.img|shift_temp_dir) continue ;;
      esac
      mv "$entry" shift_temp_dir/
    done
    mv shift_temp_dir .ntaptrash
    chown %d:%d disk.img
    chmod 660 disk.img
  fi
done
`, qemuUser, qemuGroup)
	runAsNonRoot := false
	var runAsUser int64 = 0
	return core.Container{
		Name:            "netapp-shift-disk-perms",
		Image:           image,
		Command:         []string{"/bin/sh", "-c", script},
		VolumeMounts:    mounts,
		ImagePullPolicy: core.PullIfNotPresent,
		Resources: core.ResourceRequirements{
			Requests: core.ResourceList{
				core.ResourceCPU:    resource.MustParse(settings.Settings.NetAppShiftDiskPermsInitRequestsCpu),
				core.ResourceMemory: resource.MustParse(settings.Settings.NetAppShiftDiskPermsInitRequestsMemory),
			},
			Limits: core.ResourceList{
				core.ResourceCPU:    resource.MustParse(settings.Settings.NetAppShiftDiskPermsInitLimitsCpu),
				core.ResourceMemory: resource.MustParse(settings.Settings.NetAppShiftDiskPermsInitLimitsMemory),
			},
		},
		SecurityContext: &core.SecurityContext{
			RunAsUser:    &runAsUser,
			RunAsNonRoot: &runAsNonRoot,
			Capabilities: &core.Capabilities{
				Add:  []core.Capability{"CHOWN", "DAC_OVERRIDE", "FOWNER"},
				Drop: []core.Capability{"ALL"},
			},
		},
	}
}

// SetKvmOnPodSpec adds the devices.kubevirt.io/kvm resource request/limit
// and the kubevirt.io/schedulable node selector when requestKVM is true.
// This ensures the pod lands on a node with /dev/kvm so the virt-v2v
// appliance uses hardware virtualisation instead of emulation.
func SetKvmOnPodSpec(podSpec *core.PodSpec, requestKVM bool) {
	if !requestKVM {
		return
	}
	if podSpec.NodeSelector == nil {
		podSpec.NodeSelector = make(map[string]string)
	}
	podSpec.NodeSelector["kubevirt.io/schedulable"] = "true"
	container := &podSpec.Containers[0]
	if container.Resources.Limits == nil {
		container.Resources.Limits = make(map[core.ResourceName]resource.Quantity)
	}
	container.Resources.Limits["devices.kubevirt.io/kvm"] = resource.MustParse("1")
	if container.Resources.Requests == nil {
		container.Resources.Requests = make(map[core.ResourceName]resource.Quantity)
	}
	container.Resources.Requests["devices.kubevirt.io/kvm"] = resource.MustParse("1")
}
