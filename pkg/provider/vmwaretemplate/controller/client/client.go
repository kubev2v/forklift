// Package client embeds the vSphere client and rejects the operations
// that don't apply to templates.
package client

import (
	"fmt"

	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	"github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/ref"
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	planbase "github.com/kubev2v/forklift/pkg/controller/plan/adapter/base"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/util"

	cdi "kubevirt.io/containerized-data-importer-api/pkg/apis/core/v1beta1"

	liberr "github.com/kubev2v/forklift/pkg/lib/error"
)

// ErrTemplateOperation is returned when a power or snapshot operation is
// attempted on a template source.
var ErrTemplateOperation = fmt.Errorf("operation not allowed on a template source")

// Client embeds the vSphere adapter client and rejects template-incompatible
// operations.
type Client struct {
	planbase.Client
}

// New builds the template client from a plan context.
func New(ctx *plancontext.Context) (*Client, error) {
	source := ctx.Source.Provider
	if source == nil {
		return nil, liberr.New("source provider not found")
	}
	a, err := adapter.New(source)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	c, err := a.Client(ctx)
	if err != nil {
		return nil, liberr.Wrap(err)
	}
	return &Client{Client: c}, nil
}

// PowerOn is rejected for templates.
func (r *Client) PowerOn(vmRef ref.Ref) error { return ErrTemplateOperation }

// PowerOff is rejected for templates.
func (r *Client) PowerOff(vmRef ref.Ref) error { return ErrTemplateOperation }

// PowerState is rejected for templates.
func (r *Client) PowerState(vmRef ref.Ref) (plan.VMPowerState, error) {
	return "", ErrTemplateOperation
}

// PoweredOff is rejected for templates.
func (r *Client) PoweredOff(vmRef ref.Ref) (bool, error) { return false, ErrTemplateOperation }

// CreateSnapshot is rejected for templates.
func (r *Client) CreateSnapshot(vmRef ref.Ref, hosts util.HostsFunc) (string, string, error) {
	return "", "", ErrTemplateOperation
}

// RemoveSnapshot is rejected for templates.
func (r *Client) RemoveSnapshot(vmRef ref.Ref, snapshot string, hosts util.HostsFunc) (string, error) {
	return "", ErrTemplateOperation
}

// CheckSnapshotReady is rejected for templates.
func (r *Client) CheckSnapshotReady(vmRef ref.Ref, precopy plan.Precopy, hosts util.HostsFunc) (bool, string, error) {
	return false, "", ErrTemplateOperation
}

// CheckSnapshotRemove is rejected for templates.
func (r *Client) CheckSnapshotRemove(vmRef ref.Ref, precopy plan.Precopy, hosts util.HostsFunc) (bool, error) {
	return false, ErrTemplateOperation
}

// SetCheckpoints is rejected for templates.
func (r *Client) SetCheckpoints(vmRef ref.Ref, precopies []plan.Precopy, dvs []cdi.DataVolume, final bool, hosts util.HostsFunc) error {
	return ErrTemplateOperation
}

// GetSnapshotDeltas is rejected for templates.
func (r *Client) GetSnapshotDeltas(vmRef ref.Ref, snapshot string, hosts util.HostsFunc) (map[string]string, error) {
	return nil, ErrTemplateOperation
}

var _ planbase.Client = &Client{}
