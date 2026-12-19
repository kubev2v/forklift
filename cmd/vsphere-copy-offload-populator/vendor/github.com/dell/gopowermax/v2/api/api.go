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

package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dell/csmlog"
	types "github.com/dell/gopowermax/v2/types/v100"
)

// constants
const (
	HeaderKeyAccept                       = "Accept"
	HeaderKeyContentType                  = "Content-Type"
	HeaderValContentTypeJSON              = "application/json"
	headerValContentTypeBinaryOctetStream = "binary/octet-stream"
)

var (
	errNewClient = errors.New("missing endpoint")
	errSysCerts  = errors.New("Unable to initialize cert pool from system")
)

// Client is an API client.
type Client interface {
	GetHTTPClient() *http.Client

	// Do sends an HTTP request to the API.
	Do(
		ctx context.Context,
		method, path string,
		body, resp interface{}) error

	// DoWithHeaders sends an HTTP request to the API.
	DoWithHeaders(
		ctx context.Context,
		method, path string,
		headers map[string]string,
		body, resp interface{}) error

	// DoandGetREsponseBody sends an HTTP reqeust to the API and returns
	// the raw response body
	DoAndGetResponseBody(
		ctx context.Context,
		method, path string,
		headers map[string]string,
		body interface{}) (*http.Response, error)

	// Get sends an HTTP request using the GET method to the API.
	Get(
		ctx context.Context,
		path string,
		headers map[string]string,
		resp interface{}) error

	// Post sends an HTTP request using the POST method to the API.
	Post(
		ctx context.Context,
		path string,
		headers map[string]string,
		body, resp interface{}) error

	// Put sends an HTTP request using the PUT method to the API.
	Put(
		ctx context.Context,
		path string,
		headers map[string]string,
		body, resp interface{}) error

	// Delete sends an HTTP request using the DELETE method to the API.
	Delete(
		ctx context.Context,
		path string,
		headers map[string]string,
		resp interface{}) error

	// SetToken sets the bearer token used in the Authorization header of every request
	SetToken(token string)

	// GetToken gets the Auth token for the HTTP client
	GetToken() string

	// SetCustomHTTPHeaders sets custom HTTP headers that will be sent with every request
	SetCustomHTTPHeaders(headers http.Header)

	// GetCustomHTTPHeaders returns the current custom HTTP headers
	GetCustomHTTPHeaders() http.Header

	// ParseJSONError parses the JSON in r into an error object
	ParseJSONError(r *http.Response) error

	// SetRequestObserver registers a callback for HTTP request observations
	SetRequestObserver(observer RequestObserver)
}

// SafeHeader provides thread-safe access to HTTP headers.
type SafeHeader struct {
	mu     *sync.RWMutex
	header http.Header
}

// NewSafeHeader returns a new thread-safe header container.
func NewSafeHeader() *SafeHeader {
	return &SafeHeader{
		mu:     &sync.RWMutex{},
		header: make(http.Header),
	}
}

// SetHeader replaces the stored headers with a clone of h.
func (s *SafeHeader) SetHeader(h http.Header) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.header = h.Clone()
}

// GetHeader returns a safe copy of the stored headers.
func (s *SafeHeader) GetHeader() http.Header {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.header.Clone()
}

type client struct {
	http              *http.Client
	host              string
	tokenMu           sync.RWMutex
	token             string
	showHTTP          bool
	debug             bool
	customHTTPHeaders *SafeHeader
	requestObserver   RequestObserver
}

// ClientOptions are options for the API client.
type ClientOptions struct {
	// Insecure is a flag that indicates whether or not to supress SSL errors.
	Insecure bool

	// UseCerts is a flag that indicates whether system certs should be loaded
	UseCerts bool

	// Timeout specifies a time limit for requests made by this client.
	Timeout time.Duration

	// ShowHTTP is a flag that indicates whether or not HTTP requests and
	// responses should be logged to stdout
	ShowHTTP bool

	// CertFile is the path to the reverseproxy tls certificate file
	CertFile string
}

// RequestObservation captures a single REST request outcome.
type RequestObservation struct {
	Method     string
	Endpoint   string
	StatusCode int
	Duration   time.Duration
	Err        error
}

// RequestObserver receives request observations without importing metrics code.
type RequestObserver interface {
	ObservePowerMaxRequest(RequestObservation)
}

