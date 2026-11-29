# The NRI swap plugin's image: the static binary and nothing else. The nri-runner-swap-image
# workflow builds nri-runner-swap-<arch> with CGO off into the build context first, so the image
# has no base image to pin or patch and no shell.
FROM scratch
ARG TARGETARCH
COPY nri-runner-swap-${TARGETARCH} /nri-runner-swap
# Root, because containerd's NRI socket is root's (mode 0600). The DaemonSet drops every capability.
USER 0:0
ENTRYPOINT ["/nri-runner-swap"]
