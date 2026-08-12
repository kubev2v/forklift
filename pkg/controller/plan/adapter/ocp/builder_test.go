package ocp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"testing"
	"time"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/settings"
	"github.com/kubev2v/forklift/pkg/templateutil"
	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	cnv "kubevirt.io/api/core/v1"
	export "kubevirt.io/api/export/v1beta1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestGetPVCNameTemplate_UniversalDefault(t *testing.T) {
	plan := &api.Plan{}

	template := planbase.GetPVCNameTemplate(plan, "vm1-id")
	expected := planbase.DefaultPVCNameTemplate
	if template != expected {
		t.Errorf("expected universal default template %q, got %q", expected, template)
	}
}

func TestGetPVCNameTemplate_OCPDefault(t *testing.T) {
	ocpType := api.OpenShift
	plan := &api.Plan{}
	plan.Provider.Source = &api.Provider{
		Spec: api.ProviderSpec{Type: &ocpType},
	}
	template := planbase.GetPVCNameTemplate(plan, "vm1-id")
	if template != planbase.DefaultOCPPVCNameTemplate {
		t.Errorf("expected OCP default template %q, got %q", planbase.DefaultOCPPVCNameTemplate, template)
	}
}

func TestGetPVCNameTemplate_PlanLevelTemplate(t *testing.T) {
	plan := &api.Plan{
		Spec: api.PlanSpec{
			PVCNameTemplate: "migrated-{{.DiskIndex}}",
		},
	}

	template := planbase.GetPVCNameTemplate(plan, "vm1-id")
	if template != "migrated-{{.DiskIndex}}" {
		t.Errorf("expected plan-level template, got %q", template)
	}
}

func TestGetPVCNameTemplate_VMLevelOverridesPlan(t *testing.T) {
	plan := &api.Plan{
		Spec: api.PlanSpec{
			PVCNameTemplate: "plan-level-{{.DiskIndex}}",
			VMs: []planapi.VM{
				{
					Ref:             ref.Ref{ID: "vm1-id", Name: "vm1"},
					PVCNameTemplate: "vm-level-{{.DiskIndex}}",
				},
			},
		},
	}

	template := planbase.GetPVCNameTemplate(plan, "vm1-id")
	if template != "vm-level-{{.DiskIndex}}" {
		t.Errorf("expected VM-level template to override plan-level, got %q", template)
	}
}

func TestGetPVCNameTemplate_VMLevelOnlyForMatchingVM(t *testing.T) {
	plan := &api.Plan{
		Spec: api.PlanSpec{
			PVCNameTemplate: "plan-{{.DiskIndex}}",
			VMs: []planapi.VM{
				{
					Ref:             ref.Ref{ID: "vm1-id", Name: "vm1"},
					PVCNameTemplate: "custom-{{.DiskIndex}}",
				},
				{
					Ref: ref.Ref{ID: "vm2-id", Name: "vm2"},
				},
			},
		},
	}

	if tmpl := planbase.GetPVCNameTemplate(plan, "vm1-id"); tmpl != "custom-{{.DiskIndex}}" {
		t.Errorf("expected VM-level template for vm1, got %q", tmpl)
	}
	if tmpl := planbase.GetPVCNameTemplate(plan, "vm2-id"); tmpl != "plan-{{.DiskIndex}}" {
		t.Errorf("expected plan-level template for vm2, got %q", tmpl)
	}
}

func TestExecuteTemplate_OCPTemplateData(t *testing.T) {
	data := &api.PVCNameTemplateData{
		VmName:             "source-vm",
		TargetVmName:       "target-vm",
		PlanName:           "my-plan",
		DiskIndex:          0,
		VmId:               "vm-12345",
		SourcePVCName:      "my-pvc",
		SourcePVCNamespace: "src-ns",
	}

	tests := []struct {
		name     string
		template string
		expected string
	}{
		{
			name:     "source pvc name template",
			template: "{{.SourcePVCName}}",
			expected: "my-pvc",
		},
		{
			name:     "target vm with disk index",
			template: "{{.TargetVmName}}-disk-{{.DiskIndex}}",
			expected: "target-vm-disk-0",
		},
		{
			name:     "plan name prefix",
			template: "{{.PlanName}}-{{.SourcePVCName}}",
			expected: "my-plan-my-pvc",
		},
		{
			name:     "VmId variable",
			template: "{{.PlanName}}-{{.VmId}}",
			expected: "my-plan-vm-12345",
		},
		{
			name:     "universal default template",
			template: "{{trunc 15 .PlanName}}-{{trunc 15 .TargetVmName}}-disk-{{.DiskIndex}}",
			expected: "my-plan-target-vm-disk-0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := templateutil.ExecuteTemplate(tc.template, data)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if result != tc.expected {
				t.Errorf("expected %q, got %q", tc.expected, result)
			}
		})
	}
}

