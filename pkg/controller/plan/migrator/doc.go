package migrator

import (
	"path"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	planapi "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1/plan"
	plancontext "github.com/kubev2v/forklift/pkg/controller/plan/context"
	"github.com/kubev2v/forklift/pkg/controller/plan/migrator/base"
	"github.com/kubev2v/forklift/pkg/controller/plan/migrator/ocp"
	liberr "github.com/kubev2v/forklift/pkg/lib/error"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	azuremigrator "github.com/kubev2v/forklift/pkg/provider/azure/controller/migrator"
	ec2migrator "github.com/kubev2v/forklift/pkg/provider/ec2/controller/migrator"
	vmwtmigrator "github.com/kubev2v/forklift/pkg/provider/vmwaretemplate/controller/migrator"
)

type Migrator = base.Migrator

var log = logging.WithName("migrator")

// New builds a new Migrator implementation from a plan context.
func New(context *plancontext.Context) (migrator Migrator, err error) {
	switch context.Source.Provider.Type() {
	case api.OpenShift:
		migrator, err = ocp.New(context)
		if err != nil {
			return
		}
	case api.VSphere:
		switch context.Plan.Spec.Type {
		case api.MigrationTemplate:
			// Template migration reuses the vSphere inventory and the cold data
			// path, but produces a VMTemplate CR instead of a VirtualMachine CR.
			migrator, err = vmwtmigrator.New(context)
		case api.MigrationCold, api.MigrationWarm, api.MigrationOnlyConversion, "":
			// Cold, warm and conversion migrations from vSphere reuse the plain
			// BaseMigrator pipeline and produce a VirtualMachine CR. An unset
			// type means cold migration (validators accept "").
			m := base.BaseMigrator{Context: context}
			err = m.Init()
			migrator = &m
		default:
			// Anything else (e.g. live) is unsupported from vSphere.
			// Plan validation normally rejects it first.
			err = liberr.New(
				"unsupported vSphere migration type",
				"type", context.Plan.Spec.Type)
			return
		}
		if err != nil {
			return
		}
	case api.EC2:
		migrator, err = ec2migrator.New(context)
		if err != nil {
			return
		}
	case api.Azure:
		migrator, err = azuremigrator.New(context)
		if err != nil {
			return
		}
	default:
		m := base.BaseMigrator{Context: context}
		err = m.Init()
		if err != nil {
			return
		}
		migrator = &m
	}
	log.Info("Built migrator.", "plan", path.Join(context.Plan.Namespace, context.Plan.Name), "type", context.Source.Provider.Type())
	return
}

// NextPhase transitions the VM to the next migration phase.
// If this was the last phase in the current pipeline step, the pipeline step
// is marked complete. Alias of base.NextPhase.
func NextPhase(m Migrator, vm *planapi.VMStatus) {
	base.NextPhase(m, vm)
}
