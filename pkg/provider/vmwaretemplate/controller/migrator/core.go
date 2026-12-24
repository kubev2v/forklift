// Package migrator implements the VMware templates provider migrator.
package migrator

import (
	"github.com/kubev2v/forklift/pkg/controller/plan/adapter"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/provider/vmwaretemplate/controller/ensurer"
)

// Migrator implements basemigrator.Migrator for template plans and owns
// its itinerary, pipeline and step mapping. Shared machinery (predicate,
// NextPhase, adapter builder, step constants) is imported from the base
// package. Phases it does not implement fall through to the shared
// executor in pkg/controller/plan/migration.go (disk transfer, guest
// conversion, copy appliance).
type Migrator struct {
	*plancontext.Context
	builder adapter.Builder
	ensurer *ensurer.Ensurer
}

// New builds the template migrator.
func New(context *plancontext.Context) (*Migrator, error) {
	m := &Migrator{
		Context: context,
		ensurer: ensurer.New(context),
	}
	if err := m.Init(); err != nil {
		return nil, err
	}
	return m, nil
}
