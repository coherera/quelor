# Build this fixture before running either self-hosted CI recipe.
FROM golang:1.26-bookworm AS build
ENV GOBIN=/out
RUN go install github.com/coherera/quelor/cmd/quelord@1f00c0e918e5a8644682df49c1e93852d7df834b
FROM debian:bookworm-slim
COPY --from=build /out/quelord /usr/local/bin/quelord
COPY integrations/ci/quelord.yaml /etc/quelor.yaml
EXPOSE 8080
ENTRYPOINT ["quelord", "-config", "/etc/quelor.yaml"]
