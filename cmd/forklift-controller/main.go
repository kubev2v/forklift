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

package main

import (
	"context"
	"crypto/tls"
	"net/http"
	_ "net/http/pprof"
	"os"
	"path/filepath"
	"time"

	"github.com/go-logr/logr"
	net "github.com/k8snetworkplumbingwg/network-attachment-definition-client/pkg/apis/k8s.cni.cncf.io/v1"
	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v6/apis/volumesnapshot/v1"
	"github.com/kubev2v/forklift/pkg/apis"
	"github.com/kubev2v/forklift/pkg/controller"
	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
	"github.com/kubev2v/forklift/pkg/settings"
	"github.com/kubev2v/forklift/pkg/webhook"
	route "github.com/openshift/api/route/v1"
	template "github.com/openshift/api/template/v1"
	"github.com/pkg/profile"
	storagev1 "k8s.io/api/storage/v1"
	_ "k8s.io/client-go/plugin/pkg/client/auth/gcp"
	cnv "kubevirt.io/api/core/v1"
	export "kubevirt.io/api/export/v1beta1"
	instancetype "kubevirt.io/api/instancetype/v1beta1"
	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client/config"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	multicluster "sigs.k8s.io/mcs-api/pkg/apis/v1alpha1"
)

// Application settings.
var Settings = &settings.Settings

// Logger.
var log logr.Logger

func init() {
	err := Settings.Load()
	if err != nil {
		panic(err)
	}

	logger := logging.Factory.New()
	logf.SetLogger(logger)
	log = logf.Log.WithName("entrypoint")
}

