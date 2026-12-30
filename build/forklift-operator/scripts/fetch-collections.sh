#!/usr/bin/env bash
# Prefetch ansible collections (operator/requirements.yml) into
# build/forklift-operator/prefetch/, so image builds reuse the cache
# instead of downloading from galaxy.ansible.com every time.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"       # build/forklift-operator/scripts
prefetch="$(dirname "$here")/prefetch"      # build/forklift-operator/prefetch
requirements="$here/../../../operator/requirements.yml"
galaxy="${GALAXY_DOWNLOAD_BASE:-https://galaxy.ansible.com/download}"
mkdir -p "$prefetch"

while read -r coll ver; do
    f="$prefetch/${coll//./-}-$ver.tar.gz"
    if [[ -s "$f" ]] && gzip -t "$f" 2>/dev/null; then
        echo "cached: $f"
        continue
    fi
    echo "fetching: $f"
    curl -fL --retry 5 --retry-delay 10 --retry-all-errors \
        -o "$f" "$galaxy/${coll//./-}-$ver.tar.gz" \
     || curl -fL --retry 5 -o "$f" "$galaxy/$coll-$ver.tar.gz"
done < <(awk '/name:/{c=$NF} /version:/{gsub(/"/,"",$NF); print c,$NF}' "$requirements")