func TestDataVolumes_PVCNameTemplate(t *testing.T) {
	const (
		ns      = "src-ns"
		vmName  = "test-vm"
		pvcName = "source-pvc"
		scName  = "source-sc"
	)

	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	_ = export.AddToScheme(scheme)
	_ = cdi.AddToScheme(scheme)

	ocpType := api.OpenShift
	newBuilder := func(objs ...runtime.Object) *Builder {
		srcClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build()
		dstClient := fake.NewClientBuilder().WithScheme(scheme).Build()
		plan := &api.Plan{
			ObjectMeta: metav1.ObjectMeta{Name: "test-plan"},
			Spec: api.PlanSpec{
				TargetNamespace: "target-ns",
			},
		}
		plan.Provider.Source = &api.Provider{
			Spec: api.ProviderSpec{Type: &ocpType},
		}
		return &Builder{
			Context: &plancontext.Context{
				Plan: plan,
				Map: struct {
					Network *api.NetworkMap
					Storage *api.StorageMap
				}{
					Storage: &api.StorageMap{
						Spec: api.StorageMapSpec{
							Map: []api.StoragePair{{
								Source:      ref.Ref{Name: scName},
								Destination: api.DestinationStorage{StorageClass: "dest-sc"},
							}},
						},
					},
				},
				Destination: plancontext.Destination{Client: dstClient},
				Log:         logging.WithName("ocp-builder-test"),
			},
			sourceClient: srcClient,
		}
	}

	storageClass := scName
	makePVC := func(name string) *core.PersistentVolumeClaim {
		return &core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: core.PersistentVolumeClaimSpec{
				StorageClassName: &storageClass,
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{core.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		}
	}
	makeExport := func(volumeName string) *export.VirtualMachineExport {
		return &export.VirtualMachineExport{
			ObjectMeta: metav1.ObjectMeta{Name: vmName, Namespace: ns},
			Status: &export.VirtualMachineExportStatus{
				Links: &export.VirtualMachineExportLinks{
					External: &export.VirtualMachineExportLink{
						Cert: "",
						Volumes: []export.VirtualMachineExportVolume{{
							Name: volumeName,
							Formats: []export.VirtualMachineExportVolumeFormat{
								{Format: export.KubeVirtGz, Url: "https://export.example/disk.gz"},
							},
						}},
					},
				},
			},
		}
	}
	dvTemplate := &cdi.DataVolume{
		ObjectMeta: metav1.ObjectMeta{Namespace: "target-ns", Annotations: map[string]string{}},
	}
	secret := &core.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret"}}
	configMap := &core.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cm"}}
	vmRef := ref.Ref{ID: "vm-1", Name: vmName, Namespace: ns}

	t.Run("default uses exact source PVC name", func(t *testing.T) {
		builder := newBuilder(makeExport(pvcName), makePVC(pvcName))
		dvs, err := builder.DataVolumes(vmRef, secret, configMap, dvTemplate.DeepCopy(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dvs) != 1 {
			t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
		}
		if dvs[0].Name != pvcName {
			t.Errorf("expected Name %q, got Name=%q GenerateName=%q", pvcName, dvs[0].Name, dvs[0].GenerateName)
		}
		if dvs[0].GenerateName != "" {
			t.Errorf("expected empty GenerateName for OCP default, got %q", dvs[0].GenerateName)
		}
	})

	t.Run("explicit non-OCP template uses generateName", func(t *testing.T) {
		builder := newBuilder(makeExport(pvcName), makePVC(pvcName))
		builder.Plan.Spec.PVCNameTemplate = planbase.DefaultPVCNameTemplate
		builder.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(true)
		dvs, err := builder.DataVolumes(vmRef, secret, configMap, dvTemplate.DeepCopy(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dvs) != 1 {
			t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
		}
		want := "test-plan-test-vm-disk-0-"
		if dvs[0].GenerateName != want {
			t.Errorf("expected GenerateName %q, got Name=%q GenerateName=%q", want, dvs[0].Name, dvs[0].GenerateName)
		}
	})

	t.Run("setPVCNameFromTemplate with trunc template", func(t *testing.T) {
		builder := newBuilder()
		objectMeta := &metav1.ObjectMeta{}
		err := builder.setPVCNameFromTemplate(objectMeta, vmRef, &core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pvcName, Namespace: ns},
		}, 0, planbase.DefaultPVCNameTemplate, true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := "test-plan-test-vm-disk-0-"
		if objectMeta.GenerateName != want {
			t.Errorf("expected GenerateName %q, got %q", want, objectMeta.GenerateName)
		}
	})

	t.Run("plan template overrides OCP default", func(t *testing.T) {
		builder := newBuilder(makeExport(pvcName), makePVC(pvcName))
		builder.Plan.Spec.PVCNameTemplate = "custom-{{.DiskIndex}}"
		builder.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
		dvs, err := builder.DataVolumes(vmRef, secret, configMap, dvTemplate.DeepCopy(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dvs) != 1 {
			t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
		}
		if dvs[0].Name != "custom-0" {
			t.Errorf("expected Name %q, got Name=%q GenerateName=%q", "custom-0", dvs[0].Name, dvs[0].GenerateName)
		}
	})

	t.Run("OCP global template overrides OCP default", func(t *testing.T) {
		prev := settings.Settings.OCPPVCNameTemplate
		settings.Settings.OCPPVCNameTemplate = "ocpglob-{{.DiskIndex}}"
		t.Cleanup(func() { settings.Settings.OCPPVCNameTemplate = prev })

		builder := newBuilder(makeExport(pvcName), makePVC(pvcName))
		builder.Plan.Spec.PVCNameTemplateUseGenerateName = ptr.To(false)
		dvs, err := builder.DataVolumes(vmRef, secret, configMap, dvTemplate.DeepCopy(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dvs) != 1 {
			t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
		}
		if dvs[0].Name != "ocpglob-0" {
			t.Errorf("expected Name %q, got Name=%q GenerateName=%q", "ocpglob-0", dvs[0].Name, dvs[0].GenerateName)
		}
	})

	t.Run("block PVC with capacity larger than request uses capacity (MTV-7343)", func(t *testing.T) {
		blockMode := core.PersistentVolumeBlock
		pvc := makePVC(pvcName)
		pvc.Spec.VolumeMode = &blockMode
		pvc.Spec.Resources.Requests[core.ResourceStorage] = resource.MustParse("111.1Gi")
		pvc.Status.Capacity = core.ResourceList{core.ResourceStorage: resource.MustParse("112Gi")}

		builder := newBuilder(makeExport(pvcName), pvc)
		dvs, err := builder.DataVolumes(vmRef, secret, configMap, dvTemplate.DeepCopy(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dvs) != 1 {
			t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
		}
		got := dvs[0].Spec.Storage.Resources.Requests[core.ResourceStorage]
		if got.Cmp(resource.MustParse("112Gi")) != 0 {
			t.Errorf("expected target size 112Gi (source capacity), got %s", got.String())
		}
	})

	t.Run("filesystem PVC uses the requested size", func(t *testing.T) {
		pvc := makePVC(pvcName)
		pvc.Status.Capacity = core.ResourceList{core.ResourceStorage: resource.MustParse("112Gi")}

		builder := newBuilder(makeExport(pvcName), pvc)
		dvs, err := builder.DataVolumes(vmRef, secret, configMap, dvTemplate.DeepCopy(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(dvs) != 1 {
			t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
		}
		got := dvs[0].Spec.Storage.Resources.Requests[core.ResourceStorage]
		if got.Cmp(resource.MustParse("1Gi")) != 0 {
			t.Errorf("expected target size 1Gi (source request), got %s", got.String())
		}
	})

}

func TestRequestSize(t *testing.T) {
	block := core.PersistentVolumeBlock
	filesystem := core.PersistentVolumeFilesystem
	overhead := int64(1 << 30) // 1Gi

	prev := settings.Settings.BlockOverhead
	settings.Settings.BlockOverhead = overhead
	defer func() { settings.Settings.BlockOverhead = prev }()

	makePVC := func(mode *core.PersistentVolumeMode, request, capacity string) *core.PersistentVolumeClaim {
		pvc := &core.PersistentVolumeClaim{
			Spec: core.PersistentVolumeClaimSpec{
				VolumeMode: mode,
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{
						core.ResourceStorage: resource.MustParse(request),
					},
				},
			},
		}
		if capacity != "" {
			pvc.Status.Capacity = core.ResourceList{
				core.ResourceStorage: resource.MustParse(capacity),
			}
		}
		return pvc
	}

	tests := []struct {
		name     string
		pvc      *core.PersistentVolumeClaim
		destMode *core.PersistentVolumeMode
		want     resource.Quantity
	}{
		{
			name:     "block to block uses capacity plus BLOCK_OVERHEAD",
			pvc:      makePVC(&block, "10Gi", "49Gi"),
			destMode: &block,
			want:     *resource.NewQuantity(49<<30+overhead, resource.BinarySI),
		},
		{
			name:     "filesystem to block uses request plus BLOCK_OVERHEAD",
			pvc:      makePVC(&filesystem, "10Gi", "49Gi"),
			destMode: &block,
			want:     *resource.NewQuantity(10<<30+overhead, resource.BinarySI),
		},
		{
			name:     "block to filesystem uses capacity without BLOCK_OVERHEAD",
			pvc:      makePVC(&block, "10Gi", "49Gi"),
			destMode: &filesystem,
			want:     resource.MustParse("49Gi"),
		},
		{
			name:     "filesystem to filesystem uses request without overhead",
			pvc:      makePVC(&filesystem, "10Gi", "49Gi"),
			destMode: &filesystem,
			want:     resource.MustParse("10Gi"),
		},
		{
			name:     "block source missing capacity falls back to request plus BLOCK_OVERHEAD",
			pvc:      makePVC(&block, "10Gi", ""),
			destMode: &block,
			want:     *resource.NewQuantity(10<<30+overhead, resource.BinarySI),
		},
		{
			name:     "unset dest mode falls back to source block mode and applies BLOCK_OVERHEAD",
			pvc:      makePVC(&block, "10Gi", "49Gi"),
			destMode: nil,
			want:     *resource.NewQuantity(49<<30+overhead, resource.BinarySI),
		},
		{
			name:     "unset dest mode with filesystem source skips BLOCK_OVERHEAD",
			pvc:      makePVC(&filesystem, "10Gi", "49Gi"),
			destMode: nil,
			want:     resource.MustParse("10Gi"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RequestSize(tc.pvc, tc.destMode)
			if got.Cmp(tc.want) != 0 {
				t.Errorf("got %s want %s", got.String(), tc.want.String())
			}
		})
	}
}

func TestTlsCertForExport(t *testing.T) {
	caPEM, serverCert, _ := newTestTLSCredentials(t)
	listener := startTestTLSServer(t, serverCert)
	exportURL := "https://" + listener.Addr().String()

	t.Run("empty cert", func(t *testing.T) {
		got, err := tlsCertForExport(exportURL, "")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "" {
			t.Fatalf("expected empty cert, got %q", got)
		}
	})

	t.Run("matching CA", func(t *testing.T) {
		got, err := tlsCertForExport(exportURL, string(caPEM))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != string(caPEM) {
			t.Fatalf("expected provided CA, got %q", got)
		}
	})

	t.Run("missing export URL", func(t *testing.T) {
		_, err := tlsCertForExport("", string(caPEM))
		if err == nil {
			t.Fatal("expected error for missing export URL")
		}
	})

	t.Run("wrong CA when system also untrusted", func(t *testing.T) {
		wrongCAPEM, _, _ := newTestTLSCredentials(t)
		_, err := tlsCertForExport(exportURL, string(wrongCAPEM))
		if err == nil {
			t.Fatal("expected error when neither VMExport cert nor system CA verifies")
		}
	})
}

func TestCreateDataVolumeSpec_OmitsCertConfigMap(t *testing.T) {
	spec := createDataVolumeSpec(resource.MustParse("1Gi"), api.DestinationStorage{StorageClass: "sc"}, "https://example/disk", "", "secret", cdi.DataVolumeKubeVirt, nil)
	if spec.Source.HTTP.CertConfigMap != "" {
		t.Fatalf("expected empty CertConfigMap, got %q", spec.Source.HTTP.CertConfigMap)
	}

	spec = createDataVolumeSpec(resource.MustParse("1Gi"), api.DestinationStorage{StorageClass: "sc"}, "https://example/disk", "ca-cm", "secret", cdi.DataVolumeKubeVirt, nil)
	if spec.Source.HTTP.CertConfigMap != "ca-cm" {
		t.Fatalf("expected CertConfigMap ca-cm, got %q", spec.Source.HTTP.CertConfigMap)
	}
}

func TestSanitizeDataVolumeTemplates(t *testing.T) {
	const ns = "src-ns"
	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	_ = cdi.AddToScheme(scheme)

	newBuilder := func(objs ...runtime.Object) *Builder {
		return &Builder{
			Context: &plancontext.Context{
				Log: logging.WithName("ocp-builder-sanitize-test"),
			},
			sourceClient: fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(objs...).Build(),
		}
	}

	httpSource := &cdi.DataVolumeSource{
		HTTP: &cdi.DataVolumeSourceHTTP{URL: "https://export.example/disk.gz"},
	}

	t.Run("renames template and volume to destination PVC", func(t *testing.T) {
		sourceVm := &cnv.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: ns},
			Spec: cnv.VirtualMachineSpec{
				Template: &cnv.VirtualMachineInstanceTemplateSpec{
					Spec: cnv.VirtualMachineInstanceSpec{
						Volumes: []cnv.Volume{{
							Name: "disk0",
							VolumeSource: cnv.VolumeSource{
								DataVolume: &cnv.DataVolumeSource{Name: "old-dv"},
							},
						}},
					},
				},
			},
		}
		object := &cnv.VirtualMachineSpec{
			Template: sourceVm.Spec.Template.DeepCopy(),
			DataVolumeTemplates: []cnv.DataVolumeTemplateSpec{{
				ObjectMeta: metav1.ObjectMeta{Name: "old-dv", Namespace: ns, GenerateName: "old-dv-"},
				Spec: cdi.DataVolumeSpec{
					Source:  httpSource.DeepCopy(),
					Storage: &cdi.StorageSpec{},
				},
			}},
		}
		destPVC := &core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name: "dest-pvc",
				Annotations: map[string]string{
					planbase.AnnDiskSource: ns + "/old-dv",
				},
			},
		}

		newBuilder().sanitizeDataVolumeTemplates(sourceVm, object.DataVolumeTemplates, object, []*core.PersistentVolumeClaim{destPVC})

		tmpl := object.DataVolumeTemplates[0]
		if tmpl.Name != "dest-pvc" {
			t.Fatalf("expected template name dest-pvc, got %q", tmpl.Name)
		}
		if tmpl.GenerateName != "" {
			t.Fatalf("expected GenerateName cleared, got %q", tmpl.GenerateName)
		}
		if tmpl.Namespace != "" {
			t.Fatalf("expected empty namespace, got %q", tmpl.Namespace)
		}
		if tmpl.Spec.Source != nil {
			t.Fatalf("expected source cleared, got %#v", tmpl.Spec.Source)
		}
		ds := tmpl.Spec.Storage.DataSource
		if ds == nil || ds.Name != "dest-pvc" || ds.Kind != "PersistentVolumeClaim" {
			t.Fatalf("expected Storage.DataSource PVC dest-pvc, got %#v", ds)
		}
		if ds.APIGroup == nil || *ds.APIGroup != "" {
			t.Fatalf("expected empty apiGroup, got %#v", ds.APIGroup)
		}
		if object.Template.Spec.Volumes[0].DataVolume.Name != "dest-pvc" {
			t.Fatalf("expected volume DataVolume name dest-pvc, got %q", object.Template.Spec.Volumes[0].DataVolume.Name)
		}
	})

	t.Run("resolves source PVC via DataVolume ClaimName", func(t *testing.T) {
		sourceDV := &cdi.DataVolume{
			ObjectMeta: metav1.ObjectMeta{Name: "my-dv", Namespace: ns},
			Status:     cdi.DataVolumeStatus{ClaimName: "actual-pvc"},
		}
		sourceVm := &cnv.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: ns},
			Spec: cnv.VirtualMachineSpec{
				Template: &cnv.VirtualMachineInstanceTemplateSpec{
					Spec: cnv.VirtualMachineInstanceSpec{
						Volumes: []cnv.Volume{{
							Name: "disk0",
							VolumeSource: cnv.VolumeSource{
								DataVolume: &cnv.DataVolumeSource{Name: "my-dv"},
							},
						}},
					},
				},
			},
		}
		object := &cnv.VirtualMachineSpec{
			Template: sourceVm.Spec.Template.DeepCopy(),
			DataVolumeTemplates: []cnv.DataVolumeTemplateSpec{{
				ObjectMeta: metav1.ObjectMeta{Name: "my-dv"},
				Spec: cdi.DataVolumeSpec{
					Source: httpSource.DeepCopy(),
					PVC:    &core.PersistentVolumeClaimSpec{},
				},
			}},
		}
		destPVC := &core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{
				Name: "dest-from-claim",
				Annotations: map[string]string{
					planbase.AnnDiskSource: ns + "/actual-pvc",
				},
			},
		}

		newBuilder(sourceDV).sanitizeDataVolumeTemplates(sourceVm, object.DataVolumeTemplates, object, []*core.PersistentVolumeClaim{destPVC})

		tmpl := object.DataVolumeTemplates[0]
		if tmpl.Name != "dest-from-claim" {
			t.Fatalf("expected template name dest-from-claim, got %q", tmpl.Name)
		}
		ds := tmpl.Spec.PVC.DataSource
		if ds == nil || ds.Name != "dest-from-claim" {
			t.Fatalf("expected PVC.DataSource dest-from-claim, got %#v", ds)
		}
		if object.Template.Spec.Volumes[0].DataVolume.Name != "dest-from-claim" {
			t.Fatalf("expected volume renamed to dest-from-claim, got %q", object.Template.Spec.Volumes[0].DataVolume.Name)
		}
	})

	t.Run("clears GenerateName when no matching volume", func(t *testing.T) {
		sourceVm := &cnv.VirtualMachine{
			ObjectMeta: metav1.ObjectMeta{Name: "test-vm", Namespace: ns},
			Spec: cnv.VirtualMachineSpec{
				Template: &cnv.VirtualMachineInstanceTemplateSpec{
					Spec: cnv.VirtualMachineInstanceSpec{},
				},
			},
		}
		object := &cnv.VirtualMachineSpec{
			Template: sourceVm.Spec.Template.DeepCopy(),
			DataVolumeTemplates: []cnv.DataVolumeTemplateSpec{{
				ObjectMeta: metav1.ObjectMeta{Name: "orphan-dv", GenerateName: "orphan-"},
				Spec: cdi.DataVolumeSpec{
					Source:  httpSource.DeepCopy(),
					Storage: &cdi.StorageSpec{},
				},
			}},
		}

		newBuilder().sanitizeDataVolumeTemplates(sourceVm, object.DataVolumeTemplates, object, nil)

		tmpl := object.DataVolumeTemplates[0]
		if tmpl.Name != "orphan-dv" {
			t.Fatalf("expected template name unchanged, got %q", tmpl.Name)
		}
		if tmpl.GenerateName != "" {
			t.Fatalf("expected GenerateName cleared, got %q", tmpl.GenerateName)
		}
		if tmpl.Spec.Source != nil {
			t.Fatalf("expected source cleared, got %#v", tmpl.Spec.Source)
		}
		ds := tmpl.Spec.Storage.DataSource
		if ds == nil || ds.Name != "orphan-dv" {
			t.Fatalf("expected Storage.DataSource orphan-dv, got %#v", ds)
		}
	})
}