// New returns a new API client.
func New(
	host string,
	opts ClientOptions,
	debug bool,
) (Client, error) {
	if host == "" {
		return nil, errNewClient
	}

	host = strings.Replace(host, "/api", "", 1)

	c := &client{
		http:              &http.Client{},
		host:              host,
		customHTTPHeaders: NewSafeHeader(),
	}

	if opts.Timeout != 0 {
		c.http.Timeout = opts.Timeout
	}

	if opts.Insecure {
		c.http.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				InsecureSkipVerify: true, // #nosec G402
			},
		}
	} else {
		// Loading system certs by default if insecure is set to false
		// TODO: Check if we need to remove references to UseCerts from the code
		pool, err := x509.SystemCertPool()
		if err != nil {
			return nil, errSysCerts
		}
		if opts.CertFile != "" {
			revProxyCert, err := os.ReadFile(opts.CertFile)
			if err != nil {
				csmlog.Error("Unable to read certificate file: " + err.Error())
				return nil, err
			}
			if ok := pool.AppendCertsFromPEM(revProxyCert); !ok {
				csmlog.Error("Failed to append reverse proxy certificate to pool")
				return nil, errors.New("failed to append reverse proxy certificate to pool")
			}
		}
		c.http.Transport = &http.Transport{
			// #nosec G402
			TLSClientConfig: &tls.Config{
				RootCAs:            pool,
				InsecureSkipVerify: false,
			},
		}
	}

	if opts.ShowHTTP {
		c.showHTTP = true
	}

	c.debug = debug

	return c, nil
}

func (c *client) GetHTTPClient() *http.Client {
	return c.http
}

func (c *client) Get(
	ctx context.Context,
	path string,
	headers map[string]string,
	resp interface{},
) error {
	return c.DoWithHeaders(
		ctx, http.MethodGet, path, headers, nil, resp)
}

func (c *client) Post(
	ctx context.Context,
	path string,
	headers map[string]string,
	body, resp interface{},
) error {
	return c.DoWithHeaders(
		ctx, http.MethodPost, path, headers, body, resp)
}

func (c *client) Put(
	ctx context.Context,
	path string,
	headers map[string]string,
	body, resp interface{},
) error {
	return c.DoWithHeaders(
		ctx, http.MethodPut, path, headers, body, resp)
}

func (c *client) Delete(
	ctx context.Context,
	path string,
	headers map[string]string,
	resp interface{},
) error {
	return c.DoWithHeaders(
		ctx, http.MethodDelete, path, headers, nil, resp)
}

func (c *client) Do(
	ctx context.Context,
	method, path string,
	body, resp interface{},
) error {
	return c.DoWithHeaders(ctx, method, path, nil, body, resp)
}

func beginsWithSlash(s string) bool {
	return s[0] == '/'
}

func endsWithSlash(s string) bool {
	return s[len(s)-1] == '/'
}

func (c *client) DoWithHeaders(
	ctx context.Context,
	method, uri string,
	headers map[string]string,
	body, resp interface{},
) error {
	res, err := c.DoAndGetResponseBody(
		ctx, method, uri, headers, body)
	if err != nil {
		return err
	}
	defer res.Body.Close() // #nosec G307

	// parse the response
	switch {
	case res == nil:
		return nil
	case res.StatusCode >= 200 && res.StatusCode <= 299:
		if resp == nil {
			return nil
		}
		dec := json.NewDecoder(res.Body)
		if err = dec.Decode(resp); err != nil && err != io.EOF {
			csmlog.Errorf("Unable to decode response into %+v: %v", resp, err)
			return err
		}
	default:
		return c.ParseJSONError(res)
	}

	return nil
}

