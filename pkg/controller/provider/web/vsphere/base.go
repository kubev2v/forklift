package vsphere

import (
	"strings"

	"github.com/gin-gonic/gin"
	model "github.com/kubev2v/forklift/pkg/controller/provider/model/vsphere"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/base"
	libmodel "github.com/kubev2v/forklift/pkg/lib/inventory/model"
	"github.com/kubev2v/forklift/pkg/lib/logging"
)

// Package logger.
var log = logging.WithName("web|vsphere")

// Fields.
const (
	DetailParam = base.DetailParam
	NameParam   = base.NameParam
)

// Base handler.
type Handler struct {
	base.Handler
}

// Build list predicate.
func (h Handler) Predicate(ctx *gin.Context) (p libmodel.Predicate) {
	q := ctx.Request.URL.Query()
	name := q.Get(NameParam)
	if len(name) > 0 {
		path := strings.Split(name, "/")
		name := path[len(path)-1]
		p = libmodel.Eq(NameParam, name)
	}

	return
}

// Build list options.
func (h Handler) ListOptions(ctx *gin.Context) libmodel.ListOptions {
	detail := h.Detail
	if detail > 0 {
		detail = model.MaxDetail
	}
	return libmodel.ListOptions{
		Predicate: h.Predicate(ctx),
		Detail:    detail,
		Page:      &h.Page,
	}
}

// Path builder.
type PathBuilder struct {
	// Database.
	DB libmodel.DB
	// Cached names by ID.
	cache map[model.Ref]model.Model
}

// Determine object path.
func (r *PathBuilder) Path(m model.Model) (path string) {
	var err error
	if r.cache == nil {
		r.cache = map[model.Ref]model.Model{}
	}
	parts := []string{m.GetName()}
	prefix := ""
	node := m
Walk:
	for {
		if dc, ok := node.(*model.Datacenter); ok && dc.ScopeParentPath != "" {
			prefix = strings.TrimSuffix(dc.ScopeParentPath, "/")
			break
		}
		parent := node.GetParent()
		switch parent.Kind {
		case model.FolderKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Folder{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = &m.Base
				r.cache[parent] = b
			}
			if b.GetParent().Kind == "" {
				break Walk
			}
			parts = append(parts, b.GetName())
			node = b
		case model.DatacenterKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Datacenter{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = m
				r.cache[parent] = b
			}
			parts = append(parts, b.GetName())
			node = b
		case model.ClusterKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Cluster{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = &m.Base
				r.cache[parent] = b
			}
			parts = append(parts, b.GetName())
			node = b
		case model.HostKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Host{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = &m.Base
				r.cache[parent] = b
			}
			parts = append(parts, b.GetName())
			node = b
		case model.NetKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Network{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = &m.Base
				r.cache[parent] = b
			}
			parts = append(parts, b.GetName())
			node = b
		case model.DsKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Datastore{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = &m.Base
				r.cache[parent] = b
			}
			parts = append(parts, b.GetName())
			node = b
		case model.ResourcePoolKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.ResourcePool{}
				m.WithRef(parent)
				err = r.DB.Get(m)
				if err != nil {
					return
				}
				b = &m.Base
				r.cache[parent] = b
			}
			parts = append(parts, b.GetName())
			node = b
		default:
			break Walk
		}
	}

	reversed := []string{prefix}
	for i := len(parts) - 1; i >= 0; i-- {
		reversed = append(reversed, parts[i])
	}

	path = strings.Join(reversed, "/")

	return
}

// Datacenter returns the ID of the datacenter that owns the folder. Nested
// folders only store their parent folder in the DB; walk Parent until a
// Datacenter is found (same chain Path uses).
func (r *PathBuilder) Datacenter(folder *model.Folder) string {
	if folder.Datacenter != "" {
		return folder.Datacenter
	}
	if r.cache == nil {
		r.cache = map[model.Ref]model.Model{}
	}
	node := model.Model(folder)
	for {
		parent := node.GetParent()
		switch parent.Kind {
		case model.DatacenterKind:
			return parent.ID
		case model.FolderKind:
			b, cached := r.cache[parent]
			if !cached {
				m := &model.Folder{}
				m.WithRef(parent)
				if err := r.DB.Get(m); err != nil {
					return ""
				}
				b = &m.Base
				r.cache[parent] = b
			}
			if b.GetParent().Kind == "" {
				return ""
			}
			node = b
		default:
			return ""
		}
	}
}
