package populator_machinery

import (
	"context"
	"fmt"
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic/dynamiclister"
	"k8s.io/client-go/kubernetes/fake"
	corelisters "k8s.io/client-go/listers/core/v1"
	storagelisters "k8s.io/client-go/listers/storage/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/ptr"
)

var (
	xcopyGVR = schema.GroupVersionResource{
		Group:    api.SchemeGroupVersion.Group,
		Version:  "v1beta1",
		Resource: api.VSphereXcopyVolumePopulatorResource,
	}
	xcopyGK = schema.GroupKind{
		Group: api.SchemeGroupVersion.Group,
		Kind:  api.VSphereXcopyVolumePopulatorKind,
	}
)

// makePVC returns a minimal unbound PVC pointing at a VSphereXcopyVolumePopulator.
func makePVC(name, namespace, crName, scName string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			UID:       types.UID("pvc-uid-" + name),
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			StorageClassName: ptr.To(scName),
			VolumeMode:       ptr.To(corev1.PersistentVolumeBlock),
			DataSourceRef: &corev1.TypedObjectReference{
				APIGroup: ptr.To(api.SchemeGroupVersion.Group),
				Kind:     api.VSphereXcopyVolumePopulatorKind,
				Name:     crName,
			},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("1Gi"),
				},
			},
		},
	}
}

// makeCR returns an unstructured VSphereXcopyVolumePopulator with optional sourceHost label and migrationHost spec.
func makeCR(name, namespace, sourceHost, migrationHost string) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   api.SchemeGroupVersion.Group,
		Version: "v1beta1",
		Kind:    api.VSphereXcopyVolumePopulatorKind,
	})
	obj.SetName(name)
	obj.SetNamespace(namespace)

	if sourceHost != "" {
		obj.SetLabels(map[string]string{labelSourceHost: sourceHost})
	}
	if migrationHost != "" {
		_ = unstructured.SetNestedField(obj.Object, migrationHost, "spec", "migrationHost")
	}
	_ = unstructured.SetNestedField(obj.Object, "test-secret", "spec", "secretName")
	return obj
}

// makeRunningPod returns a Running pod with the given sourceHost label, simulating an active populator.
func makeRunningPod(name, namespace, runtimeHost string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels:    map[string]string{labelSourceHost: runtimeHost},
		},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// makeStorageClass returns a CSI storage class (not in-tree, passes checkIntreeStorageClass).
func makeStorageClass(name string) *storagev1.StorageClass {
	return &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: name},
		Provisioner: "csi.example.com",
	}
}

// primeFor returns the provisioned prime claim the controller creates for a
// target PVC, and the volume bound to it.
func primeFor(pvc *corev1.PersistentVolumeClaim) (*corev1.PersistentVolumeClaim, *corev1.PersistentVolume) {
	prime := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "prime-" + string(pvc.UID),
			Namespace: pvc.Namespace,
			UID:       types.UID("prime-uid-" + pvc.Name),
		},
		Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv-" + pvc.Name},
	}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: prime.Spec.VolumeName},
		Spec: corev1.PersistentVolumeSpec{
			ClaimRef: &corev1.ObjectReference{
				Namespace: prime.Namespace,
				Name:      prime.Name,
				UID:       prime.UID,
			},
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				CSI: &corev1.CSIPersistentVolumeSource{
					Driver:           "csi.example.com",
					VolumeHandle:     "handle-" + pvc.Name,
					VolumeAttributes: map[string]string{"backend": "array-1"},
				},
			},
		},
	}
	return prime, pv
}

// buildController wires up a controller whose target PVCs each already have a
// provisioned prime claim and volume, the state the xcopy path waits for
// before it starts a worker.
func buildController(t *testing.T, maxInFlight int, existingPods []*corev1.Pod,
	pvcs []*corev1.PersistentVolumeClaim, crs []*unstructured.Unstructured) (*controller, *fake.Clientset, *record.FakeRecorder) {
	t.Helper()

	claims := append([]*corev1.PersistentVolumeClaim{}, pvcs...)
	var volumes []runtime.Object
	for _, pvc := range pvcs {
		prime, pv := primeFor(pvc)
		claims = append(claims, prime)
		volumes = append(volumes, pv)
	}

	return buildControllerWithClaims(t, maxInFlight, existingPods, claims, volumes, crs)
}

