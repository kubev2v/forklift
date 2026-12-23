/*
Copyright 2022 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Populator metrics endpoints. The volume-populator machinery scrapes
// https://<PodIP>:8443/metrics with InsecureSkipVerify to drive CR progress
// and completion metrics — these listeners must therefore stay
// PodIP-reachable HTTPS with a throwaway self-signed certificate. Nothing
// else scrapes them. The forklift-controller manager metrics are
// the served-to-Prometheus endpoint (HTTPS :8445).
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/klog/v2"

	"github.com/kubev2v/forklift/pkg/lib/clusterprofile"
	"github.com/kubev2v/forklift/pkg/lib/tlsconfig"
)

// StartPrometheusEndpoint serves /metrics on HTTPS :8443 on all pod interfaces
// (PodIP-reachable) with a throwaway self-signed certificate. The scraper
// (pkg/lib-volume-populator) skips verification.
func StartPrometheusEndpoint() {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	cfg, err := tlsconfig.SelfSigned(clusterprofile.FromEnv())
	if err != nil {
		klog.Errorf("Error building the metrics endpoint TLS configuration: %v", err)
		return
	}
	server := tlsconfig.NewServer(":8443", mux, cfg)
	go func() {
		if err := server.ListenAndServeTLS("", ""); err != nil {
			klog.Warningf("Error starting prometheus endpoint: %v", err)
			return
		}
	}()
}
