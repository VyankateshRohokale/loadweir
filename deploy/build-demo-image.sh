#!/bin/sh
# Builds the small image used by configs/docker.yaml.
set -eu
cd "$(dirname "$0")/.."
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o "$out/demobackend" ./cmd/demobackend
docker build --quiet --tag loadweir-demo --file deploy/demobackend.Dockerfile "$out"
