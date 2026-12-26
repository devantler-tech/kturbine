# Only for the network test. test.sh builds the binary.
FROM scratch
COPY network /network
USER 65532:65532
# Kubernetes has its own checks for this.
HEALTHCHECK NONE
ENTRYPOINT ["/network"]
