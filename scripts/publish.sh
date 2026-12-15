#!/usr/bin/env bash
# Pack every package to REGISTRY and publish the signed catalogue that lists
# them, the one archie-core's Extensions page installs from. The signer stamps
# the catalogue with its issue time and signs it; archie-core refuses a
# catalogue older than the newest it has accepted, so the stamp is what keeps
# an older validly signed catalogue from being replayed.
# The signing seed and trusted public key are supplied in the environment.
# Each package is <surface>-<name>:<version>; the catalogue is catalogue:latest.
set -euo pipefail

registry=${1:?registry prefix, e.g. ghcr.io/archie-platform/archipelago}
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

echo "trust root $(go -C "$root" run ./scripts/catalogue key)" >&2
printf '{"packages":[]}' >"$work/preflight.json"
go -C "$root" run ./scripts/catalogue "$work/preflight.json" "$work/preflight.stamped.json" >/dev/null

entries=()
while IFS= read -r descriptor; do
  dir=$(dirname "${descriptor#"$root"/}")
  surface=$(dirname "$dir")
  name=$(basename "$dir")
  case "$surface" in channels | connectors | guards | secret-engines | forge) continue ;; esac
  version=$(yq -r .version "$descriptor")
  reference="$registry/$surface-$name"
  digest=$("$root/scripts/pack.sh" "$dir" "$reference:$version")
  entries+=("$(jq -cn --arg name "$name" --arg surface "$surface" --arg version "$version" \
    --arg description "$(yq -r '.description // ""' "$descriptor")" \
    --arg reference "$reference" --arg digest "$digest" \
    '{name: $name, surface: $surface, version: $version, description: $description, reference: $reference, digest: $digest}')")
done < <(find "$root" -mindepth 3 -maxdepth 3 -name package.yaml -not -path '*/sdk/*' | LC_ALL=C sort)

while IFS= read -r descriptor; do
  dir=${descriptor#"$root/"}
  dir=${dir%/manifest.json}
  name=$(basename "$dir")
  jq -e --arg name "$name" '.name == $name and (.version | type == "string" and length > 0)' "$descriptor" >/dev/null
  version=$(jq -r .version "$descriptor")
  # The surface follows the contract the manifest declares, as archie-core reads it.
  surface=$(jq -r 'if (.capabilities.judge // false) then "guards"
    elif ([.operations[]? | select(.class == "secret")] | length) > 0 then "secret-engines"
    else "connectors" end' "$descriptor")
  reference="$registry/$surface-$name"
  digest=$("$root/scripts/pack.sh" "$dir" "$reference:$version")
  entries+=("$(jq -cn --arg name "$name" --arg surface "$surface" --arg version "$version" \
    --arg description "$(jq -r '.description // ""' "$descriptor")" \
    --arg reference "$reference" --arg digest "$digest" \
    '{name: $name, surface: $surface, version: $version, description: $description, reference: $reference, digest: $digest}')")
done < <(find "$root/packages" -mindepth 2 -maxdepth 2 -name manifest.json | LC_ALL=C sort)

printf '%s\n' "${entries[@]}" | jq -cs '{packages: .}' | tr -d '\n' >"$work/catalogue.json"
signature=$(go -C "$root" run ./scripts/catalogue "$work/catalogue.json" "$work/catalogue.stamped.json")

mkdir -p "$work/oci/blobs/sha256"
blob() { local d; d=$(sha256sum "$1" | cut -d' ' -f1); cp "$1" "$work/oci/blobs/sha256/$d"; echo "sha256:$d"; }
printf '{}' >"$work/config.json"
config=$(blob "$work/config.json")
layer=$(blob "$work/catalogue.stamped.json")
jq -n --arg config "$config" --arg layer "$layer" --arg signature "$signature" \
  --argjson size "$(stat -c %s "$work/catalogue.stamped.json")" '{
    schemaVersion: 2,
    mediaType: "application/vnd.oci.image.manifest.v1+json",
    artifactType: "application/vnd.archie.catalogue.v1+json",
    config: {mediaType: "application/vnd.oci.empty.v1+json", digest: $config, size: 2},
    layers: [{mediaType: "application/vnd.archie.catalogue.v1+json", digest: $layer, size: $size}],
    annotations: {"dev.archie.catalogue.signature.v1": $signature}
  }' | tr -d '\n' >"$work/manifest.json"
manifest=$(blob "$work/manifest.json")
printf '{"imageLayoutVersion":"1.0.0"}' >"$work/oci/oci-layout"
jq -n --arg d "$manifest" --argjson s "$(stat -c %s "$work/manifest.json")" \
  '{schemaVersion: 2, manifests: [{mediaType: "application/vnd.oci.image.manifest.v1+json", digest: $d, size: $s}]}' \
  >"$work/oci/index.json"
tls=true
case "$registry" in localhost[:/]* | 127.0.0.1[:/]* | "[::1]"*) tls=false ;; esac
skopeo copy --preserve-digests --dest-tls-verify=$tls "oci:$work/oci" "docker://$registry/catalogue:latest" >&2
echo "published $(jq '.packages | length' "$work/catalogue.stamped.json") packages"
