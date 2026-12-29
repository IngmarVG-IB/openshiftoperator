#!/usr/bin/env bash
# Checks that every place that names the release version agrees.
#
#   hack/check-version.sh            compares the files with VERSION in the Makefile
#   hack/check-version.sh 1.2.3      also requires that version (the release workflow
#                                    passes the tag)
#
# olm.skipRange matters most: the catalog holds a single version, so OLM only upgrades an
# older installation when the range covers it. A release with a stale range cannot be
# upgraded to.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

csv=config/manifests/bases/uddi-operator.clusterserviceversion.yaml
version="$(sed -n 's/^VERSION ?= //p' Makefile)"
status=0

expect() { # <where> <found> <wanted>
  if [[ "$2" != "$3" ]]; then
    echo "check-version: $1 is '$2', expected '$3'" >&2
    status=1
  fi
}

if (($# > 0)); then
  expect "VERSION in the Makefile" "${version}" "$1"
  version="$1"
fi
expect "ARG VERSION in the Dockerfile" "$(sed -n 's/^ARG VERSION=//p' Dockerfile)" "${version}"
expect "newTag in config/manager/kustomization.yaml" \
  "$(sed -n 's/^ *newTag: //p' config/manager/kustomization.yaml)" "v${version}"
expect "olm.skipRange in ${csv}" "$(sed -n 's/^ *olm.skipRange: //p' "${csv}" | tr -d "\"'")" "<${version}"
expect "the containerImage tag in ${csv}" \
  "$(sed -n 's/^ *containerImage: .*://p' "${csv}")" "v${version}"

((status == 0)) && echo "check-version: every file says ${version}"
exit "${status}"
