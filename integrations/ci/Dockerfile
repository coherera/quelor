# Build this fixture before running either self-hosted CI recipe.
FROM golang:1.26-bookworm@sha256:d82c8c8dab5c865232fec0667bc1d1e7796800739ec1cac0c9ba88dd744adeb0 AS build
ENV GOBIN=/out
RUN go install github.com/coherera/quelor/cmd/quelord@5b91db7f0dbc23b3a184b6bb20f478be3cda5ba3
FROM debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
RUN useradd --system --uid 10001 --no-create-home --shell /usr/sbin/nologin quelord
COPY --from=build /out/quelord /usr/local/bin/quelord
COPY integrations/ci/quelord.yaml /etc/quelor.yaml
USER 10001:10001
EXPOSE 8080
ENTRYPOINT ["quelord", "-config", "/etc/quelor.yaml"]
