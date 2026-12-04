# The manager is cross-compiled on the build host (make image-binaries), one
# binary per architecture; buildx sets TARGETARCH for each platform. With no
# RUN steps a multi-arch build never executes target code, so it needs no QEMU.
FROM gcr.io/distroless/static:nonroot
ARG TARGETARCH
COPY manager-linux-${TARGETARCH} /manager
USER 65532:65532

ENTRYPOINT ["/manager"]
