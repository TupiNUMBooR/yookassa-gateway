# Dockerfile
FROM golang:1.27.4-alpine AS build
WORKDIR /src
RUN apk add --no-cache ca-certificates
COPY certs/ /usr/local/share/ca-certificates/
RUN update-ca-certificates
COPY src/go.* ./
RUN go mod download
COPY src/ ./
RUN CGO_ENABLED=0 go test -mod=mod ./...
ARG VERSION
RUN mkdir -p /out/etc/ssl/certs /out/data && \
    cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/ && \
    CGO_ENABLED=0 go build -mod=mod -trimpath -ldflags="-s -w -X=main.version=${VERSION:?}" -o /out/server .

FROM scratch
COPY --from=build /out/ /
ENTRYPOINT ["/server"]
