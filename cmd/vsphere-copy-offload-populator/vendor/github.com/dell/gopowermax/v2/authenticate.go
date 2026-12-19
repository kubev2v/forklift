/*
 Copyright © 2020-2026 Dell Inc. or its subsidiaries. All Rights Reserved.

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

package pmax

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/dell/csmlog"
	"github.com/dell/gopowermax/v2/api"
	v100 "github.com/dell/gopowermax/v2/types/v100"
)

// versionState holds the Unisphere version details detected by Authenticate().
// It is referenced by pointer from Client so that the shallow copies returned by
// WithSymmetrixID share a single instance, and so that Client itself stays
// copyable (a by-value mutex would make copying it a vet error).
// mu also guards the connection state Authenticate() commits on Client (version,
// headers and configConnect), so that those fields and details change together
// and readers never observe a mix of old and new values.
type versionState struct {
	mu      sync.RWMutex
	details v100.VersionDetails
	// authMu serializes Authenticate() calls; it is held for the whole call and is
	// never taken by request paths.
	authMu sync.Mutex
}

// rLock takes the read lock and returns its unlock func. It is a no-op on a nil
// receiver, for Clients built directly as &Client{} that have no state yet.
func (v *versionState) rLock() func() {
	if v == nil {
		return func() {}
	}
	v.mu.RLock()
	return v.mu.RUnlock
}

func (v *versionState) get() (v100.VersionDetails, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if v.details.APIVersion == "" {
		return v100.VersionDetails{}, false
	}
	// Return a copy to prevent external mutation
	return v.details, true
}

// Client is the callers handle to the pmax client library.
// Obtain a client by calling NewClient.
type Client struct {
	configConnect  *ConfigConnect
	api            api.Client
	allowedArrays  []string
	version        string
	symmetrixID    string
	contextTimeout time.Duration
	headers        clientHeaders
	// versionState is shared with every shallow copy made by WithSymmetrixID.
	versionState *versionState
}

type clientHeaders struct {
	accept          string
	contentType     string
	applicationType string
}

var (
	errNilReponse = errors.New("nil response from API")
	errBodyRead   = errors.New("error reading body")
	errNoLink     = errors.New("Error: problem finding link")
	debug, _      = strconv.ParseBool(os.Getenv("X_CSI_POWERMAX_DEBUG"))
	// PmaxTimeout is the timeout value for pmax calls.
	// If Unisphere fails to answer within this period, an error will be returned.
	defaultPmaxTimeout = 10 * time.Minute
)

// Authenticate and get API version.
// Authenticate is safe to call concurrently with requests and with other
// Authenticate calls on the same Client or on copies made by WithSymmetrixID.
// The version, headers, configConnect and detected details are committed in a
// single critical section; a request that begins afterwards uses the new values.
// A copy returned by WithSymmetrixID is a point-in-time snapshot, so a request
// issued through one sees a single consistent version for its whole duration.
// Requests issued directly on the Client while Authenticate commits may build
// their URL and headers on either side of the commit. While the version request
// is in flight the bearer token is cleared, so overlapping requests fall back to
// the Basic credentials that every request already carries.
func (c *Client) Authenticate(ctx context.Context, configConnect *ConfigConnect) error {
	if debug {
		csmlog.Debug(fmt.Sprintf("PowerMax debug: %v", debug))
	}

	// Clients built directly as &Client{} rather than via NewClientWithArgs have no
	// state yet. Initialization is not synchronized, so such a Client must be
	// authenticated once before being shared.
	if c.versionState == nil {
		c.versionState = &versionState{}
	}
	c.versionState.authMu.Lock()
	defer c.versionState.authMu.Unlock()

	// Track whether the caller requested a specific version. Nothing on the client
	// is mutated until the version response has been validated, so a failed
	// Authenticate() leaves the client exactly as it was (SFR-4). The version
	// request below authenticates with the supplied credentials directly rather
	// than through c.configConnect, so deferring the assignment is safe.
	explicitVersion := configConnect.Version

	// The bearer token must be cleared for the version request, otherwise it would
	// override the Basic Authorization header. Restore it if Authenticate() fails so
	// that a failed call leaves the client unchanged.
	prevToken := c.api.GetToken()
	c.api.SetToken("")
	succeeded := false
	defer func() {
		if !succeeded {
			c.api.SetToken(prevToken)
		}
	}()
	basicAuthString := basicAuth(configConnect.Username, configConnect.Password)

	headers := make(map[string]string, 1)
	headers["Authorization"] = "Basic " + basicAuthString
	path := "univmax/restapi/" + "version"
	ctx, cancel := c.GetTimeoutContext(ctx)
	defer cancel()
	resp, err := c.api.DoAndGetResponseBody(ctx, http.MethodGet, path, headers, nil)
	if err != nil {
		csmlog.Error("Failed to get response: " + err.Error())
		return err
	}
	if resp == nil {
		return errNilReponse
	}
	// Close the body on every path, including the error returns below, so a
	// rejected version response does not leak the connection.
	defer resp.Body.Close() // #nosec G104

	// parse the response
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.api.ParseJSONError(resp)
	}

	// Parse version response to extract API version
	versionDetails := &v100.VersionDetails{}
	decoder := json.NewDecoder(resp.Body)
	if err = decoder.Decode(versionDetails); err != nil && err != io.EOF {
		return err
	}

	// Validate that the reported API version is present and numeric. When the
	// caller supplied an explicit version we cannot use the detected one anyway,
	// so an undeterminable version is only a diagnostic gap and must not break
	// callers that worked before dynamic detection was introduced. With no
	// explicit version there is nothing to fall back to, so this is fatal.
	versionErr := validateAPIVersion(versionDetails.APIVersion)
	if versionErr != nil && explicitVersion == "" {
		return versionErr
	}

	// Everything below commits state and cannot fail.
	version := explicitVersion
	switch {
	case versionErr != nil:
		csmlog.Warn(fmt.Sprintf("Unisphere did not report a usable api_version, continuing with explicit API version %s: %v", explicitVersion, versionErr))
	case explicitVersion == "":
		// No version requested: adopt the one Unisphere reports.
		version = versionDetails.APIVersion
		csmlog.Debug(fmt.Sprintf("Detected array version: %s, using API version: %s", versionDetails.APIVersion, version))
	default:
		// Keep the explicit version the caller asked for; only log the detected one.
		csmlog.Debug(fmt.Sprintf("Detected array version: %s, using explicit API version: %s", versionDetails.APIVersion, version))
	}

	acceptHeader := fmt.Sprintf("%s;version=%s", api.HeaderValContentTypeJSON, version)
	configConnect.Version = version

	// Commit everything at once so readers see either the old or the new state.
	// The details are shared with the shallow copies made by WithSymmetrixID.
	c.versionState.mu.Lock()
	if versionErr == nil {
		c.versionState.details = *versionDetails
	}
	c.configConnect = configConnect
	c.version = version
	c.headers.accept = acceptHeader
	c.headers.contentType = acceptHeader
	c.versionState.mu.Unlock()

	succeeded = true
	csmlog.Info("authentication successful")
	return nil
}

// validateAPIVersion reports whether the api_version reported by Unisphere can be
// used as a REST API version. Failures wrap ErrUnknownAPIVersion so callers can
// distinguish an undeterminable version (permanent) from a transport, HTTP or
// credential failure (transient) with errors.Is.
// The value must be the canonical form of a positive integer (no sign, no leading
// zeros), because it is copied verbatim into media-type headers and URL paths.
func validateAPIVersion(apiVersion string) error {
	if apiVersion == "" {
		return fmt.Errorf("%w: api_version field is empty", ErrUnknownAPIVersion)
	}
	n, err := strconv.Atoi(apiVersion)
	if err != nil {
		return fmt.Errorf("%w: api_version %q is not numeric", ErrUnknownAPIVersion, apiVersion)
	}
	if n <= 0 || strconv.Itoa(n) != apiVersion {
		return fmt.Errorf("%w: api_version %q is not a canonical positive integer", ErrUnknownAPIVersion, apiVersion)
	}
	return nil
}

// GetTimeoutContext sets up a timeout of time PmaxTimeout for the returned context.
// The user caller should call the cancel function that is returned.
func (c *Client) GetTimeoutContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, c.contextTimeout)
	return ctx, cancel
}

// Generate the base 64 Authorization string from username / password
func basicAuth(username, password string) string {
	auth := username + ":" + password
	return base64.StdEncoding.EncodeToString([]byte(auth))
}

// NewClient returns a new Client, which is of interface type Pmax.
// The Client holds state for the connection.
// Thhe following environment variables define the connection:
//
//	CSI_POWERMAX_ENDPOINT - A URL of the form https://1.2.3.4:8443
//	CSI_POWERMAX_VERSION - should not be used. Defines a particular form of versioning.
//	CSI_APPLICATION_NAME - Application name which will be used for registering the application with Unisphere REST APIs
//	CSI_POWERMAX_INSECURE - A boolean indicating whether unvalidated certificates can be accepted. Defaults to true.
//	CSI_POWERMAX_USECERTS - Indicates whether to use certificates at all. Defaults to true.
func NewClient() (client Pmax, err error) {
	return NewClientWithArgs(
		os.Getenv("CSI_POWERMAX_ENDPOINT"),
		os.Getenv("CSI_APPLICATION_NAME"),
		os.Getenv("CSI_POWERMAX_INSECURE") == "true",
		os.Getenv("CSI_POWERMAX_USECERTS") == "true",
		"")
}

// NewClientWithArgs allows the user to specify the endpoint, version, application name, insecure boolean, and useCerts boolean
// as direct arguments rather than receiving them from the enviornment. See NewClient().
func NewClientWithArgs(
	endpoint string,
	applicationName string,
	insecure,
	useCerts bool,
	certFile string,
) (client Pmax, err error) {
	contextTimeout := defaultPmaxTimeout
	if timeoutStr := os.Getenv("X_CSI_UNISPHERE_TIMEOUT"); timeoutStr != "" {
		if timeout, err := time.ParseDuration(timeoutStr); err != nil {
			csmlog.Error("Unable to parse Unisphere timeout: " + err.Error())
		} else {
			contextTimeout = timeout
		}
	}

	fields := map[string]interface{}{
		"endpoint":        endpoint,
		"applicationName": applicationName,
		"insecure":        insecure,
		"useCerts":        useCerts,
		"version":         DefaultAPIVersion,
		"debug":           debug,
	}

	csmlog.WithFields(fields).Debug("pmax client init")

	if endpoint == "" {
		csmlog.WithFields(fields).Error("endpoint is required")
		return nil, fmt.Errorf("Endpoint must be supplied, e.g. https://1.2.3.4:8443")
	}

	opts := api.ClientOptions{
		Insecure: insecure,
		UseCerts: useCerts,
		ShowHTTP: debug,
		CertFile: certFile,
	}

	ac, err := api.New(endpoint, opts, debug)
	if err != nil {
		csmlog.Error("Unable to create HTTP client: " + err.Error())
		return nil, err
	}

	acceptHeader := fmt.Sprintf("%s;version=%s", api.HeaderValContentTypeJSON, DefaultAPIVersion)

	client = &Client{
		api: ac,
		configConnect: &ConfigConnect{
			Version: DefaultAPIVersion,
		},
		allowedArrays:  []string{},
		version:        DefaultAPIVersion,
		contextTimeout: contextTimeout,
		headers: clientHeaders{
			accept:          acceptHeader,
			contentType:     acceptHeader,
			applicationType: applicationName,
		},
		versionState: &versionState{},
	}

	return client, nil
}

// WithSymmetrixID returns a shallow copy of the client with the default array set,
// leaving the receiver untouched. Callers rely on this: a single Client is shared
// across every array managed by a driver, so mutating the receiver would let
// concurrent callers overwrite each other's symmetrix ID. The copy shares the HTTP
// client and the detected version state with the receiver.
func (c *Client) WithSymmetrixID(symmetrixID string) Pmax {
	unlock := c.versionState.rLock()
	client := *c
	unlock()
	client.symmetrixID = symmetrixID
	return &client
}

// SetContextTimeout sets the context timeout value for the API requests
func (c *Client) SetContextTimeout(timeout time.Duration) Pmax {
	c.contextTimeout = timeout
	return c
}

func (c *Client) getDefaultHeaders() map[string]string {
	defer c.versionState.rLock()()
	headers := make(map[string]string)
	headers["Accept"] = c.headers.accept
	if c.headers.applicationType != "" {
		headers["Application-Type"] = c.headers.applicationType
	}
	headers["Content-Type"] = c.headers.contentType
	basicAuthString := basicAuth(c.configConnect.Username, c.configConnect.Password)
	headers["Authorization"] = "Basic " + basicAuthString
	if c.symmetrixID != "" {
		headers["symid"] = c.symmetrixID
	}
	return headers
}

// GetHTTPClient will return an underlying http client
func (c *Client) GetHTTPClient() *http.Client {
	return c.api.GetHTTPClient()
}

// SetToken sets the bearer token used in the Authorization header of every request
func (c *Client) SetToken(token string) {
	c.api.SetToken(token)
}

// SetCustomHTTPHeaders sets custom HTTP headers that will be sent with every request
func (c *Client) SetCustomHTTPHeaders(headers http.Header) {
	c.api.SetCustomHTTPHeaders(headers)
}

// GetCustomHTTPHeaders returns the current custom HTTP headers
func (c *Client) GetCustomHTTPHeaders() http.Header {
	return c.api.GetCustomHTTPHeaders()
}

// SetRequestObserver registers the observer with the underlying API client.
func (c *Client) SetRequestObserver(observer api.RequestObserver) {
	c.api.SetRequestObserver(observer)
}

// DetectedVersionDetails returns a copy of the version details from the most recent
// successful Authenticate() call. Returns (zero, false) if Authenticate() has not yet
// succeeded, or if Unisphere did not report a usable api_version. This method is safe
// to call concurrently with Authenticate(), and on a copy returned by WithSymmetrixID.
func (c *Client) DetectedVersionDetails() (v100.VersionDetails, bool) {
	if c.versionState == nil {
		return v100.VersionDetails{}, false
	}
	return c.versionState.get()
}
