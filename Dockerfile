# The release image, built by goreleaser (dockers_v2): it puts each platform's binary in
# $TARGETPLATFORM/ of the build context. To build from source, use Dockerfile.local.
FROM gcr.io/distroless/static-debian13:nonroot

ARG TARGETPLATFORM

EXPOSE 3100

COPY $TARGETPLATFORM/lokxy /usr/local/bin/lokxy

CMD ["/usr/local/bin/lokxy"]
