FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /opencrabs2api ./cmd/opencrabs2api

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -g 10001 app && adduser -D -u 10001 -G app app && mkdir /data && chown app:app /data
COPY --from=build /opencrabs2api /usr/local/bin/opencrabs2api
USER app
WORKDIR /data
ENV OPENCRABS2API_LISTEN=0.0.0.0:8088
EXPOSE 8088
ENTRYPOINT ["opencrabs2api"]
CMD ["-config", "/data/config.json"]
