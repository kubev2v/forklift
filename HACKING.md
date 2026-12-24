# Hacking on forklift-controller

## Building and running forklift-controller with `make run`

__1. Install prerequisites__

 - golang compiler (tested @ 1.11.5)
 - dep (tested @ v0.5.0)

__2. Clone the project to your `$GOPATH`__

Clone forklift-controller to your $GOPATH so that dependencies in `vendor` will be found 
at build time.

```
# Sample of setting $GOPATH
mkdir -p $HOME/go
export GOPATH="$HOME/go"

# Running 'go get -d' will clone the forklift-controller repo into the proper
# location on your $GOPATH
go get -d github.com/kubev2v/forklift

# Take a peek at the newly cloned files
ls -Fal $GOPATH/src/github.com/kubev2v/forklift
```

__5. Login __

```
$ oc login
```

__4. Create required CRDs __

TBD

---

__5.  Use `make run` to start the controller.__

```
$ make run

go generate ./pkg/... ./cmd/...
go fmt ./pkg/... ./cmd/...
go vet ./pkg/... ./cmd/...
go run ./cmd/forklift-controller/main.go
{"level":"info","ts":1555619492,"logger":"entrypoint","msg":"setting up client for manager"}
{"level":"info","ts":1555619492,"logger":"entrypoint","msg":"setting up manager"}
{"level":"info","ts":1555619493,"logger":"entrypoint","msg":"Registering Components."}

[...]
```

## Environment variables (TLS)

- **`FORKLIFT_TLS_PROFILE`** — vanilla Kubernetes and appliances: `intermediate` (default) or `modern`. On OpenShift the apiserver CR (`apiservers.config.openshift.io/cluster`, `spec.tlsSecurityProfile`, including `groups` on OCP 5.0) is used instead.
- **`FORKLIFT_DEV_SELF_SIGNED`** — set to `true` to allow a throwaway self-signed certificate when no serving cert is available (dev/e2e only; logged loudly). Not set by `make run`: without certs, the local inventory serves plain HTTP on both the server and the client (as before). To exercise TLS locally, set `FORKLIFT_DEV_SELF_SIGNED=true` together with `INVENTORY_SERVICE_SCHEME=https`.
- **Serving certificates** — in-cluster components serve HTTPS from `/var/run/secrets/serving-cert/{tls.crt,tls.key}` (service-ca on OCP, cert-manager on vanilla Kubernetes). Hot reload: rotated certs are picked up without a restart.
- **forklift-api** keeps optional `API_TLS_CERTIFICATE`/`API_TLS_KEY` (webhooks) and `SERVICES_TLS_CERTIFICATE`/`SERVICES_TLS_KEY` (services) env overrides; otherwise the convention applies.

See [docs/tls.md](docs/tls.md) for the full picture.

## Useful `make` targets

There are several useful Makefile targets for forklift-controller that developers
should be aware of.

| Command | Description |
| --- | --- |
| `run` | Build a controller manager binary and run the controller against the active cluster |
| `install` | Install generated CRDs onto the active cluster |
| `manifests` | Generate updated CRDs from types.go files, RBAC from annotations in controller, deploy manifest YAML |
| `crd-api-changelog` | Print CRD API changelog (Markdown). Optional `FROM_REF` (default: latest `v*` tag by version sort); optional `TO_REF` (default `HEAD`). Optional `SHOW_CHANGE_DIFFS=1` adds code diffs under **Changed** (can be large) |

### CRD schema changelog (optional)

[`hack/crd_changelog_diff.py`](hack/crd_changelog_diff.py) compares generated CRD OpenAPI under `operator/config/crd/bases/` between two git refs and prints changlog summaries as Markdown.

```bash
# Compare latest release tag → HEAD (defaults)
make crd-api-changelog

# Explicit range
make crd-api-changelog FROM_REF=v2.11.1 TO_REF=v2.11.2
# Optional: include unified diffs under Changed (larger output)
make crd-api-changelog FROM_REF=v2.11.1 TO_REF=v2.11.2 SHOW_CHANGE_DIFFS=1
```
