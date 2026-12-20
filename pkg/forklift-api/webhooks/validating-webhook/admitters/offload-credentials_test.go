package admitters

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	admissionv1 "k8s.io/api/admission/v1beta1"
	authz "k8s.io/api/authorization/v1"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/provider"
)

// reviewClient answers every SubjectAccessReview with allowed, except for the
// "<resource>/<name>" keys listed in denied, and serves objs for reads.
func reviewClient(denied []string, objs ...runtime.Object) client.Client {
	scheme := runtime.NewScheme()
	Expect(core.AddToScheme(scheme)).To(Succeed())
	Expect(authz.AddToScheme(scheme)).To(Succeed())
	Expect(api.SchemeBuilder.AddToScheme(scheme)).To(Succeed())

	deniedByKey := make(map[string]bool, len(denied))
	for _, key := range denied {
		deniedByKey[key] = true
	}

	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithRuntimeObjects(objs...).
		WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
				review, matched := obj.(*authz.SubjectAccessReview)
				if !matched {
					return c.Create(ctx, obj, opts...)
				}
				attr := review.Spec.ResourceAttributes
				review.Status.Allowed = !deniedByKey[attr.Resource+"/"+attr.Name]
				return nil
			},
		}).
		Build()
}

// offloadMap builds a storage map whose single entry offloads with the given
// plugin configuration.
func offloadMap(plugin *api.OffloadPlugin) api.StorageMap {
	return api.StorageMap{
		Spec: api.StorageMapSpec{
			Provider: provider.Pair{
				Source:      core.ObjectReference{Name: "vsphere", Namespace: "openshift-mtv"},
				Destination: core.ObjectReference{Name: "host", Namespace: "openshift-mtv"},
			},
			Map: []api.StoragePair{{OffloadPlugin: plugin}},
		},
	}
}

func admitStorageMap(storageMap api.StorageMap, c client.Client) *admissionv1.AdmissionResponse {
	raw, err := json.Marshal(storageMap)
	Expect(err).NotTo(HaveOccurred())
	review := &admissionv1.AdmissionReview{
		Request: &admissionv1.AdmissionRequest{
			Operation: admissionv1.Create,
			Object:    runtime.RawExtension{Raw: raw},
		},
	}
	return (&StorageMapAdmitter{Client: c}).Admit(review)
}

var _ = Describe("Storage map offload credentials", func() {
	DescribeTable("requires the requester to be able to read the secret each offload plugin names",
		func(plugin *api.OffloadPlugin) {
			allowed := admitStorageMap(offloadMap(plugin), reviewClient(nil))
			Expect(allowed.Allowed).To(BeTrue())

			rejected := admitStorageMap(offloadMap(plugin), reviewClient([]string{"secrets/array-creds"}))
			Expect(rejected.Allowed).To(BeFalse())
			Expect(rejected.Result.Message).To(ContainSubstring("secrets/array-creds"))
		},
		Entry("block xcopy", &api.OffloadPlugin{
			VSphereXcopyPluginConfig: &api.VSphereXcopyPluginConfig{SecretRef: "array-creds"},
		}),
		Entry("nfs copy", &api.OffloadPlugin{
			VSphereNfsCopyPluginConfig: &api.VSphereNfsCopyPluginConfig{SecretRef: "array-creds"},
		}),
		Entry("csi volume import", &api.OffloadPlugin{
			CsiVolumeImport: &api.CsiVolumeImport{SecretRef: "array-creds"},
		}),
	)

	It("reviews the secret in the namespace of the map's source provider", func() {
		var reviewed []authz.ResourceAttributes
		scheme := runtime.NewScheme()
		Expect(authz.AddToScheme(scheme)).To(Succeed())
		c := fake.NewClientBuilder().
			WithScheme(scheme).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					review := obj.(*authz.SubjectAccessReview)
					reviewed = append(reviewed, *review.Spec.ResourceAttributes)
					review.Status.Allowed = true
					return nil
				},
			}).
			Build()

		storageMap := offloadMap(&api.OffloadPlugin{
			VSphereXcopyPluginConfig: &api.VSphereXcopyPluginConfig{SecretRef: "array-creds"},
		})
		Expect(admitStorageMap(storageMap, c).Allowed).To(BeTrue())
		Expect(reviewed).To(ContainElement(authz.ResourceAttributes{
			Group:     "",
			Resource:  "secrets",
			Namespace: "openshift-mtv",
			Name:      "array-creds",
			Verb:      "get",
		}))
	})

	It("rejects an offload map that names no source provider", func() {
		storageMap := offloadMap(&api.OffloadPlugin{
			VSphereXcopyPluginConfig: &api.VSphereXcopyPluginConfig{SecretRef: "array-creds"},
		})
		storageMap.Spec.Provider.Source = core.ObjectReference{}

		response := admitStorageMap(storageMap, reviewClient(nil))
		Expect(response.Allowed).To(BeFalse())
		Expect(response.Result.Message).To(ContainSubstring("source provider"))
	})

	It("leaves a map without offload configuration alone", func() {
		storageMap := offloadMap(nil)
		// Every access review is denied, so an admitted map proves none ran.
		c := reviewClient([]string{"secrets/array-creds", "providers/vsphere", "providers/host"})
		Expect(admitStorageMap(storageMap, c).Allowed).To(BeTrue())
	})
})

