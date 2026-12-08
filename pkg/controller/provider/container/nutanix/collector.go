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
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Settings
const (
	// RetryInterval is the initial backoff between failed load/refresh
	// attempts. The backoff doubles on consecutive failures up to
	// MaxRetryInterval, so a Prism appliance that is slow or overloaded
	// (e.g. while a large migration is copying) is not hammered with
	// refresh attempts every few seconds.
	RetryInterval = 5 * time.Second
	// MaxRetryInterval caps the failure backoff.
	MaxRetryInterval = 60 * time.Second
	// RefreshInterval is the interval after a successful refresh.
	RefreshInterval = 10 * time.Second
	// RefreshFailureTolerance is how stale the last known good inventory may
	// get while refresh failures persist before parity is dropped (and the
	// provider goes NotReady). Brief Prism brownouts must not flip the
	// provider and fail in-flight migrations; the last known good inventory
	// is served instead. Measured from the last successful collection.
	// Keep it comfortably above the plan controller's blocker grace period
	// (default 5m) so a transient outage never fails a migration.
	RefreshFailureTolerance = 10 * time.Minute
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
	// Consecutive failed load/refresh streak and the time of the last
	// successful collection. Guards parity: once parity has been reached, it
	// is retained until the last known good inventory is older than
	// RefreshFailureTolerance, so a transient Prism brownout does not flip
	// the provider NotReady mid-migration. Staleness is measured from the
	// last success (not from the first failed attempt) because a single
	// collect() can itself block for minutes on per-request timeouts.
	// Guarded by stateMu (also written by Reset()).
	stateMu         sync.Mutex
	refreshFailures int
	lastSuccess     time.Time
	failureBackoff  time.Duration
	// REST client.
	client *Client
	// cancel function.
	cancel func()
	// Phase
	phase string
	// Context
	ctx context.Context
	// sleep, when set, replaces the production wait behavior. Tests stub it
	// out to avoid real delays; production leaves it nil so wait() can
	// select on the collector context.
	sleep func(time.Duration)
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
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.refreshFailures = 0
	r.lastSuccess = time.Time{}
	r.failureBackoff = 0
}

// Has parity.
func (r *Collector) HasParity() bool {
	return r.parity.Load()
}

// noteRefreshFailure records a failed load/refresh cycle and reports the
// length of the current failure streak and whether the last known good
// inventory is older than RefreshFailureTolerance (i.e. parity is no longer
// trustworthy and must be dropped). Staleness is measured from the last
// successful collection, so a collect() that blocks for minutes on
// per-request timeouts counts towards the budget.
func (r *Collector) noteRefreshFailure() (failures int, expired bool) {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.refreshFailures++
	return r.refreshFailures, r.lastSuccess.IsZero() || time.Since(r.lastSuccess) >= RefreshFailureTolerance
}

// noteRefreshSuccess resets the failure streak and backoff and records the
// time of the last successful collection.
func (r *Collector) noteRefreshSuccess() {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	r.refreshFailures = 0
	r.lastSuccess = time.Now()
	r.failureBackoff = 0
}

// wait sleeps for d, returning early when the collector context is
// cancelled. Tests stub r.sleep to avoid real delays.
func (r *Collector) wait(d time.Duration) {
	if r.sleep != nil {
		r.sleep(d)
		return
	}
	var done <-chan struct{}
	if r.ctx != nil {
		done = r.ctx.Done()
	}
	select {
	case <-done:
	case <-time.After(d):
	}
}

// nextFailureBackoff returns how long to wait after a failed run, doubling
// on consecutive failures up to MaxRetryInterval.
func (r *Collector) nextFailureBackoff() time.Duration {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.failureBackoff <= 0 {
		r.failureBackoff = RetryInterval
		return r.failureBackoff
	}
	r.failureBackoff *= 2
	if r.failureBackoff > MaxRetryInterval {
		r.failureBackoff = MaxRetryInterval
	}
	return r.failureBackoff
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
			r.noteRefreshSuccess()
			r.phase = Loaded
			r.log.Info("Initial load completed.")
		}
	case Loaded:
		r.phase = Parity
	case Parity:
		r.phase = Refresh
		r.parity.Store(true)
		r.log.Info("Initial parity achieved.")
	case Refresh:
		err = r.collect()
		if err == nil {
			r.noteRefreshSuccess()
			r.parity.Store(true)
			r.wait(RefreshInterval)
		} else {
			failures, expired := r.noteRefreshFailure()
			if !expired && r.parity.Load() {
				// Ride through transient Prism brownouts (e.g. during a
				// large migration): keep serving the last known inventory
				// so the provider stays Ready and in-flight migrations are
				// not failed. Parity is dropped once the last successful
				// inventory is older than RefreshFailureTolerance.
				r.log.V(1).Info(
					"Inventory refresh failed, keeping last known parity.",
					"consecutiveFailures",
					failures,
					"tolerance",
					RefreshFailureTolerance)
			} else {
				r.parity.Store(false)
			}
		}
	default:
		err = liberr.New("Phase unknown.")
	}
	if err != nil {
		backoff := r.nextFailureBackoff()
		r.log.Error(
			err,
			"Failed.",
			"phase",
			r.phase,
			"retryAfter",
			backoff)
		r.wait(backoff)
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
