package nutanix

import (
	"context"
	"net/http"
	liburl "net/url"
	libpath "path"
	"sync"
	"sync/atomic"
	"time"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/nutanix"
	nutanixweb "github.com/kubev2v/forklift/pkg/lib/client/nutanix"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Settings
const (
	// Retry interval.
	RetryInterval = 5 * time.Second
	// Refresh interval.
	RefreshInterval = 10 * time.Second
	// Default timeout for the HTTP client
	DefaultClientTimeout = 30 * time.Second
)

// Phases
const (
	Started = ""
	Load    = "load"
	Loaded  = "loaded"
	Parity  = "parity"
	Refresh = "refresh"
)

// Nutanix data collector.
type Collector struct {
	// Provider
	provider *api.Provider
	// DB client.
	db libmodel.DB
	// Logger.
	log logging.LevelLogger
	// has parity. Atomic: written by the run loop goroutine and read by
	// reconcilers and the inventory web handler through HasParity().
	parity atomic.Bool
	// REST client.
	client *Client
	// cancel function.
	cancel func()
	// Set when collection stopped because Prism rejected the credentials.
	authMu  sync.Mutex
	authErr error
	// Phase
	phase string
	// Context
	ctx context.Context
}

// New collector.
func New(db libmodel.DB, provider *api.Provider, secret *core.Secret) (r *Collector) {
	log := logging.WithName("collector|nutanix").WithValues(
		"provider",
		libpath.Join(
			provider.GetNamespace(),
			provider.GetName()))
	clientLog := logging.WithName("client|nutanix").WithValues(
		"provider",
		libpath.Join(
			provider.GetNamespace(),
			provider.GetName()))

	var err error
	clientTimeout := DefaultClientTimeout
	if timeout, ok := provider.Spec.Settings["nutanixClientTimeout"]; ok {
		if clientTimeout, err = time.ParseDuration(timeout); err != nil {
			log.Error(err, "Couldn't parse timeout, falling back to default")
			clientTimeout = DefaultClientTimeout
		}
	}
	r = &Collector{
		client: &Client{
			url:           provider.Spec.URL,
			secret:        secret,
			settings:      provider.Spec.Settings,
			log:           clientLog,
			clientTimeout: clientTimeout,
		},
		provider: provider,
		db:       db,
		log:      log,
	}

	return
}

// The name.
func (r *Collector) Name() string {
	url, err := liburl.Parse(r.client.url)
	if err == nil {
		return url.Host
	}

	return r.client.url
}

// The owner.
func (r *Collector) Owner() meta.Object {
	return r.provider
}

// Get the DB.
func (r *Collector) DB() libmodel.DB {
	return r.db
}

// Reset.
func (r *Collector) Reset() {
	r.parity.Store(false)
}

// AuthFailure returns the error that stopped collection after Prism rejected
// the credentials, or nil if collection has not stopped for that reason.
func (r *Collector) AuthFailure() error {
	r.authMu.Lock()
	defer r.authMu.Unlock()
	return r.authErr
}

// StopForAuthFailure stops collection after Prism rejected the credentials.
// Retrying would only make more failed login attempts, which can lock the
// account, so the collector stays stopped. It is replaced when the provider
// Secret or spec changes.
func (r *Collector) StopForAuthFailure(err error) {
	r.authMu.Lock()
	if r.authErr == nil {
		r.authErr = err
		r.log.Error(err, "Authentication failed; stopping inventory collection until the provider credentials change.")
	}
	r.authMu.Unlock()

	r.parity.Store(false)
	if r.cancel != nil {
		r.cancel()
	}
}

func isAuthFailure(err error) bool {
	status, ok := nutanixweb.StatusCode(err)
	return ok && status == http.StatusUnauthorized
}

// Has parity. Reports false once collection has stopped for an auth failure,
// even if an in-flight refresh was cancelled externally and raced with the
// phase that published parity.
func (r *Collector) HasParity() bool {
	return r.parity.Load() && r.AuthFailure() == nil
}

// Follow link.
// Not applicable for Nutanix - the API returns complete objects.
func (r *Collector) Follow(moRef interface{}, p []string, dst interface{}) error {
	return liberr.New("not implemented")
}

// Version - not implemented for Nutanix.
func (r *Collector) Version() (_, _, _, _ string, err error) {
	return
}

// Test connect/logout.
func (r *Collector) Test() (status int, err error) {
	status, err = r.client.connect()
	if err != nil {
		return
	}
	if status != http.StatusOK {
		err = liberr.New("connection test failed", "status", status)
	}

	return
}

// Start the collector.
func (r *Collector) Start() error {
	r.ctx, r.cancel = context.WithCancel(context.Background())
	start := func() {
		defer func() {
			r.log.Info("Stopped.")
		}()
		for {
			if !r.canceled() {
				_ = r.run()
			} else {
				return
			}
		}
	}

	go start()

	return nil
}

// Check if canceled.
func (r *Collector) canceled() (done bool) {
	select {
	case <-r.ctx.Done():
		done = true
	default:
	}

	return
}

// Run the current phase.
func (r *Collector) run() (err error) {
	r.log.V(3).Info(
		"Running.",
		"phase",
		r.phase)
	switch r.phase {
	case Started:
		r.phase = Load
	case Load:
		err = r.collect()
		if err == nil {
			r.phase = Loaded
			r.log.Info("Initial load completed.")
		}
	case Loaded:
		r.phase = Parity
	case Parity:
		r.phase = Refresh
		if r.AuthFailure() == nil {
			r.parity.Store(true)
			r.log.Info("Initial parity achieved.")
		}
	case Refresh:
		err = r.collect()
		if err == nil && r.AuthFailure() == nil {
			r.parity.Store(true)
			time.Sleep(RefreshInterval)
		} else {
			r.parity.Store(false)
		}
	default:
		err = liberr.New("Phase unknown.")
	}
	if isAuthFailure(err) {
		r.StopForAuthFailure(err)
		return
	}
	if err != nil {
		r.log.Error(
			err,
			"Failed.",
			"phase",
			r.phase)
		time.Sleep(RetryInterval)
	}

	return
}

// Shutdown the collector.
func (r *Collector) Shutdown() {
	r.log.Info("Shutdown.")
	if r.cancel != nil {
		r.cancel()
	}
}

// Collect all inventory resources.
func (r *Collector) collect() (err error) {
	if _, err = r.client.connect(); err != nil {
		return err
	}

	mark := time.Now()

	// Collect all resources
	fns := []func() error{
		r.clusters,
		r.hosts,
		r.networks,
		r.storageContainers,
		r.images,
		r.vms,
	}
	for _, f := range fns {
		err = f()
		if err != nil {
			return
		}
		if r.canceled() {
			return
		}
	}

	r.log.V(3).Info(
		"Collection completed.",
		"duration",
		time.Since(mark))

	return
}

// staleIDs returns the IDs present in existingIDs but absent from current.
func staleIDs(existingIDs []string, current map[string]bool) (stale []string) {
	for _, id := range existingIDs {
		if !current[id] {
			stale = append(stale, id)
		}
	}

	return
}

// Collect clusters.
func (r *Collector) clusters() (err error) {
	r.log.V(3).Info("Collecting clusters.")

	entities, err := r.client.listClusters()
	if err != nil {
		return
	}

	tx, err := r.db.Begin()
	if err != nil {
		return
	}
	defer func() {
		_ = tx.End()
	}()

	current := map[string]bool{}
	for _, entity := range entities {
		if r.canceled() {
			return
		}
		m := &model.Cluster{}
		entity.ApplyTo(m)
		current[m.ID] = true
		err = tx.Insert(m)
		if err != nil {
			return
		}
	}

	existing := []model.Cluster{}
	err = tx.List(&existing, libmodel.ListOptions{})
	if err != nil {
		return
	}
	existingIDs := make([]string, len(existing))
	for i := range existing {
		existingIDs[i] = existing[i].ID
	}
	for _, id := range staleIDs(existingIDs, current) {
		err = tx.Delete(&model.Cluster{Base: model.Base{ID: id}})
		if err != nil {
			return
		}
	}

	err = tx.Commit()
	if err != nil {
		return
	}

	r.log.V(3).Info("Clusters collected.", "count", len(entities))

	return
}

// Collect hosts.
func (r *Collector) hosts() (err error) {
	r.log.V(3).Info("Collecting hosts.")

	entities, err := r.client.listHosts()
	if err != nil {
		return
	}

	tx, err := r.db.Begin()
	if err != nil {
		return
	}
	defer func() {
		_ = tx.End()
	}()

	current := map[string]bool{}
	for _, entity := range entities {
		if r.canceled() {
			return
		}
		m := &model.Host{}
		entity.ApplyTo(m)
		current[m.ID] = true
		err = tx.Insert(m)
		if err != nil {
			return
		}
	}

	existing := []model.Host{}
	err = tx.List(&existing, libmodel.ListOptions{})
	if err != nil {
		return
	}
	existingIDs := make([]string, len(existing))
	for i := range existing {
		existingIDs[i] = existing[i].ID
	}
	for _, id := range staleIDs(existingIDs, current) {
		err = tx.Delete(&model.Host{Base: model.Base{ID: id}})
		if err != nil {
			return
		}
	}

	err = tx.Commit()
	if err != nil {
		return
	}

	r.log.V(3).Info("Hosts collected.", "count", len(entities))

	return
}

// Collect networks.
func (r *Collector) networks() (err error) {
	r.log.V(3).Info("Collecting networks.")

	entities, err := r.client.listSubnets()
	if err != nil {
		return
	}

	tx, err := r.db.Begin()
	if err != nil {
		return
	}
	defer func() {
		_ = tx.End()
	}()

	current := map[string]bool{}
	for _, entity := range entities {
		if r.canceled() {
			return
		}
		m := &model.Network{}
		entity.ApplyTo(m)
		current[m.ID] = true
		err = tx.Insert(m)
		if err != nil {
			return
		}
	}

	existing := []model.Network{}
	err = tx.List(&existing, libmodel.ListOptions{})
	if err != nil {
		return
	}
	existingIDs := make([]string, len(existing))
	for i := range existing {
		existingIDs[i] = existing[i].ID
	}
	for _, id := range staleIDs(existingIDs, current) {
		err = tx.Delete(&model.Network{Base: model.Base{ID: id}})
		if err != nil {
			return
		}
	}

	err = tx.Commit()
	if err != nil {
		return
	}

	r.log.V(3).Info("Networks collected.", "count", len(entities))

	return
}

// Collect storage containers.
func (r *Collector) storageContainers() (err error) {
	r.log.V(3).Info("Collecting storage containers.")

	entities, err := r.client.listStorageContainers()
	if err != nil {
		if isAuthFailure(err) {
			r.log.Error(err, "Storage container collection authentication failed")
			return err
		}
		// Storage endpoints are not uniformly available across Prism
		// versions and permission sets, so keep this best-effort for non-auth
		// failures. Revisit making storage fatal (or surfacing partial inventory
		// more explicitly) once endpoint coverage and permissions are verified.
		r.log.Error(err, "Storage container collection failed; continuing without storage inventory")
		return nil
	}

	tx, err := r.db.Begin()
	if err != nil {
		return
	}
	defer func() {
		_ = tx.End()
	}()

	current := map[string]bool{}
	for _, entity := range entities {
		if r.canceled() {
			return
		}
		m := &model.StorageContainer{}
		entity.ApplyTo(m)
		current[m.ID] = true
		err = tx.Insert(m)
		if err != nil {
			return
		}
	}

	existing := []model.StorageContainer{}
	err = tx.List(&existing, libmodel.ListOptions{})
	if err != nil {
		return
	}
	existingIDs := make([]string, len(existing))
	for i := range existing {
		existingIDs[i] = existing[i].ID
	}
	for _, id := range staleIDs(existingIDs, current) {
		err = tx.Delete(&model.StorageContainer{Base: model.Base{ID: id}})
		if err != nil {
			return
		}
	}

	err = tx.Commit()
	if err != nil {
		return
	}

	r.log.V(3).Info("Storage containers collected.", "count", len(entities))

	return
}

// Collect images.
func (r *Collector) images() (err error) {
	r.log.V(3).Info("Collecting images.")

	entities, err := r.client.listImages()
	if err != nil {
		return
	}

	tx, err := r.db.Begin()
	if err != nil {
		return
	}
	defer func() {
		_ = tx.End()
	}()

	current := map[string]bool{}
	for _, entity := range entities {
		if r.canceled() {
			return
		}
		m := &model.Image{}
		entity.ApplyTo(m)
		current[m.ID] = true
		err = tx.Insert(m)
		if err != nil {
			return
		}
	}

	existing := []model.Image{}
	err = tx.List(&existing, libmodel.ListOptions{})
	if err != nil {
		return
	}
	existingIDs := make([]string, len(existing))
	for i := range existing {
		existingIDs[i] = existing[i].ID
	}
	for _, id := range staleIDs(existingIDs, current) {
		err = tx.Delete(&model.Image{Base: model.Base{ID: id}})
		if err != nil {
			return
		}
	}

	err = tx.Commit()
	if err != nil {
		return
	}

	r.log.V(3).Info("Images collected.", "count", len(entities))

	return
}

// Collect VMs.
func (r *Collector) vms() (err error) {
	r.log.V(3).Info("Collecting VMs.")

	entities, err := r.client.listVMs()
	if err != nil {
		return
	}

	storageNames, networkNames, clusterNames, hostNames, err := r.vmLookupMaps()
	if err != nil {
		return
	}

	tx, err := r.db.Begin()
	if err != nil {
		return
	}
	defer func() {
		_ = tx.End()
	}()

	current := map[string]bool{}
	for _, entity := range entities {
		if r.canceled() {
			return
		}
		m := &model.VM{}
		entity.ApplyTo(m)
		enrichVM(m, storageNames, networkNames, clusterNames, hostNames)
		current[m.ID] = true
		err = tx.Insert(m)
		if err != nil {
			return
		}
	}

	existing := []model.VM{}
	err = tx.List(&existing, libmodel.ListOptions{})
	if err != nil {
		return
	}
	existingIDs := make([]string, len(existing))
	for i := range existing {
		existingIDs[i] = existing[i].ID
	}
	for _, id := range staleIDs(existingIDs, current) {
		err = tx.Delete(&model.VM{Base: model.Base{ID: id}})
		if err != nil {
			return
		}
	}

	err = tx.Commit()
	if err != nil {
		return
	}

	r.log.V(3).Info("VMs collected.", "count", len(entities))

	return
}

func (r *Collector) vmLookupMaps() (storageNames, networkNames, clusterNames, hostNames map[string]string, err error) {
	storageNames = map[string]string{}
	networkNames = map[string]string{}
	clusterNames = map[string]string{}
	hostNames = map[string]string{}

	storageList := []model.StorageContainer{}
	err = r.db.List(&storageList, libmodel.ListOptions{Detail: model.MaxDetail})
	if err != nil {
		return
	}
	for _, sc := range storageList {
		storageNames[sc.ID] = sc.Name
	}

	networkList := []model.Network{}
	err = r.db.List(&networkList, libmodel.ListOptions{Detail: model.MaxDetail})
	if err != nil {
		return
	}
	for _, network := range networkList {
		networkNames[network.ID] = network.Name
	}

	clusterList := []model.Cluster{}
	err = r.db.List(&clusterList, libmodel.ListOptions{Detail: model.MaxDetail})
	if err != nil {
		return
	}
	for _, cluster := range clusterList {
		clusterNames[cluster.ID] = cluster.Name
	}

	hostList := []model.Host{}
	err = r.db.List(&hostList, libmodel.ListOptions{Detail: model.MaxDetail})
	if err != nil {
		return
	}
	for _, host := range hostList {
		hostNames[host.ID] = host.Name
	}
	return
}
