FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
WORKDIR /src

RUN apk add --no-cache ca-certificates

COPY go.mod ./
RUN go mod download

COPY . .
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/jmap-sorter ./cmd/jmap-sorter

FROM scratch
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/jmap-sorter /jmap-sorter
USER 65532:65532
VOLUME ["/data"]
EXPOSE 8080
ENTRYPOINT ["/jmap-sorter"]
