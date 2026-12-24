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

package forklift_api

import (
	"context"
	"fmt"
	"net/http"
	"os"

	"github.com/kubev2v/forklift/pkg/forklift-api/services"
	webhooks "github.com/kubev2v/forklift/pkg/forklift-api/webhooks"
	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// Default port that forklift-api listens on.
	defaultPort = 443

	// Default address that forklift-api listens on.
	defaultHost = "0.0.0.0"
)

var log = logging.WithName("forklift-api")

type ForkliftApi interface {
	Execute() error
}

type forkliftAPIApp struct {
	Name        string
	BindAddress string
	Port        int
	client      client.Client
}

func NewForkliftApi(client client.Client) ForkliftApi {

	app := &forkliftAPIApp{}
	app.BindAddress = defaultHost
	app.Port = defaultPort
	app.client = client

	return app
}

func (app *forkliftAPIApp) Execute() error {
	// Resolve the cluster TLS profile once (apiserver CR on OpenShift,
	// FORKLIFT_TLS_PROFILE on vanilla Kubernetes). Never fails: falls back
	// to the Intermediate profile.
	profile := clusterprofile.ResolveWithClient(context.Background(), app.client)
	log.Info("resolved TLS profile", "profile", profile.String())

	webhooksMux := http.NewServeMux()
	webhooks.RegisterMutatingWebhooks(webhooksMux, app.client)
	webhooks.RegisterValidatingWebhooks(webhooksMux, app.client)
	servicesMux := http.NewServeMux()
	services.RegisterServices(servicesMux, app.client, profile)

	// Build both servers up front so a broken serving certificate fails
	// before anything is served (fail fast, clear logs).
	webhooksServer, err := newTLSServer(":8443", webhooksMux, profile, os.Getenv("API_TLS_CERTIFICATE"), os.Getenv("API_TLS_KEY"))
	if err != nil {
		return err
	}
	servicesServer, err := newTLSServer(":8444", servicesMux, profile, os.Getenv("SERVICES_TLS_CERTIFICATE"), os.Getenv("SERVICES_TLS_KEY"))
	if err != nil {
		return err
	}

	errs := make(chan error, 2)
	log.Info("start serving webhooks", "address", ":8443")
	go func() { errs <- webhooksServer.ListenAndServeTLS("", "") }()
	log.Info("start serving services", "address", ":8444")
	go func() { errs <- servicesServer.ListenAndServeTLS("", "") }()
	return <-errs
}

// newTLSServer builds an HTTPS server for one listener.
func newTLSServer(addr string, handler http.Handler, profile *clusterprofile.Profile, certFile, keyFile string) (*http.Server, error) {
	cfg, err := tlsconfig.Server(tlsconfig.Options{
		Profile:  profile,
		CertFile: certFile,
		KeyFile:  keyFile,
	})
	if err != nil {
		return nil, fmt.Errorf("forklift-api: failed to configure TLS for %s: %w", addr, err)
	}
	return tlsconfig.NewServer(addr, handler, cfg), nil
}
