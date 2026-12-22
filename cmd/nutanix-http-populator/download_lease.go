package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	coordinationclientv1 "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

const (
	defaultLeaseDuration = 30 * time.Second
	leaseRenewInterval   = 3 * time.Second
	minLeaseDuration     = leaseRenewInterval + 2*time.Second
	leaseCleanupBound    = 10 * time.Second
	leaseRenewTimeout    = 5 * time.Second
	// Time reserved so workCancel can stop the download before another
	// worker may take over an expired slot.
	leaseRenewStopMargin = 500 * time.Millisecond
)

// downloadLeaseLocker limits concurrent Nutanix HTTP downloads with the same
// slot-lease pattern used by the vSphere copy-offload populator.
type downloadLeaseLocker struct {
	namespace            string
	clientset            kubernetes.Interface
	leaseDuration        time.Duration
	retryInterval        time.Duration
	renewInterval        time.Duration
	maxConcurrentHolders int
}

func newDownloadLeaseLocker(slots int, namespace string, leaseDurationSec int) (*downloadLeaseLocker, error) {
	if slots < 1 {
		slots = 1
	}
	if namespace == "" {
		namespace = "openshift-mtv"
	}
	duration := defaultLeaseDuration
	if leaseDurationSec > 0 {
		if leaseDurationSec > math.MaxInt32 {
			return nil, fmt.Errorf("lease-duration-seconds %d exceeds int32 range", leaseDurationSec)
		}
		duration = time.Duration(leaseDurationSec) * time.Second
		if duration < minLeaseDuration {
			return nil, fmt.Errorf("lease-duration-seconds %d is below minimum %d",
				leaseDurationSec, int(minLeaseDuration.Seconds()))
		}
	}
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("in-cluster config for download leases: %w", err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("kubernetes client for download leases: %w", err)
	}
	return &downloadLeaseLocker{
		namespace:            namespace,
		clientset:            cs,
		leaseDuration:        duration,
		retryInterval:        10 * time.Second,
		renewInterval:        leaseRenewInterval,
		maxConcurrentHolders: slots,
	}, nil
}

func (h *downloadLeaseLocker) withLock(ctx context.Context, leaseKey string, work func(context.Context) error) error {
	if leaseKey == "" {
		return work(ctx)
	}
	if errs := validation.IsDNS1123Label(leaseKey); len(errs) > 0 {
		return fmt.Errorf("lease key %q is not a valid DNS label: %v", leaseKey, errs)
	}

	holder, err := os.Hostname()
	if err != nil {
		holder = "nutanix-http-" + uuid.New().String()
	}
	log := klog.Background().WithName("nutanix-http").WithName("lease")
	leaseClient := h.clientset.CoordinationV1().Leases(h.namespace)

	testName := fmt.Sprintf("nutanix-http-%s-slot-0", leaseKey)
	if _, err = leaseClient.Get(ctx, testName, metav1.GetOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("lease API access failed for %s: %w", leaseKey, err)
	}

	for {
		if ctx.Err() != nil {
			return fmt.Errorf("context canceled while waiting for download lease: %w", ctx.Err())
		}
		for slot := 0; slot < h.maxConcurrentHolders; slot++ {
			lease, err := h.tryAcquireSlot(ctx, leaseClient, holder, leaseKey, slot)
			if err != nil {
				return err
			}
			if lease != nil {
				log.Info("download lease acquired", "slot", slot, "key", leaseKey)
				return h.execute(ctx, leaseClient, lease, leaseKey, slot, work)
			}
		}
		log.Info("all download lease slots taken, waiting", "slots", h.maxConcurrentHolders, "key", leaseKey)
		select {
		case <-time.After(h.retryInterval):
		case <-ctx.Done():
			return fmt.Errorf("context canceled while waiting for download lease: %w", ctx.Err())
		}
	}
}

