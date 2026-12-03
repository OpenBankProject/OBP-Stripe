# OBP-Stripe container image. Build from the repository root:
#   docker build --build-arg GIT_COMMIT=$(git rev-parse HEAD) -t obp-stripe .
FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
# Templates and static files are built into the binary.
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/obp-stripe .

# distroless/static has CA certificates for calling Stripe and OBP over https, and no shell.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/obp-stripe /obp-stripe
# Listen on every interface inside the container; the Service decides who can reach it.
ENV LISTEN_ADDR=:4242
# The commit the image is built from, reported in GET /monitoring/telemetry. The build copies no .git, so Go cannot find it itself.
ARG GIT_COMMIT=""
ENV GIT_COMMIT=$GIT_COMMIT
EXPOSE 4242
USER nonroot:nonroot
ENTRYPOINT ["/obp-stripe"]