func newTestTLSCredentials(t *testing.T) (caPEM []byte, serverCert tls.Certificate, serverKey *ecdsa.PrivateKey) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA cert: %v", err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	serverKey, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate server key: %v", err)
	}
	serverTemplate := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"localhost"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caTemplate, &serverKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create server cert: %v", err)
	}
	serverCert = tls.Certificate{
		Certificate: [][]byte{serverDER, caDER},
		PrivateKey:  serverKey,
	}
	return caPEM, serverCert, serverKey
}

func startTestTLSServer(t *testing.T, serverCert tls.Certificate) net.Listener {
	t.Helper()

	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverCert},
	})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			t.Errorf("listener.Close: %v", closeErr)
		}
	})

	go func() {
		serveErr := http.Serve(listener, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		if serveErr == nil || errors.Is(serveErr, http.ErrServerClosed) {
			return
		}
		var opErr *net.OpError
		if errors.As(serveErr, &opErr) && errors.Is(opErr.Err, net.ErrClosed) {
			return
		}
		t.Errorf("http.Serve: %v", serveErr)
	}()
	return listener
}

func TestVirtualMachine_InstanceTypeClearsCPU(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := cnv.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := export.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	guest := resource.MustParse("2Gi")
	sourceVM := &cnv.VirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "ns"},
		Spec: cnv.VirtualMachineSpec{
			Template: &cnv.VirtualMachineInstanceTemplateSpec{
				Spec: cnv.VirtualMachineInstanceSpec{
					Domain: cnv.DomainSpec{
						CPU:    &cnv.CPU{Cores: 4},
						Memory: &cnv.Memory{Guest: &guest},
						Resources: cnv.ResourceRequirements{
							Requests: core.ResourceList{core.ResourceMemory: guest},
						},
					},
				},
			},
		},
	}
	vme := &export.VirtualMachineExport{
		ObjectMeta: metav1.ObjectMeta{Name: "vm", Namespace: "ns"},
		Status:     &export.VirtualMachineExportStatus{Phase: export.Skipped},
	}
	builder := &Builder{
		Context: &plancontext.Context{
			Plan: &api.Plan{},
			Log:  logging.WithName("ocp-instancetype-test"),
		},
		sourceClient: fake.NewClientBuilder().WithScheme(scheme).WithObjects(sourceVM, vme).Build(),
	}
	spec := &cnv.VirtualMachineSpec{
		Instancetype: &cnv.InstancetypeMatcher{Name: "u1.medium"},
		Preference:   &cnv.PreferenceMatcher{Name: "rhel.9"},
	}

	err := builder.VirtualMachine(ref.Ref{Name: "vm", Namespace: "ns"}, spec, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	domain := spec.Template.Spec.Domain
	if domain.CPU != nil {
		t.Fatalf("CPU = %+v, want nil", domain.CPU)
	}
	if domain.Memory != nil {
		t.Fatalf("Memory = %+v, want nil", domain.Memory)
	}
	if len(domain.Resources.Requests) != 0 || len(domain.Resources.Limits) != 0 {
		t.Fatalf("Resources = %+v, want empty", domain.Resources)
	}
	if spec.Instancetype == nil || spec.Instancetype.Name != "u1.medium" {
		t.Fatalf("instancetype = %+v, want u1.medium", spec.Instancetype)
	}
	if spec.Preference == nil || spec.Preference.Name != "rhel.9" {
		t.Fatalf("preference = %+v, want rhel.9", spec.Preference)
	}
}

