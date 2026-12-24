#!/usr/bin/env bash
# Regenerates pb/ from the upstream protobuf definitions pinned in buf.gen.yaml.
# Needs only Go and network access; buf and the plugins are fetched by version.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

BUF_VERSION=v1.66.1

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

go run "github.com/bufbuild/buf/cmd/buf@$BUF_VERSION" generate -o "$tmp"

# Replace pb/ only once generation produced both packages.
test -s "$tmp/pb/api/api_grpc.pb.go"
test -s "$tmp/pb/core/Tron.pb.go"
rm -rf pb
mv "$tmp/pb" pb
