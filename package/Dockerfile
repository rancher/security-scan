# check=skip=InvalidDefaultArgInFrom
# Go builder image. Passed in by the Makefile from go.mod, so the toolchain
# version is never hardcoded here.
ARG GO_CONTAINER_IMAGE

# Platform specific images which must support all target architectures.
# bci-nano is the base of the final image, as recommended by RFD 0070. It has
# no shell, package manager or OS tools, so whatever the image needs on top of
# it is installed explicitly further down.
FROM registry.suse.com/bci/bci-nano:16.0 AS nano
# Only used as the source of the zypper repositories and product files for the
# target architecture.
FROM registry.suse.com/bci/bci-base:16.0 AS base

# xx only needs to support the host architecture.
FROM --platform=$BUILDPLATFORM rancher/mirrored-tonistiigi-xx:1.6.1 AS xx

# BCI base for the host architecture. Its SLE version must match bci-nano and
# the target BCI base above, as rootfs installs packages into the final image.
FROM --platform=$BUILDPLATFORM registry.suse.com/bci/bci-base:16.0 AS bci-base

# Host stage with the xx tools, and the packages they need: file and flock
# (util-linux) are needed by xx-verify. As xx is at /, it won't be copied to
# the final image.
FROM bci-base AS xx-base
RUN zypper --non-interactive install --no-recommends file util-linux && \
    zypper clean -a && \
    mkdir -p /run/lock
COPY --from=xx / /

# Assembles the final root filesystem for the target architecture in /chroot.
# It runs on the host architecture and uses zypper from BCI base, as neither
# bci-nano nor the AppCo Go image have a package manager.
FROM xx-base AS rootfs

# From this point onwards, although everything will be executed at the
# host architecture, it will fork and run separately for each target
# arch/platform.
ARG TARGETPLATFORM TARGETARCH

# Set the final image base contents.
COPY --from=nano / /chroot/

# The final image does not have zypper, so we amend the host zypper to
# look for the target architecture instead, so we can avoid cross-emulation.
RUN echo "[main]" > /etc/zypp/zypp.conf && \
    echo -n "arch = " >> /etc/zypp/zypp.conf && \
    xx-info march >> /etc/zypp/zypp.conf

# Zypper uses the architecture defined on the files within /etc/products.d/
# when fetching packages. Note that we are overriding host-based products.d
# files, with the same files from bci-base for the target architecture.
#
# On an amd64 host and arm64 target, this will ensure the files used are based
# on the arm64 version of /etc/products.d/.
COPY --from=base /etc/products.d/ /etc/products.d/
# The zypper operations below will use an installroot. This copies the repository
# information (based on target arch) to chroot, so that the zypper operation works.
COPY --from=base /etc/zypp/ /chroot/etc/zypp/