func (c *client) DoAndGetResponseBody(
	ctx context.Context,
	method, uri string,
	headers map[string]string,
	body interface{},
) (*http.Response, error) {
	var (
		err                error
		req                *http.Request
		res                *http.Response
		ubf                = &bytes.Buffer{}
		luri               = len(uri)
		hostEndsWithSlash  = endsWithSlash(c.host)
		uriBeginsWithSlash = beginsWithSlash(uri)
	)
	start := time.Now()

	ubf.WriteString(c.host)

	if !hostEndsWithSlash && (luri > 0) {
		ubf.WriteString("/")
	}

	if luri > 0 {
		if uriBeginsWithSlash {
			ubf.WriteString(uri[1:])
		} else {
			ubf.WriteString(uri)
		}
	}

	u, err := url.Parse(ubf.String())
	if err != nil {
		return nil, err
	}

	var isContentTypeSet bool

	// marshal the message body (assumes json format)
	if r, ok := body.(io.ReadCloser); ok {
		req, err = http.NewRequest(method, u.String(), r)
		defer r.Close() // #nosec G307
		if v, ok := headers[HeaderKeyContentType]; ok {
			req.Header.Set(HeaderKeyContentType, v)
		} else {
			req.Header.Set(
				HeaderKeyContentType, headerValContentTypeBinaryOctetStream)
		}
		isContentTypeSet = true
	} else if body != nil {
		buf := &bytes.Buffer{}
		enc := json.NewEncoder(buf)
		if err = enc.Encode(body); err != nil {
			return nil, err
		}
		req, err = http.NewRequest(method, u.String(), buf)
		if v, ok := headers[HeaderKeyContentType]; ok {
			req.Header.Set(HeaderKeyContentType, v)
		} else {
			req.Header.Set(HeaderKeyContentType, HeaderValContentTypeJSON)
		}
		isContentTypeSet = true
	} else {
		req, err = http.NewRequest(method, u.String(), nil)
	}

	if err != nil {
		return nil, err
	}

	if !isContentTypeSet {
		isContentTypeSet = req.Header.Get(HeaderKeyContentType) != ""
	}

	// add headers to the request
	addMetaData(headers, body)
	for header, value := range headers {
		if header == HeaderKeyContentType && isContentTypeSet {
			continue
		}
		req.Header.Add(header, value)
	}

	// set the auth token
	if token := c.GetToken(); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	// add custom HTTP headers
	for key, values := range c.customHTTPHeaders.GetHeader() {
		for _, elem := range values {
			req.Header.Add(key, elem)
		}
	}

	if c.showHTTP {
		logRequest(ctx, req, c.doLog)
	}

	// send the request
	req = req.WithContext(ctx)
	if res, err = c.http.Do(req); err != nil { // #nosec G704 -- URL is constructed from the configured host endpoint, not user input
		c.observeRequest(method, u.Path, 0, err, time.Since(start))
		return nil, err
	}

	c.observeRequest(method, u.Path, res.StatusCode, nil, time.Since(start))

	if c.showHTTP {
		logResponse(ctx, res, c.doLog)
	}

	return res, err
}

func (c *client) SetToken(token string) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	c.token = token
}

func (c *client) GetToken() string {
	c.tokenMu.RLock()
	defer c.tokenMu.RUnlock()
	return c.token
}

// SetCustomHTTPHeaders registers headers which will be sent with every request.
func (c *client) SetCustomHTTPHeaders(headers http.Header) {
	c.customHTTPHeaders.SetHeader(headers)
}

// GetCustomHTTPHeaders returns the current custom HTTP headers.
func (c *client) GetCustomHTTPHeaders() http.Header {
	return c.customHTTPHeaders.GetHeader()
}

// SetRequestObserver registers the callback for capturing HTTP request metadata.
func (c *client) SetRequestObserver(observer RequestObserver) {
	c.requestObserver = observer
}

func (c *client) ParseJSONError(r *http.Response) error {
	jsonError := &types.Error{}
	if err := json.NewDecoder(r.Body).Decode(jsonError); err != nil {
		if err != nil {
			jsonError.HTTPStatusCode = r.StatusCode
			jsonError.Message = http.StatusText(r.StatusCode)
			return jsonError
		}
	}

	jsonError.HTTPStatusCode = r.StatusCode
	if jsonError.Message == "" {
		jsonError.Message = r.Status
	}

	return jsonError
}

func (c *client) observeRequest(method, endpoint string, statusCode int, err error, duration time.Duration) {
	if c.requestObserver == nil {
		return
	}
	obs := RequestObservation{
		Method:     method,
		Endpoint:   endpoint,
		StatusCode: statusCode,
		Duration:   duration,
		Err:        err,
	}

	// Add panic protection
	func() {
		defer func() {
			if r := recover(); r != nil {
				// Log observer panic but don't crash client
				csmlog.Warnf("PowerMax observer panic: %v", r)
			}
		}()
		c.requestObserver.ObservePowerMaxRequest(obs)
	}()
}

func (c *client) doLog(
	l func(args ...interface{}),
	msg string,
) {
	if c.debug {
		l(msg)
	}
}

func addMetaData(headers map[string]string, body interface{}) {
	if headers == nil || body == nil {
		return
	}
	// If the body contains a MetaData method, extract the data
	// and add as HTTP headers.
	if usgp, ok := interface{}(body).(interface {
		MetaData() http.Header
	}); ok {
		for k := range usgp.MetaData() {
			headers[k] = usgp.MetaData().Get(k)
		}
	}
}
