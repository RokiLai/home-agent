#!/usr/bin/env bash
set -euo pipefail

version=${1:?missing OpenWrt release version}
out=${2:?missing output directory}
root=$(cd "$(dirname "$0")/../.." && pwd)
recipe="$root/packaging/openwrt/homeagent-agent"
source="$root/cmd/homeagent-agent-openwrt"
package_release=$(sed -nE 's/^PKG_RELEASE:=([0-9]+)$/\1/p' "$recipe/Makefile")
test "$version" = "$(sed -nE 's/^PKG_VERSION:=(.+)$/\1/p' "$recipe/Makefile")"
test -n "$package_release"
mkdir -p "$out"
out=$(cd "$out" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

# Exercise the wire protocol and upgrade path on the runner before cross-compiling.
next_version="v${version%.*}.$(( ${version##*.} + 1 ))"
docker run --rm -v "$source:/source:ro" -e "VERSION=v$version" -e "NEXT_VERSION=$next_version" alpine:3.22 sh -euc '
  apk add --no-cache build-base curl-dev json-c-dev python3 openssl
  make -C /source OUT=/tmp/agent VERSION="$VERSION"
  make -C /source OUT=/tmp/next-agent VERSION="$VERSION-next"
  python3 /source/tests/integration.py /tmp/agent --upgrade /tmp/next-agent --https
  # Exercise IPK handling with native binaries advertising the MIPSLE package ABI.
  printf "DISTRIB_ARCH=\047mipsel_24kc\047\n" > /etc/openwrt_release
  make -C /source OUT=/tmp/agent-ipk ARCH=mipsle VERSION="$VERSION"
  make -C /source OUT=/tmp/next-ipk ARCH=mipsle VERSION="$NEXT_VERSION"
  python3 /source/tests/integration.py /tmp/agent-ipk --upgrade /tmp/next-ipk --https --openwrt-package
'

fetch() {
  local file=$1 url=$2 digest=$3
  if [[ -n "${OPENWRT_SOURCE_CACHE:-}" && -f "$OPENWRT_SOURCE_CACHE/$file" ]]; then
    cp "$OPENWRT_SOURCE_CACHE/$file" "$stage/$file"
  else
    curl -fLsS --retry 3 --max-time 180 "$url" -o "$stage/$file"
  fi
  (cd "$stage" && printf '%s  %s\n' "$digest" "$file" | shasum -a 256 -c)
}

fetch source.tar.gz https://codeload.github.com/openwrt/openwrt/tar.gz/refs/tags/v24.10.5 \
  d9649a33da8f387780fdb6b53f542c3eee5222af2eb53a849133496812d7e0d5
fetch packages.tar.gz https://codeload.github.com/openwrt/packages/tar.gz/953b6d47b4e9f0ad3c39547c6d3f9a828f10e206 \
  dd3a77550e377f3ad3e74c57580577632090def6f359ad9e5d54d884b9948e89

build() {
  local image=$1 arch=$2
  mkdir "$stage/$arch"
  chmod 777 "$stage/$arch"
  docker run --rm --platform linux/amd64 \
    -v "$recipe:/recipe:ro" -v "$source:/source:ro" \
    -v "$stage/source.tar.gz:/sources/base.tar.gz:ro" \
    -v "$stage/packages.tar.gz:/sources/packages.tar.gz:ro" \
    -v "$stage/$arch:/out" \
    -e "PACKAGE_ARCH=$arch" -e "PACKAGE_VERSION=$version-r$package_release" \
    "$image" bash -euc '
      cd /builder
      mkdir -p /tmp/base /tmp/packages package/homeagent-agent-openwrt package/homeagent-deps
      tar -xzf /sources/base.tar.gz -C /tmp/base --strip-components=1
      tar -xzf /sources/packages.tar.gz -C /tmp/packages --strip-components=1
      cp -R /recipe/. package/homeagent-agent-openwrt/
      cp -R /tmp/base/package/libs/{libjson-c,mbedtls,zlib,libubox} package/homeagent-deps/
      cp -R /tmp/base/package/utils/lua /tmp/base/package/network/services/dropbear \
        /tmp/base/package/system/{ca-certificates,ubus} package/homeagent-deps/
      cp -R /tmp/packages/net/curl /tmp/packages/libs/nghttp2 /tmp/packages/utils/zstd package/homeagent-deps/
      # Keep the target and subtarget supplied by the SDK.
      printf "\nCONFIG_PACKAGE_homeagent-agent-openwrt=m\n" >> .config
      make defconfig > /out/config.log 2>&1 || { tail -100 /out/config.log; exit 1; }
      make -j4 package/homeagent-agent-openwrt/compile V=s HOMEAGENT_SOURCE=/source \
        > /out/build.log 2>&1 || { tail -100 /out/build.log; exit 1; }
      asset="homeagent-agent-openwrt_${PACKAGE_VERSION}_${PACKAGE_ARCH}.ipk"
      archive="bin/packages/$PACKAGE_ARCH/base/$asset"
      if [[ ! -s "$archive" ]]; then
        printf "OpenWrt SDK did not produce %s\n" "$archive" >&2
        exit 1
      fi
      cp "$archive" /out/package.ipk
    '
  test -s "$stage/$arch/package.ipk"
  cp "$stage/$arch/package.ipk" "$out/homeagent-agent-openwrt-$arch.ipk"
}

build ghcr.io/openwrt/sdk:ath79-generic-24.10.5@sha256:c35f843d26d4408a068a3aaa5d1e6ce7931aaf93ca113ac74f1b79d7baf15cba mips_24kc &
big_endian=$!
build ghcr.io/openwrt/sdk:ramips-mt7621-24.10.5@sha256:efe8def92808098479899e0ccdbc769e457881bb5e94c722b1979b34e56c5ab0 mipsel_24kc &
little_endian=$!
status=0
wait "$big_endian" || status=1
wait "$little_endian" || status=1
exit "$status"