// buildControllerWithClaims wires up a controller with fake listers and a fake
// kubeClient, holding exactly the claims and volumes given. existingPods are
// pre-populated in the pod indexer (simulates in-flight pods).
func buildControllerWithClaims(t *testing.T, maxInFlight int, existingPods []*corev1.Pod,
	claims []*corev1.PersistentVolumeClaim, volumes []runtime.Object, crs []*unstructured.Unstructured) (*controller, *fake.Clientset, *record.FakeRecorder) {
	t.Helper()

	pvcIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, claim := range claims {
		_ = pvcIndexer.Add(claim)
	}

	podIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, pod := range existingPods {
		_ = podIndexer.Add(pod)
	}

	scIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})
	_ = scIndexer.Add(makeStorageClass("test-sc"))

	crIndexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	for _, cr := range crs {
		_ = crIndexer.Add(cr)
	}

	fakeClient := fake.NewSimpleClientset(volumes...)
	fakeRecorder := record.NewFakeRecorder(20)
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[string]())

	c := &controller{
		populatedFromAnno: "forklift.konveyor.io/populated-from",
		kubeClient:        fakeClient,
		imageName:         "test-image",
		devicePath:        "/dev/block",
		mountPath:         "/mnt/data",
		pvcLister:         corelisters.NewPersistentVolumeClaimLister(pvcIndexer),
		pvLister:          corelisters.NewPersistentVolumeLister(cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{})),
		podLister:         corelisters.NewPodLister(podIndexer),
		scLister:          storagelisters.NewStorageClassLister(scIndexer),
		unstLister:        dynamiclister.New(crIndexer, xcopyGVR),
		notifyMap:         make(map[string]*stringSet),
		cleanupMap:        make(map[string]*stringSet),
		workqueue:         q,
		gk:                xcopyGK,
		metrics:           initMetrics(),
		recorder:          fakeRecorder,
		maxInFlight:       maxInFlight,
		populatorArgs: func(_ bool, _ *unstructured.Unstructured, _ corev1.PersistentVolumeClaim) ([]string, error) {
			return []string{"--cr-namespace=test-ns", "--secret-name=test-secret"}, nil
		},
	}
	return c, fakeClient, fakeRecorder
}

// isThrottled returns true if syncPvc emitted a PopulatorThrottled event (synchronous, no sleep needed).
func isThrottled(recorder *record.FakeRecorder) bool {
	select {
	case event := <-recorder.Events:
		return strings.Contains(event, "PopulatorThrottled")
	default:
		return false
	}
}

func createdPod(fakeClient *fake.Clientset) *corev1.Pod {
	for _, action := range fakeClient.Actions() {
		if action.GetVerb() == "create" && action.GetResource().Resource == "pods" {
			obj := action.(interface{ GetObject() runtime.Object }).GetObject()
			return obj.(*corev1.Pod)
		}
	}
	return nil
}

// createdClaim returns the PVC created via the fake kubeClient, or nil if none was created.
func createdClaim(fakeClient *fake.Clientset) *corev1.PersistentVolumeClaim {
	for _, action := range fakeClient.Actions() {
		if action.GetVerb() == "create" && action.GetResource().Resource == "persistentvolumeclaims" {
			obj := action.(interface{ GetObject() runtime.Object }).GetObject()
			return obj.(*corev1.PersistentVolumeClaim)
		}
	}
	return nil
}

// createdPodLabels returns the labels of the pod created via the fake kubeClient, or nil if none was created.
func createdPodLabels(fakeClient *fake.Clientset) map[string]string {
	pod := createdPod(fakeClient)
	if pod == nil {
		return nil
	}
	return pod.Labels
}

// ── Test cases ──────────────────────────────────────────────────────────────

