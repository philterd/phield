#!/bin/bash
set -e

# Pushes the images built by build-image.sh to Docker Hub and joins them into a
# single multi-architecture tag. It builds nothing.
#
# Run this by hand, from a machine holding the credential. Requires trivy
# (https://trivy.dev), which scans each image before anything is pushed.
#
# It stops if an image has a HIGH or CRITICAL vulnerability with a fix available,
# or if the version is already published. latest and -SNAPSHOT can be replaced.
#
#   SKIP_SCAN=1 ./push-image.sh ...   # push without the scan
#   OVERWRITE=1 ./push-image.sh ...   # replace a published version

# For .trivyignore, which trivy reads from the working directory.
cd "$(dirname "$0")"

VERSION=${1:-latest}
IMAGE=${IMAGE:-philterd/phield}
ARCHES=${ARCHES:-"amd64 arm64"}

# Trivy would pull an image that is not here, and scan that instead.
for arch in $ARCHES; do
    docker image inspect "${IMAGE}:${VERSION}-${arch}" > /dev/null 2>&1 || {
        echo "error: ${IMAGE}:${VERSION}-${arch} is not built. Run ./build-image.sh ${VERSION}" >&2
        exit 1
    }
done

# Only the joined tag is checked. It is created last, so a push that failed
# partway can be run again.
case "${VERSION}" in
    latest|*-SNAPSHOT) ;;
    *)
        if [ "${OVERWRITE:-0}" != "1" ]; then
            if found=$(docker buildx imagetools inspect "${IMAGE}:${VERSION}" 2>&1); then
                echo "error: ${IMAGE}:${VERSION} is already published. Set OVERWRITE=1 to replace it." >&2
                exit 1
            elif [[ "${found}" != *": not found"* ]]; then
                echo "error: could not check whether ${IMAGE}:${VERSION} is published: ${found}" >&2
                exit 1
            fi
        fi
        ;;
esac

if [ "${SKIP_SCAN:-0}" = "1" ]; then
    echo "warning: skipping the vulnerability scan (SKIP_SCAN=1)" >&2
else
    for arch in $ARCHES; do
        echo "Scanning ${IMAGE}:${VERSION}-${arch}"
        trivy image --scanners vuln --ignore-unfixed --severity HIGH,CRITICAL \
            --exit-code 1 --no-progress "${IMAGE}:${VERSION}-${arch}" || {
            echo "error: not pushed: the scan failed or found vulnerabilities that have a fix." >&2
            echo "       Rebuild with the fixes, or record an exception in .trivyignore." >&2
            exit 1
        }
    done
fi

for arch in $ARCHES; do
    docker push "${IMAGE}:${VERSION}-${arch}"
done

# Joins the pushed per-architecture images under one tag, in the registry.
sources=""
for arch in $ARCHES; do
    sources="${sources} ${IMAGE}:${VERSION}-${arch}"
done

docker buildx imagetools create -t "${IMAGE}:${VERSION}" ${sources}

echo
echo "Pushed ${IMAGE}:${VERSION} for ${ARCHES}"
