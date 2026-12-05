# syntax=docker/dockerfile:1
# Build: a static binary, no cgo. Run: distroless, non-root, no shell.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mc ./cmd/mc

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/mc /mc
ENTRYPOINT ["/mc"]
CMD ["run"]