// 1.1 No dedicated hosts — throttle fires when maxInFlight reached on source host.
func TestThrottle_NoMigrationHost_SingleSourceHost_Throttled(t *testing.T) {
	const host = "host-A"
	existingPod := makeRunningPod("pod-existing", "test-ns", host)
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", host, "" /* no migrationHost */)

	c, _, recorder := buildController(t, 1, []*corev1.Pod{existingPod}, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !isThrottled(recorder) {
		t.Error("expected PVC to be throttled on source host")
	}
}

// 1.2 No dedicated hosts — two independent source hosts don't throttle each other.
func TestThrottle_NoMigrationHost_TwoSourceHosts_Independent(t *testing.T) {
	podOnA := makeRunningPod("pod-A", "test-ns", "host-A")
	pvc := makePVC("pvc-B", "test-ns", "cr-B", "test-sc")
	cr := makeCR("cr-B", "test-ns", "host-B", "")

	c, fakeClient, recorder := buildController(t, 1, []*corev1.Pod{podOnA}, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-B", "test-ns", "pvc-B")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if isThrottled(recorder) {
		t.Error("expected PVC on host-B NOT to be throttled (host-A is full, host-B is free)")
	}
	if labels := createdPodLabels(fakeClient); labels == nil {
		t.Error("expected a pod to be created for host-B")
	}
}

// 2.1 Dedicated host (1 host) — throttle keys on migrationHost, not sourceHost.
func TestThrottle_MigrationHost_ThrottlesOnMigrationHost(t *testing.T) {
	podOnDedicated := makeRunningPod("pod-dedicated", "test-ns", "dedicated-host")
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "dedicated-host")

	c, _, recorder := buildController(t, 1, []*corev1.Pod{podOnDedicated}, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !isThrottled(recorder) {
		t.Error("expected PVC to be throttled on dedicated-host")
	}
}

// 2.2 Dedicated host (1 host) — created pod's sourceHost label is overwritten with migrationHost.
func TestThrottle_MigrationHost_PodLabel(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "dedicated-host")

	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	labels := createdPodLabels(fakeClient)
	if labels == nil {
		t.Fatal("expected pod to be created")
	}
	if labels[labelSourceHost] != "dedicated-host" {
		t.Errorf("expected sourceHost label = %q, got %q", "dedicated-host", labels[labelSourceHost])
	}
}

// 3.1 Dedicated hosts (2 hosts) — throttle keys on the correct migrationHost per CR.
func TestThrottle_TwoDedicatedHosts_ThrottleIndependent(t *testing.T) {
	podOnHost1 := makeRunningPod("pod-h1", "test-ns", "dedicated-host1")
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "dedicated-host2")

	c, fakeClient, recorder := buildController(t, 1, []*corev1.Pod{podOnHost1}, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if isThrottled(recorder) {
		t.Error("expected PVC targeting dedicated-host2 NOT to be throttled (only host1 is full)")
	}
	if labels := createdPodLabels(fakeClient); labels == nil {
		t.Error("expected pod to be created")
	}
}

// 3.2 Dedicated hosts (2 hosts) — pod's sourceHost label is overwritten per assigned dedicated host.
func TestThrottle_TwoDedicatedHosts_PodLabel(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "dedicated-host2")

	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	labels := createdPodLabels(fakeClient)
	if labels == nil {
		t.Fatal("expected pod to be created")
	}
	if labels[labelSourceHost] != "dedicated-host2" {
		t.Errorf("expected sourceHost label = %q, got %q", "dedicated-host2", labels[labelSourceHost])
	}
}