var _ = Describe("Plan offload storage map", func() {
	planFor := func(mapName, mapNamespace string) api.Plan {
		return api.Plan{
			Spec: api.PlanSpec{
				Provider: provider.Pair{
					Source:      core.ObjectReference{Name: "vsphere", Namespace: "openshift-mtv"},
					Destination: core.ObjectReference{Name: "host", Namespace: "openshift-mtv"},
				},
				Map: plan.Map{
					Storage: core.ObjectReference{Name: mapName, Namespace: mapNamespace},
				},
			},
		}
	}

	storedMap := func(mutate func(*api.StorageMap)) *api.StorageMap {
		storageMap := offloadMap(&api.OffloadPlugin{
			VSphereXcopyPluginConfig: &api.VSphereXcopyPluginConfig{SecretRef: "array-creds"},
		})
		storageMap.Name = "shared"
		storageMap.Namespace = "openshift-mtv"
		if mutate != nil {
			mutate(&storageMap)
		}
		return &storageMap
	}

	validate := func(c client.Client, p api.Plan) error {
		admitter := &PlanAdmitter{Client: c, plan: p}
		return admitter.validateStorageMapAccess(&admissionv1.AdmissionReview{
			Request: &admissionv1.AdmissionRequest{Operation: admissionv1.Create},
		})
	}

	It("admits a plan whose author can read the offload map and its secrets", func() {
		c := reviewClient(nil, storedMap(nil))
		Expect(validate(c, planFor("shared", "openshift-mtv"))).To(Succeed())
	})

	It("rejects a plan whose author cannot read the offload map", func() {
		c := reviewClient([]string{"storagemaps/shared"}, storedMap(nil))
		Expect(validate(c, planFor("shared", "openshift-mtv"))).To(
			MatchError(ContainSubstring("storagemaps/shared")))
	})

	It("rejects a plan whose author can read the map but not an offload secret", func() {
		c := reviewClient([]string{"secrets/array-creds"}, storedMap(nil))
		Expect(validate(c, planFor("shared", "openshift-mtv"))).To(
			MatchError(ContainSubstring("secrets/array-creds")))
	})

	It("admits a plan when the map does not exist yet", func() {
		Expect(validate(reviewClient(nil), planFor("shared", "openshift-mtv"))).To(Succeed())
	})

	It("rejects a plan that pairs an offload map with a different source provider", func() {
		// The builder resolves the map's secretRef in the namespace of the
		// plan's source provider, so admitting this would deliver a secret
		// from a namespace the map was never reviewed against.
		c := reviewClient(nil, storedMap(func(m *api.StorageMap) {
			m.Spec.Provider.Source = core.ObjectReference{Name: "tenant-vsphere", Namespace: "dev"}
		}))
		Expect(validate(c, planFor("shared", "openshift-mtv"))).To(
			MatchError(ContainSubstring("different provider pair")))
	})

	It("does not compare providers for a map that configures no offload", func() {
		plainMap := storedMap(func(m *api.StorageMap) {
			m.Spec.Map = []api.StoragePair{{}}
			m.Spec.Provider.Source = core.ObjectReference{Name: "other", Namespace: "dev"}
		})
		Expect(validate(reviewClient(nil, plainMap), planFor("shared", "openshift-mtv"))).To(Succeed())
	})

	It("reviews access even when the map does not exist yet", func() {
		c := reviewClient([]string{"storagemaps/shared"})
		Expect(validate(c, planFor("shared", "openshift-mtv"))).To(
			MatchError(ContainSubstring("storagemaps/shared")))

		Expect(validate(reviewClient(nil), planFor("shared", "openshift-mtv"))).To(Succeed())
	})
})