// tryAcquireSlot attempts to Create or take over one lease slot.
// A nil lease means the slot is held by someone else.
func (h *downloadLeaseLocker) tryAcquireSlot(
	ctx context.Context,
	leaseClient coordinationclientv1.LeaseInterface,
	holder, leaseKey string,
	slot int,
) (*coordinationv1.Lease, error) {
	leaseDurationSec := int32(h.leaseDuration.Seconds())
	leaseName := fmt.Sprintf("nutanix-http-%s-slot-%d", leaseKey, slot)
	now := metav1.NewMicroTime(time.Now())
	lease := &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{
			Name:      leaseName,
			Namespace: h.namespace,
		},
		Spec: coordinationv1.LeaseSpec{
			HolderIdentity:       &holder,
			LeaseDurationSeconds: &leaseDurationSec,
			AcquireTime:          &now,
			RenewTime:            &now,
		},
	}
	created, err := leaseClient.Create(ctx, lease, metav1.CreateOptions{})
	if err == nil {
		return created, nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("create lease %s: %w", leaseName, err)
	}
	existing, getErr := leaseClient.Get(ctx, leaseName, metav1.GetOptions{})
	if getErr != nil {
		// Lost the race with a delete; try the next slot (or the
		// outer retry) instead of tight-looping on this index.
		if apierrors.IsNotFound(getErr) {
			return nil, nil //nolint:nilnil
		}
		return nil, fmt.Errorf("get lease %s: %w", leaseName, getErr)
	}
	if !h.expired(existing) {
		return nil, nil //nolint:nilnil
	}
	existing.Spec.HolderIdentity = &holder
	now = metav1.NewMicroTime(time.Now())
	existing.Spec.AcquireTime = &now
	existing.Spec.RenewTime = &now
	updated, updateErr := leaseClient.Update(ctx, existing, metav1.UpdateOptions{})
	if updateErr != nil {
		if apierrors.IsConflict(updateErr) || apierrors.IsNotFound(updateErr) {
			return nil, nil //nolint:nilnil
		}
		return nil, fmt.Errorf("take over lease %s: %w", leaseName, updateErr)
	}
	return updated, nil
}

func (h *downloadLeaseLocker) expired(lease *coordinationv1.Lease) bool {
	expiry, ok := confirmedExpiry(lease)
	if !ok {
		return false
	}
	return time.Now().After(expiry)
}

func confirmedExpiry(lease *coordinationv1.Lease) (time.Time, bool) {
	if lease == nil || lease.Spec.RenewTime == nil || lease.Spec.LeaseDurationSeconds == nil {
		return time.Time{}, false
	}
	return lease.Spec.RenewTime.Add(time.Duration(*lease.Spec.LeaseDurationSeconds) * time.Second), true
}

// renewNow extends the lease, bounding the API call by the last confirmed
// expiry so a stalled Update cannot outlive the slot.
func (h *downloadLeaseLocker) renewNow(
	ctx context.Context,
	leaseClient coordinationclientv1.LeaseInterface,
	lease *coordinationv1.Lease,
) (*coordinationv1.Lease, error) {
	expiry, ok := confirmedExpiry(lease)
	if !ok {
		return nil, fmt.Errorf("download lease missing renew metadata")
	}
	timeout := time.Until(expiry.Add(-leaseRenewStopMargin))
	if timeout <= 0 {
		return nil, fmt.Errorf("download lease expired before renewal")
	}
	if timeout > leaseRenewTimeout {
		timeout = leaseRenewTimeout
	}
	now := metav1.NewMicroTime(time.Now())
	lease.Spec.RenewTime = &now
	rctx, rcancel := context.WithTimeout(ctx, timeout)
	defer rcancel()
	updated, err := leaseClient.Update(rctx, lease, metav1.UpdateOptions{})
	if err != nil {
		return nil, fmt.Errorf("failed to renew download lease: %w", err)
	}
	return updated, nil
}