// 4.1 Mixed — CR with migrationHost throttles on migrationHost, not sourceHost.
func TestThrottle_Mixed_WithMigrationHost_ThrottlesOnMigrationHost(t *testing.T) {
	podOnDedicated := makeRunningPod("pod-dedicated", "test-ns", "dedicated-host")
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host-free", "dedicated-host")

	c, _, recorder := buildController(t, 1, []*corev1.Pod{podOnDedicated}, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !isThrottled(recorder) {
		t.Error("expected throttle on dedicated-host even though sourceHost is free")
	}
}

// 4.2 Mixed — CR without migrationHost throttles on sourceHost (no regression).
func TestThrottle_Mixed_WithoutMigrationHost_ThrottlesOnSourceHost(t *testing.T) {
	podOnSource := makeRunningPod("pod-source", "test-ns", "source-host")
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "" /* no migrationHost */)

	c, _, recorder := buildController(t, 1, []*corev1.Pod{podOnSource}, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !isThrottled(recorder) {
		t.Error("expected throttle on sourceHost when no migrationHost configured")
	}
}

func TestXcopyPriorityClassName_PopulatesPodSpec(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	_ = unstructured.SetNestedField(cr.Object, "xcopy-migration", "spec", "priorityClassName")
	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	pod := createdPod(fakeClient)
	if pod == nil {
		t.Fatal("expected pod to be created")
	}
	if pod.Spec.PriorityClassName != "xcopy-migration" {
		t.Errorf("expected priorityClassName %q, got %q", "xcopy-migration", pod.Spec.PriorityClassName)
	}
}

func TestXcopyPriorityClassName_OmittedLeavesPodSpecUnset(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	pod := createdPod(fakeClient)
	if pod == nil {
		t.Fatal("expected pod to be created")
	}
	if pod.Spec.PriorityClassName != "" {
		t.Errorf("expected priorityClassName to be unset, got %q", pod.Spec.PriorityClassName)
	}
}

func TestXcopyPriorityClassName_IgnoredByOtherPopulators(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	pvc.Spec.DataSourceRef.Kind = "OvirtVolumePopulator"
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	_ = unstructured.SetNestedField(cr.Object, "xcopy-migration", "spec", "priorityClassName")
	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})
	c.gk.Kind = "OvirtVolumePopulator"

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	pod := createdPod(fakeClient)
	if pod == nil {
		t.Fatal("expected pod to be created")
	}
	if pod.Spec.PriorityClassName != "" {
		t.Errorf("expected other populator priorityClassName to be unset, got %q", pod.Spec.PriorityClassName)
	}
}

// PodVolumeHook volumes and mounts are appended to the created pod, both for
// filesystem and raw-block target PVCs.
func TestPodVolumeHook_AttachesVolumes(t *testing.T) {
	for _, rawBlock := range []bool{true, false} {
		volumeMode := corev1.PersistentVolumeFilesystem
		if rawBlock {
			volumeMode = corev1.PersistentVolumeBlock
		}
		pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
		pvc.Spec.VolumeMode = ptr.To(volumeMode)
		cr := makeCR("cr-1", "test-ns", "source-host", "")
		c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})
		c.podVolumes = func(_ *unstructured.Unstructured) ([]corev1.Volume, []corev1.VolumeMount, error) {
			vol := corev1.Volume{
				Name: "nfs-source",
				VolumeSource: corev1.VolumeSource{
					NFS: &corev1.NFSVolumeSource{Server: "10.0.0.1", Path: "/export", ReadOnly: true},
				},
			}
			return []corev1.Volume{vol}, []corev1.VolumeMount{{Name: "nfs-source", MountPath: "/source", ReadOnly: true}}, nil
		}

		if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		pod := createdPod(fakeClient)
		if pod == nil {
			t.Fatal("expected pod to be created")
		}

		var foundVol, foundMount bool
		for _, v := range pod.Spec.Volumes {
			if v.Name == "nfs-source" && v.NFS != nil && v.NFS.Server == "10.0.0.1" {
				foundVol = true
			}
		}
		for _, m := range pod.Spec.Containers[0].VolumeMounts {
			if m.Name == "nfs-source" && m.MountPath == "/source" {
				foundMount = true
			}
		}
		if !foundVol {
			t.Errorf("rawBlock=%v: expected nfs-source volume on pod", rawBlock)
		}
		if !foundMount {
			t.Errorf("rawBlock=%v: expected /source volume mount on container", rawBlock)
		}
		// The target volume must survive the append.
		if pod.Spec.Volumes[0].Name != "target" {
			t.Errorf("rawBlock=%v: expected target volume first, got %q", rawBlock, pod.Spec.Volumes[0].Name)
		}
	}
}