func main() {
	// Profiler.
	if p := profiler(); p != nil {
		defer p.Stop()
	}

	log.Info("setting up profiling endpoint :6060")
	go func() {
		err := http.ListenAndServe("localhost:6060", nil)
		if err != nil {
			log.Info("failed to setup the profiling endpoint")
		}
	}()

	// Get a config to talk to the apiserver
	log.Info("setting up client for manager")
	cfg, err := config.GetConfig()
	if err != nil {
		log.Error(err, "unable to set up client config")
		os.Exit(1)
	}

	// Metrics are served HTTPS on :8445 by the controller container only;
	// the inventory container serves none. The cluster TLS profile governs
	// the TLS config; the serving-cert convention provides the certificate.
	// In dev mode without usable certificates an empty directory is used
	// (controller-runtime then self-signs); removed on shutdown.
	emptyCertDir := ""
	defer func() {
		if emptyCertDir != "" {
			_ = os.RemoveAll(emptyCertDir)
		}
	}()
	metricsOptions := server.Options{BindAddress: "0"}
	if Settings.Has(settings.MainRole) {
		// Profile resolution never fails; the fallback is the
		// Intermediate floor. Fresh, non-cached client (the manager's
		// client is unusable before the cache starts).
		profile := clusterprofile.Resolve(context.Background(), cfg)
		// The metrics endpoint must not silently serve anything else:
		// validate the serving certificate now; fail with clear logs.
		certFile := filepath.Join(tlsconfig.DefaultCertDir, tlsconfig.DefaultCertFile)
		keyFile := filepath.Join(tlsconfig.DefaultCertDir, tlsconfig.DefaultKeyFile)
		// The serving certificate directory. If the cert is missing/invalid
		// in dev mode, point at an empty directory so controller-runtime
		// falls back to its self-signed certificate instead of failing
		// startup on the broken files.
		certDir := tlsconfig.DefaultCertDir
		if err := tlsconfig.Validate(certFile, keyFile); err != nil {
			if os.Getenv(tlsconfig.DevSelfSignedEnv) == "true" {
				log.Info("no usable serving certificate for metrics; FORKLIFT_DEV_SELF_SIGNED is set — the metrics endpoint will use a self-signed certificate (dev/e2e only)")
				emptyDir, mkErr := os.MkdirTemp("", "forklift-metrics-no-certs-*")
				if mkErr != nil {
					log.Error(mkErr, "unable to create an empty certificate directory")
					os.Exit(1)
				}
				emptyCertDir = emptyDir
				certDir = emptyDir
			} else {
				log.Error(err, "metrics serving certificate is missing or invalid; exiting")
				os.Exit(1)
			}
		}
		metricsOptions = server.Options{
			BindAddress:   ":8445",
			SecureServing: true,
			CertDir:       certDir,
			CertName:      tlsconfig.DefaultCertFile,
			KeyName:       tlsconfig.DefaultKeyFile,
			TLSOpts: []func(*tls.Config){
				func(c *tls.Config) {
					c.MinVersion = profile.MinTLSVersion
					c.CipherSuites = profile.CipherSuites
					c.CurvePreferences = profile.CurvePreferences
					// controller-runtime pre-sets NextProtos: [h2]; serving h2 with a
					// cipher list missing the required AES_128_GCM_SHA256 suite makes
					// the metrics endpoint refuse to start. Serve HTTP/1.1 instead.
					if !tlsconfig.HTTP2Compatible(profile.CipherSuites) {
						c.NextProtos = []string{"http/1.1"}
					}
				},
			},
		}
		log.Info("serving metrics HTTPS on :8445", "profile", profile.String())
	}

	// Create a new Cmd to provide shared dependencies and start components
	log.Info("setting up manager")
	mgr, err := manager.New(cfg, manager.Options{
		Metrics: metricsOptions,
	})
	if err != nil {
		log.Error(err, "unable to set up overall controller manager")
		os.Exit(1)
	}

	log.Info("Registering Components.")

	// Setup Scheme for all resources
	log.Info("setting up scheme")
	if err := apis.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "unable to add K8s APIs to scheme")
		os.Exit(1)
	}
	if err := storagev1.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "unable to add storage APIs to scheme")
		os.Exit(1)
	}
	if err := net.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "unable to add CNI APIs to scheme")
		os.Exit(1)
	}
	if err := cnv.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "unable to add kubevirt APIs to scheme")
		os.Exit(1)
	}
	if err := cdi.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "unable to add kubevirt CDI APIs to scheme")
		os.Exit(1)
	}
	if err := export.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "unable to add kubevirt export APIs to scheme")
		os.Exit(1)
	}
	if err := template.Install(mgr.GetScheme()); err != nil {
		log.Error(err, "proceeding without optional OpenShift template APIs")
	}
	if err := instancetype.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "proceeding without optional kubevirt instance type APIs")
	}
	if err := multicluster.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "proceeding without optional multicluster APIs.")
	}
	if err := snapshotv1.AddToScheme(mgr.GetScheme()); err != nil {
		log.Error(err, "proceeding without optional CSI snapshot APIs")
	}
	if Settings.OpenShift {
		if err := route.Install(mgr.GetScheme()); err != nil {
			log.Error(err, "unable to add route APIs to scheme")
			os.Exit(1)
		}
	}
	// Setup all Controllers
	log.Info("Setting up controller")
	if err := controller.AddToManager(mgr); err != nil {
		log.Error(err, "unable to register controllers to the manager")
		os.Exit(1)
	}
	log.Info("setting up webhooks")
	if err := webhook.AddToManager(mgr); err != nil {
		log.Error(err, "unable to register webhooks to the manager")
		os.Exit(1)
	}
	// Start the Cmd
	log.Info("Starting the Cmd.")
	if err := mgr.Start(signals.SetupSignalHandler()); err != nil {
		log.Error(err, "unable to run the manager")
		os.Exit(1)
	}
}

// Build and start profiler.
func profiler() (profiler interface{ Stop() }) {
	var kind func(*profile.Profile)
	switch Settings.Kind {
	case settings.ProfileCpu:
		kind = profile.CPUProfile
	case settings.ProfileMutex:
		kind = profile.MutexProfile
	default:
		kind = profile.MemProfile
	}
	if len(Settings.Path) == 0 {
		return
	}
	settings := Settings.Profiler
	log = log.WithValues(
		"duration",
		settings.Duration,
		"kind",
		settings.Kind,
		"path",
		Settings.Path)
	profiler = profile.Start(
		profile.ProfilePath(settings.Path),
		profile.NoShutdownHook,
		kind)
	log.Info("Profiler started.")
	if settings.Duration > 0 {
		go func() {
			time.Sleep(settings.Duration)
			profiler.Stop()
			log.Info("Profiler stopped.")
		}()
	}

	return
}