// ensureLeaseLead renews once before work when a slow acquire left too
// little lifetime to survive until the first renewal tick.
func (h *downloadLeaseLocker) ensureLeaseLead(
	ctx context.Context,
	leaseClient coordinationclientv1.LeaseInterface,
	lease *coordinationv1.Lease,
) (*coordinationv1.Lease, error) {
	expiry, ok := confirmedExpiry(lease)
	if !ok {
		return nil, fmt.Errorf("download lease missing renew metadata")
	}
	if time.Until(expiry) >= h.renewInterval+leaseRenewStopMargin {
		return lease, nil
	}
	updated, err := h.renewNow(ctx, leaseClient, lease)
	if err != nil {
		return nil, err
	}
	expiry, ok = confirmedExpiry(updated)
	if !ok || time.Until(expiry) <= leaseRenewStopMargin {
		return nil, fmt.Errorf("download lease has no usable lifetime after renewal")
	}
	return updated, nil
}

func (h *downloadLeaseLocker) execute(
	ctx context.Context,
	leaseClient coordinationclientv1.LeaseInterface,
	lease *coordinationv1.Lease,
	leaseKey string,
	slot int,
	work func(context.Context) error,
) error {
	log := klog.Background().WithName("nutanix-http").WithName("lease")
	lease, err := h.ensureLeaseLead(ctx, leaseClient, lease)
	if err != nil {
		return err
	}
	workCtx, workCancel := context.WithCancel(ctx)
	defer workCancel()
	renewCtx, renewCancel := context.WithCancel(ctx)
	defer renewCancel()

	workDone := make(chan struct{})
	renewalErrors := make(chan error, 1)
	var renewWG sync.WaitGroup
	renewWG.Add(1)
	go func() {
		defer renewWG.Done()
		ticker := time.NewTicker(h.renewInterval)
		defer ticker.Stop()
		expiry, ok := confirmedExpiry(lease)
		if !ok {
			workCancel()
			select {
			case renewalErrors <- fmt.Errorf("download lease missing renew metadata"):
			default:
			}
			return
		}
		// Cancel work at the last confirmed expiry even if the renew tick
		// has not fired yet.
		expiryTimer := time.NewTimer(time.Until(expiry.Add(-leaseRenewStopMargin)))
		defer expiryTimer.Stop()
		for {
			select {
			case <-ticker.C:
				updated, renewErr := h.renewNow(renewCtx, leaseClient, lease)
				if renewErr != nil {
					workCancel()
					select {
					case renewalErrors <- renewErr:
					default:
					}
					return
				}
				lease = updated
				next, nextOK := confirmedExpiry(lease)
				if !nextOK {
					workCancel()
					select {
					case renewalErrors <- fmt.Errorf("download lease missing renew metadata"):
					default:
					}
					return
				}
				if !expiryTimer.Stop() {
					select {
					case <-expiryTimer.C:
					default:
					}
				}
				expiryTimer.Reset(time.Until(next.Add(-leaseRenewStopMargin)))
			case <-expiryTimer.C:
				workCancel()
				select {
				case renewalErrors <- fmt.Errorf("download lease expired before renewal"):
				default:
				}
				return
			case <-renewCtx.Done():
				return
			case <-workDone:
				return
			}
		}
	}()

	workErr := work(workCtx)
	close(workDone)
	renewCancel()
	renewWG.Wait()
	select {
	case renewErr := <-renewalErrors:
		// A successful download must not fail the pod on a racing renewal
		// error after the body is already on the volume.
		if workErr == nil {
			log.Info("ignoring lease renewal error after successful download",
				"slot", slot, "key", leaseKey, "err", renewErr)
			break
		}
		if errors.Is(workCtx.Err(), context.Canceled) {
			log.Info("download cancelled after lease renewal failure", "slot", slot, "key", leaseKey)
		}
	default:
	}
	// Delete so the next waiter can Create immediately instead of waiting
	// for LeaseDurationSeconds after we stop renewing. Preconditions avoid
	// deleting a slot another worker has taken over.
	uid := lease.UID
	rv := lease.ResourceVersion
	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), leaseCleanupBound)
	defer deleteCancel()
	delErr := leaseClient.Delete(deleteCtx, lease.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &rv},
	})
	if delErr != nil && !apierrors.IsNotFound(delErr) && !apierrors.IsConflict(delErr) {
		log.Error(delErr, "failed to delete download lease", "slot", slot, "key", leaseKey)
	}
	log.Info("download lease released", "slot", slot, "key", leaseKey)
	return workErr
}
