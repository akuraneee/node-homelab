FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /homeserver .

FROM alpine:3.23
RUN mkdir -p /data /run/ssh && chown 10001:10001 /data
COPY --from=build /homeserver /usr/local/bin/homeserver
USER 10001:10001
EXPOSE 3000
ENTRYPOINT ["/usr/local/bin/homeserver"]
