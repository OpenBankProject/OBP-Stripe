# OBP-Stripe container image. Build from the repository root:
#   docker build -t obp-stripe .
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
EXPOSE 4242
USER nonroot:nonroot
ENTRYPOINT ["/obp-stripe"]