func TestSelectExportFormat(t *testing.T) {
	t.Run("prefers kubevirt gzip over archive", func(t *testing.T) {
		url, contentType, ok := selectExportFormat([]export.VirtualMachineExportVolumeFormat{
			{Format: export.ArchiveGz, Url: "https://export.example/disk.tar.gz"},
			{Format: export.KubeVirtGz, Url: "https://export.example/disk.gz"},
		})
		if !ok {
			t.Fatal("expected ok")
		}
		if url != "https://export.example/disk.gz" {
			t.Errorf("expected kubevirt url, got %q", url)
		}
		if contentType != cdi.DataVolumeKubeVirt {
			t.Errorf("expected kubevirt content type, got %q", contentType)
		}
	})

	t.Run("uses archive when only tar.gz is available", func(t *testing.T) {
		url, contentType, ok := selectExportFormat([]export.VirtualMachineExportVolumeFormat{
			{Format: export.ArchiveGz, Url: "https://export.example/fs.tar.gz"},
			{Format: export.Dir, Url: "https://export.example/fs/"},
		})
		if !ok {
			t.Fatal("expected ok")
		}
		if url != "https://export.example/fs.tar.gz" {
			t.Errorf("expected archive url, got %q", url)
		}
		if contentType != cdi.DataVolumeArchive {
			t.Errorf("expected archive content type, got %q", contentType)
		}
	})

	t.Run("returns false when no supported format", func(t *testing.T) {
		_, _, ok := selectExportFormat([]export.VirtualMachineExportVolumeFormat{
			{Format: export.Dir, Url: "https://export.example/fs/"},
		})
		if ok {
			t.Fatal("expected not ok")
		}
	})
}

