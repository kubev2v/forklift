/*
Copyright 2019 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package provider

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/controller/base"
	"github.com/kubev2v/forklift/pkg/controller/provider/container"
	"github.com/kubev2v/forklift/pkg/controller/provider/model"
	"github.com/kubev2v/forklift/pkg/controller/provider/web"
	"github.com/kubev2v/forklift/pkg/controller/validation/policy"
	validationcontroller "github.com/kubev2v/forklift/pkg/controller/virtualizationvalidation"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libfb "github.com/kubev2v/forklift/pkg/lib/filebacked"
	libcontainer "github.com/kubev2v/forklift/pkg/lib/inventory/container"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	libweb "github.com/kubev2v/forklift/pkg/lib/inventory/web"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	libref "github.com/kubev2v/forklift/pkg/lib/ref"
	"github.com/kubev2v/forklift/pkg/lib/util"
	"github.com/kubev2v/forklift/pkg/settings"
	"golang.org/x/crypto/ssh"
	v1 "k8s.io/api/core/v1"
	k8serr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apiserver/pkg/storage/names"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	k8sutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	Name         = "provider"
	AuthRetryReQ = 3 * time.Minute
)

// Package logger.
var log = logging.WithName(Name)

// Application settings.
var Settings = &settings.Settings

// Creates a new Inventory Controller and adds it to the Manager.
func Add(mgr manager.Manager) error {
	libfb.WorkingDir = Settings.WorkingDir
	container := libcontainer.New()
	web := libweb.New(container, web.All(container, mgr.GetClient())...)
	web.Port = Settings.Inventory.Port
	if Settings.Inventory.TLS.Key != "" {
		web.TLS.Enabled = true
		web.TLS.Certificate = Settings.Inventory.TLS.Certificate
		web.TLS.Key = Settings.Inventory.TLS.Key
		web.AllowedOrigins = Settings.CORS.AllowedOrigins
	}
	reconciler := &Reconciler{
		Reconciler: base.Reconciler{
			EventRecorder: mgr.GetEventRecorder(Name),
			Client:        mgr.GetClient(),
			Log:           log,
		},
		catalog:   &Catalog{},
		container: container,
		web:       web,
	}

	web.Start()

	policy.Agent.Start()

	cnt, err := controller.New(
		Name,
		mgr,
		controller.Options{
			MaxConcurrentReconciles: Settings.MaxConcurrentReconciles,
			Reconciler:              reconciler,
		})
	if err != nil {
		log.Trace(err)
		return err
	}
	// Primary CR.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.Provider{},
			&handler.TypedEnqueueRequestForObject[*api.Provider]{},
			&ProviderPredicate{}))
	if err != nil {
		log.Trace(err)
		return err
	}
	// References.
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &v1.Secret{},
			libref.TypedHandler[*v1.Secret](&api.Provider{})))
	if err != nil {
		log.Trace(err)
		return err
	}
	if Settings.OpenShift {
		err = cnt.Watch(
			source.Kind(
				mgr.GetCache(),
				validationcontroller.NewValidation(),
				handler.TypedEnqueueRequestsFromMapFunc(func(_ context.Context, validation *unstructured.Unstructured) []reconcile.Request {
					providerName := validation.GetLabels()[validationcontroller.ProviderNameLabel]
					if providerName == "" || validation.GetNamespace() == "" {
						return nil
					}
					return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: validation.GetNamespace(), Name: providerName}}}
				})))
		if err != nil {
			log.Trace(err)
			return err
		}
	}
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.OVAProviderServer{},
			libref.TypedHandler[*api.OVAProviderServer](&api.Provider{})))
	if err != nil {
		log.Trace(err)
		return err
	}
	err = cnt.Watch(
		source.Kind(mgr.GetCache(), &api.HyperVProviderServer{},
			libref.TypedHandler[*api.HyperVProviderServer](&api.Provider{})))
	if err != nil {
		log.Trace(err)
		return err
	}
	return nil
}

var _ reconcile.Reconciler = &Reconciler{}

// Reconciles an provider object.
type Reconciler struct {
	base.Reconciler
	catalog   *Catalog
	container *libcontainer.Container
	web       *libweb.WebServer
}

// Reconcile a Inventory CR.
// Note: Must not a pointer receiver to ensure that the
// logger and other state is not shared.
func (r Reconciler) Reconcile(ctx context.Context, request reconcile.Request) (result reconcile.Result, err error) {
	r.Log = logging.WithName(
		names.SimpleNameGenerator.GenerateName(Name+"|"),
		"provider",
		request)
	r.Started()
	defer func() {
		result.RequeueAfter = r.Ended(
			result.RequeueAfter,
			err)
		err = nil
	}()

	// Fetch the CR.
	provider := &api.Provider{}
	err = r.Get(context.TODO(), request.NamespacedName, provider)
	if err != nil {
		if k8serr.IsNotFound(err) {
			r.Log.Info("Provider deleted.")
			err = nil
			if deleted, found := r.catalog.get(request); found {
				if r, found := r.container.Delete(deleted); found {
					r.Shutdown()
					_ = r.DB().Close(true)
				}
			}
		}
		return
	} else {
		r.catalog.add(request, provider)
	}

	defer func() {
		r.Log.V(2).Info("Conditions.", "all", provider.Status.Conditions)
	}()

	defer func() {
		if provider.Status.HasCondition(ConnectionAuthRetry) {
			result.RequeueAfter = AuthRetryReQ
			err = nil
			return
		}
		if provider.Status.HasCondition(ConnectionAuthFailed) {
			result.RequeueAfter = 0
			err = nil
			return
		}
	}()

	// Updated.
	if !provider.HasReconciled() {
		if r, found := r.container.Delete(provider); found {
			r.Shutdown()
			_ = r.DB().Close(true)
		}
	}

	// Begin staging conditions.
	provider.Status.Phase = Staging
	provider.Status.BeginStagingConditions()

	defer func() {
		// This must be called before updateProviderStatus to clean up unstaged conditions
		provider.Status.EndStagingConditions()

		if err == nil {
			if err = r.updateProviderStatus(provider); err != nil {
				err = liberr.Wrap(err)
			}
		}
	}()

	// Provider server lifecycle management (OVA, HyperV)
	if provider.Type() == api.Ova || provider.Type() == api.HyperV {
		if provider.DeletionTimestamp == nil {
			// Ensure provider server exists
			if !provider.HasReconciled() {
				// Provider has changed, delete old deployment to redeploy
				err = r.deleteProviderServer(ctx, provider)
				if err != nil {
					return
				}
			}
			err = r.ensureProviderServer(ctx, provider)
			if err != nil {
				return
			}
		} else {
			// Cleanup during provider deletion
			err = r.cleanupProviderServer(ctx, provider)
			if err != nil {
				return
			}
		}
	}

	// Hold the provider until owned CopyAppliances / CopyApplianceTemplates finish
	// teardown — they need the provider (and its secret) to destroy the VMs.
	if provider.Type() == api.VSphere {
		if provider.DeletionTimestamp != nil {
			var done bool
			done, err = r.cleanupVSphereProvider(ctx, provider)
			if err == nil && !done {
				result.RequeueAfter = base.SlowReQ
			}
			return
		}
		if !k8sutil.ContainsFinalizer(provider, api.VSphereProviderFinalizer) {
			cloned := provider.DeepCopy()
			k8sutil.AddFinalizer(provider, api.VSphereProviderFinalizer)
			err = r.Patch(ctx, provider, client.MergeFrom(cloned))
			if err != nil {
				err = liberr.Wrap(err)
			}
			return
		}
	}

	// Validations.
	err = r.validate(provider)
	if err != nil {
		return
	}

	// Ensure SSH keys for vSphere providers
	if provider.Type() == api.VSphere {
		err = r.ensureSSHKeys(provider)
		if err != nil {
			r.Log.Error(err, "failed to ensure SSH keys for vSphere provider")
			return
		}
		if Settings.Features.CopyAppliance {
			err = r.ensureCopyApplianceTemplateSSHKeys(provider)
			if err != nil {
				r.Log.Error(err, "failed to ensure copyApplianceTemplate SSH keys for vSphere provider")
				return
			}
			err = newCopyApplianceTemplateSync(r.Client, provider).Run(ctx)
			if err != nil {
				r.Log.Error(err, "failed to reconcile copy appliance template for vSphere provider")
				return
			}
		}
	}

	// Update the container.
	err = r.updateContainer(provider)
	if err != nil {
		return
	}

	// Prove the copy appliance works, before a migration finds out that it does
	// not. This runs after updateContainer and the copy appliance template sync
	// because it sets a blocking condition, and both of those bail on one. The
	// error is logged rather than returned: returning it would skip
	// updateProviderStatus, discarding the verdict the check just recorded.
	if provider.Type() == api.VSphere && Settings.Features.CopyAppliance {
		checkErr := newApplianceCheck(r.Client, provider).Run(ctx)
		if checkErr != nil {
			r.Log.Error(checkErr, "copyApplianceTemplate appliance check failed")
		}
	}

	// Ready condition.
	if inventoryReady(provider) {
		provider.Status.Phase = Ready
		provider.Status.SetCondition(
			libcnd.Condition{
				Type:     libcnd.Ready,
				Status:   True,
				Category: Required,
				Message:  "The provider is ready.",
			})
	}

	// Update the DB.
	err = r.updateProvider(provider)
	if err != nil {
		return
	}

	// ReQ.
	if !provider.Status.HasCondition(ConnectionTestSucceeded, InventoryCreated) {
		r.Log.Info(
			"Waiting connection tested or inventory created.")
		result.RequeueAfter = base.SlowReQ
	} else {
		// requeue so that connections are re-tested periodically
		result.RequeueAfter = base.LongReQ
	}

	// Done
	return
}

func (r *Reconciler) updateProviderStatus(provider *api.Provider) error {
	// Record events.
	r.Record(provider, provider.Status.Conditions)

	// Apply changes.
	provider.Status.ObservedGeneration = provider.Generation

	if err := r.Status().Update(context.TODO(), provider); err != nil {
		r.Log.Error(err, "Failed to update provider status", "provider", provider)
		return err
	}
	if Settings.OpenShift {
		if err := r.patchVirtualizationValidationCondition(context.TODO(), client.ObjectKeyFromObject(provider)); err != nil {
			return err
		}
	}

	return nil
}

// patchVirtualizationValidationCondition performs a second, narrow status
// write after the normal Provider lifecycle update. The fresh read and
// optimistic lock ensure this Provider-owned condition never replaces a
// concurrent status update.
func (r *Reconciler) patchVirtualizationValidationCondition(ctx context.Context, key client.ObjectKey) error {
	provider := &api.Provider{}
	if err := r.Get(ctx, key, provider); err != nil {
		return client.IgnoreNotFound(err)
	}
	original := provider.DeepCopy()
	condition, err := validationcontroller.ProviderCondition(ctx, r.Client, provider)
	if err != nil {
		return err
	}
	if condition == nil {
		provider.Status.DeleteCondition(api.ConditionTargetVirtualizationValid)
	} else {
		provider.Status.SetCondition(*condition)
	}
	if reflect.DeepEqual(original.Status, provider.Status) {
		return nil
	}
	return base.PatchStatus(ctx, r.Status(), original, provider)
}

// Update the provider.
func (r *Reconciler) updateProvider(provider *api.Provider) (err error) {
	collector, found := r.container.Get(provider)
	if found {
		*(collector.Owner().(*api.Provider)) = *provider
	}

	return
}

// Update the container.
func (r *Reconciler) updateContainer(provider *api.Provider) (err error) {
	if provider.Status.HasBlockerCondition() ||
		!provider.Status.HasCondition(ConnectionTestSucceeded) {
		r.Log.V(1).Info(
			"Provider not ready, postponing.")
		return
	}

	// Get the secret to check if credentials have changed.
	secret, err := r.getSecret(provider)
	if err != nil {
		return
	}
	secretChanged := secret.ResourceVersion != provider.Status.SecretResourceVersion

	if !secretChanged {
		if _, found := r.container.Get(provider); found {
			// Don't update if provider hasn't changed
			if provider.HasReconciled() {
				r.Log.V(1).Info(
					"Provider already reconciled and secret unchanged, postponing.")
				return
			}
		}
	} else {
		r.Log.V(1).Info(
			"Detected Secret change.",
			"old", provider.Status.SecretResourceVersion,
			"new", secret.ResourceVersion)
	}

	log.Info("Update container.")
	db := r.getDB(provider)
	err = db.Open(true)
	if err != nil {
		return
	}

	collector := container.Build(db, provider, secret)
	// `Replace` is necessary to remove stale collectors if the secret has changed.
	old, found, err := r.container.Replace(collector)
	if err != nil {
		return
	}
	if found {
		_ = old.DB().Close(true)
		r.Log.V(2).Info("Replaced collector.")
	} else {
		r.Log.V(2).Info("Added new collector.")
	}

	// Update the secret ResourceVersion in status to track for future changes
	provider.Status.SecretResourceVersion = secret.ResourceVersion

	r.Log.V(2).Info(
		"Data collector added/started.")

	return
}

// Build DB for provider.
func (r *Reconciler) getDB(provider *api.Provider) (db libmodel.DB) {
	dir := Settings.WorkingDir
	dir = filepath.Join(
		dir,
		provider.Namespace,
		provider.Name)
	_ = os.MkdirAll(dir, 0755)
	file := string(provider.UID) + ".db"
	path := filepath.Join(dir, file)
	models := model.Models(provider)
	db = libmodel.New(path, models...)
	r.Log.Info(
		"Opening DB.",
		"path",
		path)
	return
}

// Get the secret referenced by the provider.
func (r *Reconciler) getSecret(provider *api.Provider) (*v1.Secret, error) {
	secret := &v1.Secret{}
	if provider.IsHost() {
		return secret, nil
	}
	key, err := provider.SecretKey()
	if err != nil {
		// happy flow, no need to wrap the err
		return nil, err
	}

	err = r.Get(context.TODO(), key, secret)
	if k8serr.IsNotFound(err) {
		// happy flow, no need to wrap the err
		return nil, err
	}
	if err != nil {
		return nil, liberr.Wrap(err)
	}

	return secret, nil
}

// Provider catalog.
type Catalog struct {
	mutex   sync.Mutex
	content map[reconcile.Request]*api.Provider
}

// Add a provider to the catalog.
func (r *Catalog) add(request reconcile.Request, p *api.Provider) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.content == nil {
		r.content = make(map[reconcile.Request]*api.Provider)
	}
	r.content[request] = p
}

// Get a provider from the catalog.
func (r *Catalog) get(request reconcile.Request) (p *api.Provider, found bool) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	if r.content == nil {
		r.content = make(map[reconcile.Request]*api.Provider)
	}
	p, found = r.content[request]
	return
}

func (r *Reconciler) removeVolumeOfOVAServer(provider *api.Provider) error {
	labelSelector := labels.SelectorFromSet(labels.Set{
		"subapp":   "ova-server",
		"app":      "forklift",
		"provider": provider.Name,
	})
	pvList := &v1.PersistentVolumeList{}
	if err := r.List(context.TODO(), pvList, &client.ListOptions{LabelSelector: labelSelector}); err != nil {
		r.Log.Error(err, "Failed to list PVs for OVA provider", "provider", provider)
		return err
	} else {
		for _, pv := range pvList.Items {
			if err = r.Delete(context.TODO(), &pv); err != nil {
				r.Log.Error(err, "Failed to delete PV", "PV", pv)
				return err
			}
		}
	}
	return nil
}

// ensureSSHKeys generates and stores SSH keys for vSphere providers if they don't exist
func (r *Reconciler) ensureSSHKeys(provider *api.Provider) error {
	if provider.Type() != api.VSphere {
		return nil
	}

	// Use provider name for SSH key naming
	providerName := provider.Name
	if providerName == "" {
		return fmt.Errorf("provider name is empty")
	}

	// Check if SSH keys already exist
	privateSecretName, err := util.GenerateSSHPrivateSecretName(providerName)
	if err != nil {
		return fmt.Errorf("failed to generate SSH private secret name: %w", err)
	}
	publicSecretName, err := util.GenerateSSHPublicSecretName(providerName)
	if err != nil {
		return fmt.Errorf("failed to generate SSH public secret name: %w", err)
	}

	_, err = r.getSSHKeySecret(provider.Namespace, privateSecretName)
	if err == nil {
		// SSH keys already exist, skip generation
		r.Log.V(1).Info("SSH keys already exist for provider", "provider", provider.Name)
		return nil
	}

	if !k8serr.IsNotFound(err) {
		return fmt.Errorf("failed to check for existing SSH private key secret: %w", err)
	}

	// Generate new SSH key pair
	r.Log.Info("Generating SSH keys for vSphere provider", "provider", provider.Name)
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return fmt.Errorf("failed to generate RSA key: %w", err)
	}

	// Convert private key to PEM format
	privateKeyPEM := &pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
	}
	privateKeyBytes := pem.EncodeToMemory(privateKeyPEM)

	// Convert public key to SSH format
	publicKey, err := ssh.NewPublicKey(&privateKey.PublicKey)
	if err != nil {
		return fmt.Errorf("failed to create SSH public key: %w", err)
	}
	publicKeyBytes := ssh.MarshalAuthorizedKey(publicKey)

	// Store SSH keys in secrets
	err = r.storeSSHKeySecret(provider.Namespace, privateSecretName, map[string][]byte{"private-key": privateKeyBytes}, provider, "ssh-keys")
	if err != nil {
		return fmt.Errorf("failed to store private key: %w", err)
	}

	err = r.storeSSHKeySecret(provider.Namespace, publicSecretName, map[string][]byte{"public-key": publicKeyBytes}, provider, "ssh-keys")
	if err != nil {
		return fmt.Errorf("failed to store public key: %w", err)
	}

	r.Log.Info("SSH keys generated and stored successfully", "provider", provider.Name)
	return nil
}

// ensureCopyApplianceTemplateSSHKeys generates and stores SSH keys for copyApplianceTemplate appliance VMs.
func (r *Reconciler) ensureCopyApplianceTemplateSSHKeys(provider *api.Provider) error {
	if provider.Type() != api.VSphere {
		return nil
	}
	providerName := provider.Name
	if providerName == "" {
		return fmt.Errorf("provider name is empty")
	}

	privateSecretName, err := util.GenerateCopyApplianceSSHPrivateSecretName(providerName)
	if err != nil {
		return fmt.Errorf("failed to generate copyApplianceTemplate SSH private secret name: %w", err)
	}
	publicSecretName, err := util.GenerateCopyApplianceSSHPublicSecretName(providerName)
	if err != nil {
		return fmt.Errorf("failed to generate copyApplianceTemplate SSH public secret name: %w", err)
	}

	existing, err := r.getSSHKeySecret(provider.Namespace, privateSecretName)
	if err == nil {
		r.Log.V(1).Info("Copy appliance SSH keys already exist for provider", "provider", provider.Name)
		// A secret predating the merge of the two appliance secrets holds only
		// the SSH key. Fill in the TLS material rather than regenerating the key
		// pair, whose public half is already built into the copy appliance template.
		if err := r.ensureCopyApplianceTemplateTLS(existing); err != nil {
			return err
		}
	} else if !k8serr.IsNotFound(err) {
		return fmt.Errorf("failed to check for existing copyApplianceTemplate SSH private key secret: %w", err)
	} else {
		r.Log.Info("Generating copyApplianceTemplate SSH keys for vSphere provider", "provider", provider.Name)
		privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return fmt.Errorf("failed to generate RSA key: %w", err)
		}

		privateKeyPEM := &pem.Block{
			Type:  "RSA PRIVATE KEY",
			Bytes: x509.MarshalPKCS1PrivateKey(privateKey),
		}
		privateKeyBytes := pem.EncodeToMemory(privateKeyPEM)

		publicKey, err := ssh.NewPublicKey(&privateKey.PublicKey)
		if err != nil {
			return fmt.Errorf("failed to create SSH public key: %w", err)
		}
		publicKeyBytes := ssh.MarshalAuthorizedKey(publicKey)

		// The TLS material goes in with the key rather than in a later update: the
		// reconciler reads through the informer cache, where a secret just created
		// is not there to be read back yet.
		privateData, err := copyApplianceTemplateTLS()
		if err != nil {
			return fmt.Errorf("failed to generate copyApplianceTemplate TLS material: %w", err)
		}
		privateData["private-key"] = privateKeyBytes

		err = r.storeSSHKeySecret(provider.Namespace, privateSecretName, privateData, provider, "copy-appliance-ssh-keys")
		if err != nil {
			return fmt.Errorf("failed to store copyApplianceTemplate private key: %w", err)
		}
		err = r.storeSSHKeySecret(provider.Namespace, publicSecretName, map[string][]byte{"public-key": publicKeyBytes}, provider, "copy-appliance-ssh-keys")
		if err != nil {
			return fmt.Errorf("failed to store copyApplianceTemplate public key: %w", err)
		}
		r.Log.Info("Copy appliance SSH keys generated and stored successfully", "provider", provider.Name)
	}

	provider.Status.CopyApplianceSSHPrivateSecret = privateSecretName
	provider.Status.CopyApplianceSSHPublicSecret = publicSecretName
	return nil
}

// getSSHKeySecret retrieves an SSH key secret
func (r *Reconciler) getSSHKeySecret(namespace, secretName string) (*v1.Secret, error) {
	secret := &v1.Secret{}
	key := client.ObjectKey{
		Namespace: namespace,
		Name:      secretName,
	}
	err := r.Get(context.TODO(), key, secret)
	return secret, err
}

// storeSSHKeySecret creates or updates an SSH key secret
func (r *Reconciler) storeSSHKeySecret(namespace, secretName string, data map[string][]byte, provider *api.Provider, component string) error {
	providerLabel, err := util.SanitizeProviderName(provider.Name)
	if err != nil {
		return fmt.Errorf("failed to sanitize provider name for secret label: %w", err)
	}

	secret := &v1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":        "forklift",
				"app.kubernetes.io/component":   component,
				"app.kubernetes.io/managed-by":  "forklift-controller",
				"forklift.konveyor.io/provider": providerLabel,
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion:         provider.APIVersion,
					Kind:               provider.Kind,
					Name:               provider.Name,
					UID:                provider.UID,
					Controller:         &[]bool{true}[0],
					BlockOwnerDeletion: &[]bool{true}[0],
				},
			},
		},
		Type: v1.SecretTypeOpaque,
		Data: data,
	}

	err = r.Create(context.TODO(), secret)
	if err != nil && !k8serr.IsAlreadyExists(err) {
		return fmt.Errorf("failed to create secret %s: %w", secretName, err)
	}

	return nil
}

// ensureProviderServer ensures the provider server deployment exists for OVA/HyperV providers.
func (r *Reconciler) ensureProviderServer(ctx context.Context, provider *api.Provider) error {
	switch provider.Type() {
	case api.Ova:
		return r.EnsureOVAProviderServer(ctx, provider)
	case api.HyperV:
		return r.EnsureHyperVProviderServer(ctx, provider)
	}
	return nil
}

// deleteProviderServer deletes the provider server deployment for OVA/HyperV providers.
func (r *Reconciler) deleteProviderServer(ctx context.Context, provider *api.Provider) error {
	switch provider.Type() {
	case api.Ova:
		return r.DeleteOVAProviderServer(ctx, provider)
	case api.HyperV:
		return r.DeleteHyperVProviderServer(ctx, provider)
	}
	return nil
}

// cleanupVSphereProvider deletes owned CopyAppliances and CopyApplianceTemplates and
// waits for them to go away before releasing the provider finalizer.
func (r *Reconciler) cleanupVSphereProvider(ctx context.Context, provider *api.Provider) (done bool, err error) {
	if !k8sutil.ContainsFinalizer(provider, api.VSphereProviderFinalizer) {
		return true, nil
	}
	pending := false
	appliances := &api.CopyApplianceList{}
	if err = r.List(ctx, appliances, client.InNamespace(provider.Namespace)); err != nil {
		return false, liberr.Wrap(err)
	}
	for i := range appliances.Items {
		obj := &appliances.Items[i]
		if !metav1.IsControlledBy(obj, provider) {
			continue
		}
		pending = true
		if obj.DeletionTimestamp.IsZero() {
			if delErr := r.Delete(ctx, obj); delErr != nil && !k8serr.IsNotFound(delErr) {
				return false, liberr.Wrap(delErr)
			}
		}
	}
	templates := &api.CopyApplianceTemplateList{}
	if err = r.List(ctx, templates, client.InNamespace(provider.Namespace)); err != nil {
		return false, liberr.Wrap(err)
	}
	for i := range templates.Items {
		obj := &templates.Items[i]
		if !metav1.IsControlledBy(obj, provider) {
			continue
		}
		pending = true
		if obj.DeletionTimestamp.IsZero() {
			if delErr := r.Delete(ctx, obj); delErr != nil && !k8serr.IsNotFound(delErr) {
				return false, liberr.Wrap(delErr)
			}
		}
	}
	if pending {
		return false, nil
	}
	cloned := provider.DeepCopy()
	k8sutil.RemoveFinalizer(provider, api.VSphereProviderFinalizer)
	if err = r.Patch(ctx, provider, client.MergeFrom(cloned)); err != nil {
		return false, liberr.Wrap(err)
	}
	return true, nil
}

// cleanupProviderServer handles cleanup during provider deletion, including finalizer removal.
func (r *Reconciler) cleanupProviderServer(ctx context.Context, provider *api.Provider) error {
	var finalizer string
	var legacyCleanup func(*api.Provider) error

	switch provider.Type() {
	case api.Ova:
		finalizer = api.OvaProviderFinalizer
		// Legacy OVA PV cleanup (for PVs created before OVAProviderServer CR pattern)
		// Searches for PVs with old labels (provider name instead of UID)
		legacyCleanup = r.removeVolumeOfOVAServer
	case api.HyperV:
		finalizer = api.HyperVProviderFinalizer
		legacyCleanup = nil // HyperV uses SMB CSI, no legacy cleanup needed
	default:
		return nil
	}

	// Check if finalizer exists
	if !k8sutil.ContainsFinalizer(provider, finalizer) {
		return nil
	}

	// Legacy cleanup (OVA only)
	if legacyCleanup != nil {
		if err := legacyCleanup(provider); err != nil {
			return err
		}
	}

	// Delete provider server
	if err := r.deleteProviderServer(ctx, provider); err != nil {
		return err
	}

	// Remove finalizer
	clonedProvider := provider.DeepCopy()
	k8sutil.RemoveFinalizer(provider, finalizer)
	if err := r.Patch(context.TODO(), provider, client.MergeFrom(clonedProvider)); err != nil {
		r.Log.Error(err, "Failed to remove finalizer", "provider", provider)
		return err
	}

	return nil
}

// inventoryReady reports whether the provider is far enough along to be used:
// the connection tested, the inventory built, and nothing blocking.
func inventoryReady(provider *api.Provider) bool {
	return !provider.Status.HasBlockerCondition() &&
		provider.Status.HasCondition(ConnectionTestSucceeded, InventoryCreated)
}
