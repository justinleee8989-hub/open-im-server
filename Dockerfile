FROM golang:alpine AS builder

ARG RELEASE=false
ARG COMPRESS=false
WORKDIR /openim-server

RUN apk add --no-cache upx

RUN go install github.com/magefile/mage@latest

# Modules first, so a source change reuses the downloaded dependencies.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN RELEASE=${RELEASE} COMPRESS=${COMPRESS} mage build
RUN mage -compile ./mage -ldflags "-s -w"

FROM alpine:latest

WORKDIR /openim-server

COPY --from=builder /openim-server/_output ./_output
COPY --from=builder /openim-server/config ./config
COPY --from=builder /openim-server/start-config.yml ./start-config.yml
COPY --from=builder /openim-server/mage ./mage

ENTRYPOINT ["sh", "-c", "./mage start && sleep infinity"]