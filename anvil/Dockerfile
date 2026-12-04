# anvil is cross-compiled on the build host (make image-binaries), one binary
# per backend and architecture; buildx sets TARGETARCH for each platform. With
# no RUN steps a multi-arch build never executes target code, so it needs no
# QEMU.
ARG BACKEND=gitea
FROM gcr.io/distroless/static:nonroot
ARG BACKEND
ARG TARGETARCH
WORKDIR /
COPY manager-${BACKEND}-linux-${TARGETARCH} /manager
USER 65532:65532

ENTRYPOINT ["/manager"]
