FROM registry.fedoraproject.org/fedora:44 AS appliance

RUN dnf install -y --setopt=install_weak_deps=False \
        qemu-img \
        libguestfs \
        libguestfs-xfs \
        supermin \
    && dnf clean all

# supermin extracts its base image by calling tar. GNU tar 1.35 uses openat2,
# which Rosetta returns as ENOSYS when this amd64 image is built on a Mac.
ARG USE_BSDTAR=false
RUN if [ "$USE_BSDTAR" = true ]; then \
        dnf install -y --setopt=install_weak_deps=False bsdtar \
        && ln -sf /usr/bin/bsdtar /usr/bin/tar \
        && dnf clean all; \
    fi

RUN mkdir -p /usr/lib64/guestfs/appliance && \
    cd /usr/lib64/guestfs/appliance && \
    LIBGUESTFS_BACKEND=direct libguestfs-make-fixed-appliance . && \
    qemu-img convert -c -O qcow2 root root.qcow2 && \
    mv -vf root.qcow2 root

FROM registry.access.redhat.com/ubi10/go-toolset:1.27.4-1796900342 AS gobuild
USER 0
WORKDIR /build
COPY . .
ENV GOFLAGS="-mod=vendor"
RUN CGO_ENABLED=0 GOOS=linux go build -buildvcs=false -ldflags="-w -s" -o /copy-appliance-template-uploader ./cmd/copy-appliance-template-uploader
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1 GOEXPERIMENT=none go build -buildvcs=false -trimpath -ldflags="-w -s" -o /nbd-orchestrator ./cmd/nbd-orchestrator

FROM registry.fedoraproject.org/fedora:44

RUN dnf install -y --setopt=install_weak_deps=False \
        qemu-img \
        libguestfs-tools \
        libguestfs-xfs \
        libguestfs \
        virt-customize \
        catatonit \
    && dnf clean all

ENV LIBGUESTFS_BACKEND=direct

COPY --from=appliance /usr/lib64/guestfs/appliance /usr/lib64/guestfs/appliance
COPY --from=gobuild /copy-appliance-template-uploader /usr/local/bin/copy-appliance-template-uploader
COPY --from=gobuild /nbd-orchestrator /usr/local/bin/nbd-orchestrator
COPY build/copy-appliance-template/scripts/extract-appliance-root.sh /usr/local/bin/extract-appliance-root
COPY build/copy-appliance-template/scripts/copy-appliance-template-build.sh /usr/local/bin/copy-appliance-template-build
COPY build/copy-appliance-template/scripts/bake-appliance-tarball.sh /usr/local/bin/bake-appliance-tarball
COPY build/copy-appliance-template/scripts/copy-appliance-template-publish-guestinfo.sh /usr/local/bin/copy-appliance-template-publish-guestinfo.sh
COPY build/copy-appliance-template/systemd/ /usr/share/copy-appliance-template/systemd/
RUN chmod +x /usr/local/bin/extract-appliance-root \
        /usr/local/bin/copy-appliance-template-build \
        /usr/local/bin/copy-appliance-template-uploader \
        /usr/local/bin/bake-appliance-tarball \
        /usr/local/bin/copy-appliance-template-publish-guestinfo.sh \
    && bake-appliance-tarball

ENTRYPOINT ["/usr/libexec/catatonit/catatonit", "/usr/local/bin/copy-appliance-template-build"]