func TestDataVolumes_ArchiveExportSetsContentType(t *testing.T) {
	const (
		ns      = "src-ns"
		vmName  = "test-vm"
		pvcName = "virtiofs-pvc"
		scName  = "source-sc"
	)

	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	_ = export.AddToScheme(scheme)
	_ = cdi.AddToScheme(scheme)

	ocpType := api.OpenShift
	storageClass := scName
	fsMode := core.PersistentVolumeFilesystem
	srcClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(
		&export.VirtualMachineExport{
			ObjectMeta: metav1.ObjectMeta{Name: vmName, Namespace: ns},
			Status: &export.VirtualMachineExportStatus{
				Links: &export.VirtualMachineExportLinks{
					External: &export.VirtualMachineExportLink{
						Cert: "",
						Volumes: []export.VirtualMachineExportVolume{{
							Name: pvcName,
							Formats: []export.VirtualMachineExportVolumeFormat{
								{Format: export.ArchiveGz, Url: "https://export.example/fs.tar.gz"},
							},
						}},
					},
				},
			},
		},
		&core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pvcName, Namespace: ns},
			Spec: core.PersistentVolumeClaimSpec{
				StorageClassName: &storageClass,
				VolumeMode:       &fsMode,
				AccessModes:      []core.PersistentVolumeAccessMode{core.ReadWriteMany},
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{core.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		},
	).Build()
	dstClient := fake.NewClientBuilder().WithScheme(scheme).Build()

	plan := &api.Plan{
		ObjectMeta: metav1.ObjectMeta{Name: "test-plan"},
		Spec:       api.PlanSpec{TargetNamespace: "target-ns"},
	}
	plan.Provider.Source = &api.Provider{Spec: api.ProviderSpec{Type: &ocpType}}
	builder := &Builder{
		Context: &plancontext.Context{
			Plan: plan,
			Map: struct {
				Network *api.NetworkMap
				Storage *api.StorageMap
			}{
				Storage: &api.StorageMap{
					Spec: api.StorageMapSpec{
						Map: []api.StoragePair{{
							Source:      ref.Ref{Name: scName},
							Destination: api.DestinationStorage{StorageClass: "dest-sc"},
						}},
					},
				},
			},
			Destination: plancontext.Destination{Client: dstClient},
			Log:         logging.WithName("ocp-builder-test"),
		},
		sourceClient: srcClient,
	}

	dvs, err := builder.DataVolumes(
		ref.Ref{ID: "vm-1", Name: vmName, Namespace: ns},
		&core.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret"}},
		&core.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cm"}},
		&cdi.DataVolume{ObjectMeta: metav1.ObjectMeta{Namespace: "target-ns", Annotations: map[string]string{}}},
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(dvs) != 1 {
		t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
	}
	dv := dvs[0]
	if dv.Spec.ContentType != cdi.DataVolumeArchive {
		t.Errorf("expected contentType archive, got %q", dv.Spec.ContentType)
	}
	if dv.Spec.Source == nil || dv.Spec.Source.HTTP == nil || dv.Spec.Source.HTTP.URL != "https://export.example/fs.tar.gz" {
		t.Errorf("expected archive export URL, got %#v", dv.Spec.Source)
	}
	if dv.Spec.Storage == nil || dv.Spec.Storage.VolumeMode == nil || *dv.Spec.Storage.VolumeMode != core.PersistentVolumeFilesystem {
		t.Errorf("expected Filesystem volume mode, got %#v", dv.Spec.Storage)
	}
	if len(dv.Spec.Storage.AccessModes) != 1 || dv.Spec.Storage.AccessModes[0] != core.ReadWriteMany {
		t.Errorf("expected source access modes preserved, got %#v", dv.Spec.Storage.AccessModes)
	}
}

func TestDataVolumes_ArchiveExportKeepsFilesystemWithBlockDestination(t *testing.T) {
	const (
		ns      = "src-ns"
		vmName  = "test-vm"
		pvcName = "virtiofs-pvc"
		scName  = "source-sc"
	)

	scheme := runtime.NewScheme()
	_ = core.AddToScheme(scheme)
	_ = export.AddToScheme(scheme)
	_ = cdi.AddToScheme(scheme)

	ocpType := api.OpenShift
	storageClass := scName
	fsMode := core.PersistentVolumeFilesystem
	srcClient := fake.NewClientBuilder().WithScheme(scheme).WithRuntimeObjects(
		&export.VirtualMachineExport{
			ObjectMeta: metav1.ObjectMeta{Name: vmName, Namespace: ns},
			Status: &export.VirtualMachineExportStatus{
				Links: &export.VirtualMachineExportLinks{
					External: &export.VirtualMachineExportLink{
						Cert: "",
						Volumes: []export.VirtualMachineExportVolume{{
							Name: pvcName,
							Formats: []export.VirtualMachineExportVolumeFormat{
								{Format: export.ArchiveGz, Url: "https://export.example/fs.tar.gz"},
							},
						}},
					},
				},
			},
		},
		&core.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pvcName, Namespace: ns},
			Spec: core.PersistentVolumeClaimSpec{
				StorageClassName: &storageClass,
				VolumeMode:       &fsMode,
				Resources: core.VolumeResourceRequirements{
					Requests: core.ResourceList{core.ResourceStorage: resource.MustParse("1Gi")},
				},
			},
		},
	).Build()
	dstClient := fake.NewClientBuilder().WithScheme(scheme).Build()

	plan := &api.Plan{
		ObjectMeta: metav1.ObjectMeta{Name: "test-plan"},
		Spec:       api.PlanSpec{TargetNamespace: "target-ns"},
	}
	plan.Provider.Source = &api.Provider{Spec: api.ProviderSpec{Type: &ocpType}}
	builder := &Builder{
		Context: &plancontext.Context{
			Plan: plan,
			Map: struct {
				Network *api.NetworkMap
				Storage *api.StorageMap
			}{
				Storage: &api.StorageMap{
					Spec: api.StorageMapSpec{
						Map: []api.StoragePair{{
							Source: ref.Ref{Name: scName},
							Destination: api.DestinationStorage{
								StorageClass: "dest-sc",
								VolumeMode:   core.PersistentVolumeBlock,
							},
						}},
					},
				},
			},
			Destination: plancontext.Destination{Client: dstClient},
			Log:         logging.WithName("ocp-builder-test"),
		},
		sourceClient: srcClient,
	}

	dvs, err := builder.DataVolumes(
		ref.Ref{ID: "vm-1", Name: vmName, Namespace: ns},
		&core.Secret{ObjectMeta: metav1.ObjectMeta{Name: "secret"}},
		&core.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "cm"}},
		&cdi.DataVolume{ObjectMeta: metav1.ObjectMeta{Namespace: "target-ns", Annotations: map[string]string{}}},
		nil,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(dvs) != 1 {
		t.Fatalf("expected 1 DataVolume, got %d", len(dvs))
	}
	dv := dvs[0]
	if dv.Spec.ContentType != cdi.DataVolumeArchive {
		t.Errorf("expected contentType archive, got %q", dv.Spec.ContentType)
	}
	if dv.Spec.Storage == nil || dv.Spec.Storage.VolumeMode == nil || *dv.Spec.Storage.VolumeMode != core.PersistentVolumeFilesystem {
		t.Errorf("expected Filesystem volume mode for archive import, got %#v", dv.Spec.Storage)
	}
}