var _ = Describe("Migration offload storage map", func() {
	planAndMap := func() (*api.Plan, *api.StorageMap) {
		storageMap := offloadMap(&api.OffloadPlugin{
			VSphereXcopyPluginConfig: &api.VSphereXcopyPluginConfig{SecretRef: "array-creds"},
		})
		storageMap.Name = "shared"
		storageMap.Namespace = "openshift-mtv"
		storageMap.ResourceVersion = "42"
		p := api.Plan{
			ObjectMeta: meta.ObjectMeta{Name: "plan", Namespace: "openshift-mtv"},
			Spec: api.PlanSpec{
				Provider: provider.Pair{
					Source:      core.ObjectReference{Name: "vsphere", Namespace: "openshift-mtv"},
					Destination: core.ObjectReference{Name: "host", Namespace: "openshift-mtv"},
				},
				Map: plan.Map{
					Storage: core.ObjectReference{Name: "shared", Namespace: "openshift-mtv"},
				},
				TargetNamespace: "target",
			},
		}
		return &p, &storageMap
	}

	admitMigration := func(c client.Client, migration api.Migration, p *api.Plan) *admissionv1.AdmissionResponse {
		raw, err := json.Marshal(migration)
		Expect(err).NotTo(HaveOccurred())
		return (&MigrationAdmitter{Client: c, plan: *p}).Admit(&admissionv1.AdmissionReview{
			Request: &admissionv1.AdmissionRequest{
				Operation: admissionv1.Create,
				Object:    runtime.RawExtension{Raw: raw},
			},
		})
	}

	It("rejects a migration whose author cannot read an offload secret", func() {
		p, storageMap := planAndMap()
		c := reviewClient([]string{"secrets/array-creds"}, p, storageMap,
			&api.Provider{ObjectMeta: meta.ObjectMeta{Name: "vsphere", Namespace: "openshift-mtv"}},
			&api.Provider{ObjectMeta: meta.ObjectMeta{Name: "host", Namespace: "openshift-mtv"}},
		)
		migration := api.Migration{
			ObjectMeta: meta.ObjectMeta{
				Annotations: map[string]string{
					api.AnnAuthorizedStorageMapVersion: api.AuthorizedStorageMapVersion(storageMap),
				},
			},
			Spec: api.MigrationSpec{
				Plan: core.ObjectReference{Name: "plan", Namespace: "openshift-mtv"},
			},
		}
		resp := admitMigration(c, migration, p)
		Expect(resp.Allowed).To(BeFalse())
		Expect(resp.Result.Message).To(ContainSubstring("secrets/array-creds"))
	})

	It("rejects a migration not stamped with the current storage map version", func() {
		p, storageMap := planAndMap()
		c := reviewClient(nil, p, storageMap,
			&api.Provider{ObjectMeta: meta.ObjectMeta{Name: "vsphere", Namespace: "openshift-mtv"}},
			&api.Provider{ObjectMeta: meta.ObjectMeta{Name: "host", Namespace: "openshift-mtv"}},
		)
		migration := api.Migration{
			Spec: api.MigrationSpec{
				Plan: core.ObjectReference{Name: "plan", Namespace: "openshift-mtv"},
			},
		}
		resp := admitMigration(c, migration, p)
		Expect(resp.Allowed).To(BeFalse())
		Expect(resp.Result.Message).To(ContainSubstring("not bound to the current storage map version"))
	})

	It("admits a migration stamped for the authorized offload map", func() {
		p, storageMap := planAndMap()
		c := reviewClient(nil, p, storageMap,
			&api.Provider{ObjectMeta: meta.ObjectMeta{Name: "vsphere", Namespace: "openshift-mtv"}},
			&api.Provider{ObjectMeta: meta.ObjectMeta{Name: "host", Namespace: "openshift-mtv"}},
		)
		migration := api.Migration{
			ObjectMeta: meta.ObjectMeta{
				Annotations: map[string]string{
					api.AnnAuthorizedStorageMapVersion: api.AuthorizedStorageMapVersion(storageMap),
				},
			},
			Spec: api.MigrationSpec{
				Plan: core.ObjectReference{Name: "plan", Namespace: "openshift-mtv"},
			},
		}
		Expect(admitMigration(c, migration, p).Allowed).To(BeTrue())
	})
})
