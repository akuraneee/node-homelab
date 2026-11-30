# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
FROM node:24-alpine3.23@sha256:3946fb783fdce8a2812136ea694bc95c698c4f4096f3fd18568dc27a8ac389dc AS frontend
RUN --mount=type=bind,source=ui,target=/source \
    --mount=type=tmpfs,target=/work \
    --mount=type=secret,id=build_ca \
    if [ -f /run/secrets/build_ca ]; then export NODE_EXTRA_CA_CERTS=/run/secrets/build_ca; fi; \
    cp -a /source/. /work/ && cd /work \
    && npm ci --no-audit --no-fund --cache /work/.npm-cache \
    && npm run build \
    && cp -a dist /ui-dist

FROM golang:1.26-alpine3.23@sha256:23f198931d4bd83b4f5a613bd75656257ae8bf832dcbc2db80e1050b5219ca2a AS builder
RUN --mount=type=bind,target=/source \
    --mount=type=bind,from=frontend,source=/ui-dist,target=/frontend \
    --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=tmpfs,target=/work \
    --mount=type=tmpfs,target=/tmp \
    --mount=type=secret,id=build_ca \
    if [ -f /run/secrets/build_ca ]; then \
        cat /etc/ssl/certs/ca-certificates.crt /run/secrets/build_ca > /tmp/node-build-ca.crt; \
        export SSL_CERT_FILE=/tmp/node-build-ca.crt; \
    fi; \
    cp /source/go.mod /source/go.sum /work/ \
    && cp -a /source/cmd /source/internal /work/ \
    && mkdir /work/ui \
    && cp /source/ui/assets.go /work/ui/ \
    && cp -a /frontend /work/ui/dist \
    && cd /work \
    && CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o /out/node ./cmd/node

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
RUN addgroup -S -g 11080 node && adduser -S -D -H -u 11080 -G node node \
    && install -d -m 0700 -o node -g node /data \
    && install -d -m 0770 -o node -g node /run/node-docker
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/node /usr/local/bin/node
COPY LICENSE /usr/share/licenses/NODE/LICENSE
USER 11080:11080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/node"]
CMD ["serve"]