// A failing PodVolumeHook surfaces as a sync error and no pod is created.
func TestPodVolumeHook_ErrorPreventsPodCreation(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})
	c.podVolumes = func(_ *unstructured.Unstructured) ([]corev1.Volume, []corev1.VolumeMount, error) {
		return nil, nil, fmt.Errorf("no NFS endpoint")
	}

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err == nil {
		t.Fatal("expected error from failing pod volume hook")
	}
	if pod := createdPod(fakeClient); pod != nil {
		t.Error("expected no pod to be created when the volume hook fails")
	}
}

// The xcopy worker is told which volume to copy onto, so that it needs no
// permission to read PersistentVolumes itself.
func TestXcopyWorkerReceivesTargetVolume(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	pod := createdPod(fakeClient)
	if pod == nil {
		t.Fatal("expected pod to be created")
	}
	args := strings.Join(pod.Spec.Containers[0].Args, " ")
	for _, want := range []string{
		"--pv-name=pv-pvc-1",
		"--pv-volume-handle=handle-pvc-1",
		`--pv-volume-attributes={"backend":"array-1"}`,
	} {
		if !strings.Contains(args, want) {
			t.Errorf("expected worker args to contain %q, got %q", want, args)
		}
	}
}

// Until the prime claim is provisioned the controller has no volume to hand
// the worker, so it creates the claim and waits instead of starting a pod.
func TestXcopyWaitsForPrimeVolume(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	// Only the target claim exists, so no prime claim has been created yet.
	c, fakeClient, _ := buildControllerWithClaims(
		t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, nil, []*unstructured.Unstructured{cr})

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pod := createdPod(fakeClient); pod != nil {
		t.Error("expected no worker before the prime claim is provisioned")
	}
	if createdClaim(fakeClient) == nil {
		t.Error("expected the prime claim to be created")
	}
}

// A volume bound to some other claim is never handed to a worker.
func TestXcopyRejectsVolumeBoundElsewhere(t *testing.T) {
	pvc := makePVC("pvc-1", "test-ns", "cr-1", "test-sc")
	cr := makeCR("cr-1", "test-ns", "source-host", "")
	c, fakeClient, _ := buildController(t, 10, nil, []*corev1.PersistentVolumeClaim{pvc}, []*unstructured.Unstructured{cr})

	_, pv := primeFor(pvc)
	pv.Spec.ClaimRef.UID = types.UID("someone-else")
	if err := fakeClient.Tracker().Update(
		corev1.SchemeGroupVersion.WithResource("persistentvolumes"), pv, ""); err != nil {
		t.Fatalf("seed volume: %v", err)
	}

	if err := c.syncPvc(context.Background(), "test-ns/pvc-1", "test-ns", "pvc-1"); err == nil {
		t.Fatal("expected a volume bound to another claim to be rejected")
	}
	if pod := createdPod(fakeClient); pod != nil {
		t.Error("expected no worker for a volume bound to another claim")
	}
}

// Every populator kind the populator-controller registers must have a
// populatorToResource entry, or updateProgress panics on a nil map value
// (regression: NutanixNfsVolumePopulator was missing and crash-looped the
// controller as soon as a populate pod's metrics endpoint answered).
func TestPopulatorToResource_CoversAllKinds(t *testing.T) {
	kinds := []string{
		"OvirtVolumePopulator",
		"OpenstackVolumePopulator",
		api.VSphereXcopyVolumePopulatorKind,
		api.NutanixNfsVolumePopulatorKind,
	}
	for _, kind := range kinds {
		pr, ok := populatorToResource[kind]
		if !ok || pr == nil {
			t.Errorf("populatorToResource has no entry for kind %q", kind)
			continue
		}
		if pr.resource == "" {
			t.Errorf("populatorToResource[%q] has empty resource", kind)
		}
	}
}
