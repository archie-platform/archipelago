#!/usr/bin/env bash
# Pack one extension and print the pinned OCI manifest digest.
set -euo pipefail

dir=${1:?package directory}
ref=${2:?registry reference}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/stage" "$work/oci/blobs/sha256"

blob() { local d; d=$(sha256sum "$1" | cut -d' ' -f1); cp "$1" "$work/oci/blobs/sha256/$d"; echo "sha256:$d"; }

if [ -f "$root/$dir/manifest.json" ]; then
  jq -ce . "$root/$dir/manifest.json" >"$work/descriptor"
  jq -cn --slurpfile manifest "$work/descriptor" --rawfile script "$root/$dir/index.ts" \
    '{manifest: $manifest[0], script: $script}' >"$work/layer"
  media=application/vnd.archie.script.v1+json
  annotation=dev.archie.script.v1
else
  if [ -f "$root/$dir/main.go" ]; then
    mkdir -p "$work/stage/bin"
    (cd "$root" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' \
      -o "$work/stage/bin/$(basename "$dir")" "./$dir")
    chmod 0755 "$work/stage/bin/$(basename "$dir")"
  fi
  (cd "$root/$dir" && find . -type f ! -name package.yaml ! -name '*.go' ! -name go.mod ! -name go.sum -print0 \
    | while IFS= read -r -d '' f; do install -D -m 0644 "$f" "$work/stage/${f#./}"; done)
  (cd "$work/stage" && find . -type f -printf '%P\n' | LC_ALL=C sort >"$work/files.txt" \
    && tar --format=gnu --owner=0 --group=0 --numeric-owner --mtime=@0 --no-recursion -cf - -T "$work/files.txt" \
    | gzip -n >"$work/layer")
  yq 'del(.releases) | del(.settings[].example)' "$root/$dir/package.yaml" >"$work/descriptor"
  media=application/vnd.oci.image.layer.v1.tar+gzip
  annotation=dev.archie.package.v1
fi

printf '{}' >"$work/config.json"
config=$(blob "$work/config.json")
layer=$(blob "$work/layer")
# One manifest format across old and new packages: the descriptor is already
# published under these digests, and a manifest's whitespace is part of its
# digest.
jq -n --arg config "$config" --arg layer "$layer" --arg media "$media" --arg annotation "$annotation" \
  --argjson size "$(stat -c %s "$work/layer")" --rawfile descriptor "$work/descriptor" '{
    schemaVersion: 2,
    mediaType: "application/vnd.oci.image.manifest.v1+json",
    config: {mediaType: "application/vnd.oci.empty.v1+json", digest: $config, size: 2},
    layers: [{mediaType: $media, digest: $layer, size: $size}],
    annotations: {($annotation): $descriptor}
  }' | tr -d '\n' >"$work/manifest.json"
manifest=$(blob "$work/manifest.json")

printf '{"imageLayoutVersion":"1.0.0"}' >"$work/oci/oci-layout"
jq -n --arg d "$manifest" --argjson s "$(stat -c %s "$work/manifest.json")" \
  '{schemaVersion: 2, manifests: [{mediaType: "application/vnd.oci.image.manifest.v1+json", digest: $d, size: $s}]}' \
  >"$work/oci/index.json"
tls=true
case "$ref" in localhost[:/]* | 127.0.0.1[:/]* | "[::1]"*) tls=false ;; esac
if skopeo inspect --raw --tls-verify=$tls "docker://$ref" >"$work/existing" 2>"$work/inspect.err"; then
  existing="sha256:$(sha256sum "$work/existing" | cut -d' ' -f1)"
  if [ "$existing" != "$manifest" ]; then
    echo "package version already exists with a different digest: $ref" >&2
    exit 1
  fi
  echo "$manifest"
  exit 0
fi
if ! grep -Eq '(: manifest unknown|: name unknown)"?$' "$work/inspect.err"; then
  echo "couldn't establish whether the package version exists: $ref" >&2
  exit 1
fi
skopeo copy --preserve-digests --dest-tls-verify=$tls "oci:$work/oci" "docker://$ref" >&2
echo "$manifest"
