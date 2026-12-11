# syntax=docker/dockerfile:1

# Build a static binary (pure Go, no CGO).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/kartenn ./cmd/kartenn \
    && mkdir -p /out/data

# No shell, no package manager: the binary is its own healthcheck.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/kartenn /usr/local/bin/kartenn
# SQLite database and encrypted attachments.
COPY --from=build --chown=65532:65532 /out/data /data
ENV KARTENN_ADDR=:8080 \
    KARTENN_DATA_DIR=/data
EXPOSE 8080
VOLUME /data
USER nonroot:nonroot
HEALTHCHECK --interval=5m --timeout=10s --start-period=10s CMD ["/usr/local/bin/kartenn", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/kartenn"]
CMD ["serve"]