# OS packages to run the kube-bench audit commands, the helper scripts and the
# packaging of the Sonobuoy results. bci-nano has none of them, so the basic
# ones that other BCI images provide implicitly are listed too. Everything else
# that ends up installed is a dependency of these packages.
# Before removing one, ensure it is not needed by security-scan or any of the
# existing kube-bench tests:
# - bash, coreutils, grep, sed: the shell, and the file and text utilities
#   (stat, cat, tail, chmod...) that the audits and package/ scripts call.
# - findutils: find and xargs.
# - gawk: awk, used by the helper scripts that check the kubelet CA file.
# - procps: ps, to inspect the processes of the node.
# - systemd: systemctl and journalctl, to check the services of the node.
# - jq: processing of JSON output.
# - curl: audits that call API endpoints.
# - diffutils: diff.
# - tar and gzip: packaging and unpacking the Sonobuoy results (tar -z).
#
# kube-bench, sonobuoy and kubectl come from the cowboy-builder RPM packages,
# which are rebuilt with the latest Go patch version and have fixes for CVEs in their dependencies.
# The kubectl package installs a versioned binary, so a relative symlink exposes
# it as kubectl without touching the files owned by the package.
# compliance-operator uses this image as the Sonobuoy worker image, and Sonobuoy
# starts its worker sidecar with the hardcoded command /sonobuoy, so a symlink
# exposes the packaged binary at that path too.
ARG KUBECTL_PACKAGE=kubectl-1.37
RUN rpm --import https://raw.githubusercontent.com/rancher/rancher/refs/heads/main/rancher-rpm-pkgs.key && \
    rpm --root /chroot --import https://raw.githubusercontent.com/rancher/rancher/refs/heads/main/rancher-rpm-pkgs.key && \
    zypper ar -f https://rpm.rancher.io/pkgs/prime pkgs && \
    zypper --non-interactive refresh && \
    zypper --installroot /chroot -n in --no-recommends bash coreutils grep sed findutils gawk procps systemd jq curl diffutils tar gzip && \
    zypper --installroot /chroot -n in --no-recommends -r pkgs kube-bench sonobuoy ${KUBECTL_PACKAGE} && \
    mkdir -p /chroot/usr/local/bin && \
    ln -sf ../../bin/${KUBECTL_PACKAGE} /chroot/usr/local/bin/kubectl && \
    ln -sf usr/bin/sonobuoy /chroot/sonobuoy && \
    zypper --installroot /chroot clean -a && \
    rm -rf /chroot/var/cache/zypp/* /chroot/var/log/zypp/* /chroot/etc/zypp/

# Safety net to ensure we did not mess up on the zypper operations above,
# and that the binaries are valid for the target architecture.
RUN xx-verify /chroot/usr/bin/bash && \
    xx-verify /chroot/usr/bin/curl && \
    xx-verify /chroot/usr/bin/diff && \
    xx-verify /chroot/usr/bin/tar && \
    xx-verify /chroot/usr/bin/jq && \
    xx-verify /chroot/usr/bin/gzip && \
    xx-verify /chroot/usr/bin/kube-bench && \
    xx-verify /chroot/usr/bin/sonobuoy && \
    xx-verify /chroot/sonobuoy && \
    xx-verify /chroot/usr/local/bin/kubectl

# Define build arguments.
ARG KUBE_BENCH_VERSION

# Copy the files within /cfg straight from the immutable GitHub source to /etc/kube-bench/cfg/ into the image
RUN mkdir -p /chroot/etc/kube-bench/ && \
    curl --output - -sLf "https://github.com/aquasecurity/kube-bench/archive/refs/tags/${KUBE_BENCH_VERSION}.tar.gz" | \
    tar xvz -C /chroot/etc/kube-bench/ --strip-components=1 "kube-bench-${KUBE_BENCH_VERSION#v}/cfg"

# Override kube-bench cfg files without duplicating them on the final image.
COPY package/cfg/ /chroot/etc/kube-bench/cfg/

# Builds directly on the AppCo Go image, as recommended by RFD 0070. The
# version comes from go.mod, so the toolchain is deterministic and bumped by
# Renovate there. Nothing is installed on top of it: the binary is pure Go
# (CGO_ENABLED=0), and xx-go only needs the coreutils the image already has.
FROM --platform=$BUILDPLATFORM ${GO_CONTAINER_IMAGE} AS builder

WORKDIR /src
COPY go.sum \
     go.mod \
     /src/
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY pkg /src/pkg
COPY cmd /src/cmd

# Wraps the go compiler so that it automatically takes into account TARGETPLATFORM.
COPY --from=xx / /
ARG TARGETPLATFORM
RUN xx-go --wrap

# LINKFLAGS is passed in by the Makefile (hack/make/build.mk), so the version
# logic is not run a second time inside the Docker build, which removes the
# need to access the .git dir.
ARG LINKFLAGS
RUN --mount=type=cache,target=/go/pkg/mod \
    CGO_ENABLED=0 go build -trimpath -ldflags "${LINKFLAGS}" \
        -o /out/kb-summarizer ./cmd/kb-summarizer/

# Ensures that the binary that was built is valid for the target platform.
# xx-verify needs file and flock, which the AppCo Go image does not have.
# Only the verified binary is copied into the final image.
FROM xx-base AS verify
ARG TARGETPLATFORM
COPY --from=builder /out/kb-summarizer /out/kb-summarizer
RUN xx-verify --static /out/kb-summarizer

# By using scratch we avoid duplicating files on the final image,
# as otherwise the COPY below would override the differences between
# /chroot and the nano base, increasing the image layer by ~10MB. 
FROM scratch

COPY --from=rootfs /chroot/ /
COPY --from=verify /out/ /usr/bin/
COPY package/run.sh \
    package/run_sonobuoy_plugin.sh \
    package/helper_scripts/check_files_permissions.sh \
    package/helper_scripts/check_files_owner_in_dir.sh \
    package/helper_scripts/check_encryption_provider_config.sh \
    package/helper_scripts/check_for_network_policies.sh \
    package/helper_scripts/check_for_default_sa.sh \
    package/helper_scripts/check_for_default_ns.sh \
    package/helper_scripts/check_for_rke2_network_policies.sh \
    package/helper_scripts/check_for_rke2_cni_net_policy_support.sh \
    package/helper_scripts/check_cafile_permissions.sh \
    package/helper_scripts/check_cafile_ownership.sh \
    /usr/bin/

CMD ["run.sh"]
