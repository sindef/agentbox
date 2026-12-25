FROM golang:1.23-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /out/agentboxd ./cmd/agentboxd

FROM alpine:3.21
LABEL org.opencontainers.image.source="https://github.com/sindef/agentbox"
RUN apk add --no-cache ca-certificates
COPY --from=build /out/agentboxd /usr/local/bin/agentboxd
VOLUME /data
EXPOSE 2222 4000
ENTRYPOINT ["/usr/local/bin/agentboxd"]
