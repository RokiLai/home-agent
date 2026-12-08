#!/usr/bin/env bash
set -euo pipefail

OPENWRT_BASE_IMAGE_ATH79="ghcr.io/openwrt/sdk:ath79-generic-24.10.5@sha256:c35f843d26d4408a068a3aaa5d1e6ce7931aaf93ca113ac74f1b79d7baf15cba"
OPENWRT_BASE_IMAGE_RAMIPS="ghcr.io/openwrt/sdk:ramips-mt7621-24.10.5@sha256:efe8def92808098479899e0ccdbc769e457881bb5e94c722b1979b34e56c5ab0"
OPENWRT_SOURCE_URL="https://codeload.github.com/openwrt/openwrt/tar.gz/refs/tags/v24.10.5"
OPENWRT_SOURCE_DIGEST="d9649a33da8f387780fdb6b53f542c3eee5222af2eb53a849133496812d7e0d5"
OPENWRT_PACKAGES_URL="https://codeload.github.com/openwrt/packages/tar.gz/953b6d47b4e9f0ad3c39547c6d3f9a828f10e206"
OPENWRT_PACKAGES_DIGEST="dd3a77550e377f3ad3e74c57580577632090def6f359ad9e5d54d884b9948e89"

IMMORTAL_BASE_URL="https://codeload.github.com/immortalwrt/immortalwrt/tar.gz/refs/tags/v24.10.7"
IMMORTAL_BASE_DIGEST="3c6a8eb0c60a85bf0b59f1744bf1a19aa5d362718c186821072a86dd0624ed0a"
IMMORTAL_PACKAGES_URL="https://codeload.github.com/immortalwrt/packages/tar.gz/171d5f9203379f77693807d7283515a873f95df9"
IMMORTAL_PACKAGES_DIGEST="f8fcd3579c14e461f3b4cb564bbbcb3ed6b33b4f187ed958673e8e2226de3c6a"
IMMORTAL_SDK_FILE="immortalwrt-sdk-24.10.7-mediatek-filogic_gcc-13.3.0_musl.Linux-x86_64.tar.zst"
IMMORTAL_SDK_URL_PRIMARY="https://downloads.immortalwrt.org/releases/24.10.7/targets/mediatek/filogic/${IMMORTAL_SDK_FILE}"
IMMORTAL_SDK_URL_FALLBACK="https://mirror.nju.edu.cn/immortalwrt/releases/24.10.7/targets/mediatek/filogic/${IMMORTAL_SDK_FILE}"
IMMORTAL_SDK_DIGEST="d0d5552a3f91be9e3bd44e770c17d90aee7b6dc98e5884ac04773ec691e1d332"

SCHEMA_TAG="openwrt-sysroot-v1"
COMMON_BUILD_DEPS="libjson-c mbedtls zlib curl nghttp2 zstd"
ALL_ARCHES=(mips_24kc mipsel_24kc aarch64_cortex-a53)

usage() {
  cat >&2 <<'EOF'
Usage:
  build-openwrt.sh --cache-key <arch>
  build-openwrt.sh --test-only <version>
  build-openwrt.sh [--skip-tests] [--arch <arch>] <version> <out>
EOF
  exit 2
}

validate_arch() {
  case "$1" in
    mips_24kc|mipsel_24kc|aarch64_cortex-a53) return 0 ;;
    *)
      echo "unsupported OpenWrt arch: $1" >&2
      return 1
      ;;
  esac
}

arch_cache_spec() {
  local arch=$1
  validate_arch "$arch"
  case "$arch" in
    mips_24kc)
      printf '%s\n' "$SCHEMA_TAG" "$arch" "$OPENWRT_BASE_IMAGE_ATH79" \
        "$OPENWRT_SOURCE_DIGEST" "$OPENWRT_PACKAGES_DIGEST" "$COMMON_BUILD_DEPS"
      ;;
    mipsel_24kc)
      printf '%s\n' "$SCHEMA_TAG" "$arch" "$OPENWRT_BASE_IMAGE_RAMIPS" \
        "$OPENWRT_SOURCE_DIGEST" "$OPENWRT_PACKAGES_DIGEST" "$COMMON_BUILD_DEPS"
      ;;
    aarch64_cortex-a53)
      printf '%s\n' "$SCHEMA_TAG" "$arch" "$OPENWRT_BASE_IMAGE_ATH79" \
        "$IMMORTAL_SDK_DIGEST" "$IMMORTAL_BASE_DIGEST" "$IMMORTAL_PACKAGES_DIGEST" \
        "$COMMON_BUILD_DEPS openssl"
      ;;
  esac
}

print_cache_key() {
  local arch=$1 hash
  validate_arch "$arch"
  hash=$(arch_cache_spec "$arch" | shasum -a 256 | awk '{print substr($1, 1, 16)}')
  if [[ -z "$hash" ]]; then
    echo "failed to compute cache key for $arch" >&2
    return 1
  fi
  printf '%s-%s-%s\n' "$SCHEMA_TAG" "$arch" "$hash"
}

cache_key_arch=""
test_only_version=""
skip_tests=0
target_arch=""
positional=()

while [[ $# -gt 0 ]]; do
  case "$1" in
    --cache-key)
      [[ $# -ge 2 ]] || usage
      cache_key_arch=$2
      shift 2
      ;;
    --test-only)
      [[ $# -ge 2 ]] || usage
      test_only_version=$2
      shift 2
      ;;
    --skip-tests)
      skip_tests=1
      shift
      ;;
    --arch)
      [[ $# -ge 2 ]] || usage
      target_arch=$2
      validate_arch "$target_arch"
      shift 2
      ;;
    -h|--help)
      usage
      ;;
    --)
      shift
      positional+=("$@")
      break
      ;;
    -*)
      echo "unknown option: $1" >&2
      usage
      ;;
    *)
      positional+=("$1")
      shift
      ;;
  esac
done

if [[ -n "$cache_key_arch" ]]; then
  [[ -z "$test_only_version" && -z "$target_arch" && "$skip_tests" -eq 0 && "${#positional[@]}" -eq 0 ]] || usage
  print_cache_key "$cache_key_arch"
  exit 0
fi

root=$(cd "$(dirname "$0")/../.." && pwd)
recipe="$root/packaging/openwrt/homeagent-agent"
source="$root/cmd/homeagent-agent-openwrt"
package_release=$(sed -nE 's/^PKG_RELEASE:=([0-9]+)$/\1/p' "$recipe/Makefile")
test -n "$package_release"

validate_makefile_version() {
  local expected=$1 actual
  actual=$(sed -nE 's/^PKG_VERSION:=(.+)$/\1/p' "$recipe/Makefile")
  test "$expected" = "$actual"
}

run_integration_tests() {
  local ver=$1
  local next_version="v${ver%.*}.$(( 10#${ver##*.} + 1 ))"
  docker run --rm -v "$source:/source:ro" -e "VERSION=v$ver" -e "NEXT_VERSION=$next_version" alpine:3.22 sh -euc '
    apk add --no-cache build-base curl-dev json-c-dev python3 openssl
    make -C /source OUT=/tmp/agent VERSION="$VERSION"
    make -C /source OUT=/tmp/next-agent VERSION="$VERSION-next"
    python3 /source/tests/integration.py /tmp/agent --upgrade /tmp/next-agent --https
    printf "DISTRIB_ARCH=\047mipsel_24kc\047\n" > /etc/openwrt_release
    make -C /source OUT=/tmp/agent-ipk ARCH=mipsle VERSION="$VERSION"
    make -C /source OUT=/tmp/next-ipk ARCH=mipsle VERSION="$NEXT_VERSION"
    python3 /source/tests/integration.py /tmp/agent-ipk --upgrade /tmp/next-ipk --https --openwrt-package
    printf "DISTRIB_ARCH=\047aarch64_cortex-a53\047\n" > /etc/openwrt_release
    make -C /source OUT=/tmp/agent-arm64-ipk ARCH=arm64 VERSION="$VERSION"
    make -C /source OUT=/tmp/next-arm64-ipk ARCH=arm64 VERSION="$NEXT_VERSION"
    python3 /source/tests/integration.py /tmp/agent-arm64-ipk --upgrade /tmp/next-arm64-ipk --https --openwrt-package
  '
}

if [[ -n "$test_only_version" ]]; then
  [[ -z "$target_arch" && "$skip_tests" -eq 0 && "${#positional[@]}" -eq 0 ]] || usage
  validate_makefile_version "$test_only_version"
  run_integration_tests "$test_only_version"
  exit 0
fi

[[ "${#positional[@]}" -eq 2 ]] || usage
version=${positional[0]}
out=${positional[1]}
validate_makefile_version "$version"

mkdir -p "$out"
out=$(cd "$out" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
# The SDK runs as buildbot, a different user from the Linux runner.
chmod 711 "$stage"

if [[ "$skip_tests" -eq 0 ]]; then
  run_integration_tests "$version"
fi

has_sysroot_cache() {
  local arch=$1
  [[ -n "${OPENWRT_DEPS_CACHE:-}" && -s "$OPENWRT_DEPS_CACHE/sysroot-${arch}.tar.zst" ]]
}

fetch() {
  local file=$1 digest=$2 save_to_cache=$3
  shift 3
  if [[ -n "${OPENWRT_SOURCE_CACHE:-}" && -f "$OPENWRT_SOURCE_CACHE/$file" ]]; then
    cp "$OPENWRT_SOURCE_CACHE/$file" "$stage/$file"
    if (cd "$stage" && printf '%s  %s\n' "$digest" "$file" | shasum -a 256 -c); then
      chmod 644 "$stage/$file"
      return 0
    fi
    rm -f "$stage/$file"
    echo "[openwrt] cached $file failed checksum; redownloading" >&2
  fi

  local downloaded=0 url
  for url in "$@"; do
    if curl -fLsS --retry 3 --max-time 180 "$url" -o "$stage/$file.tmp"; then
      mv "$stage/$file.tmp" "$stage/$file"
      downloaded=1
      break
    fi
    rm -f "$stage/$file.tmp"
  done
  if [[ "$downloaded" -ne 1 ]]; then
    echo "failed to download $file from all mirrors" >&2
    return 1
  fi
  (cd "$stage" && printf '%s  %s\n' "$digest" "$file" | shasum -a 256 -c)
  chmod 644 "$stage/$file"
  if [[ "$save_to_cache" == "1" && -n "${OPENWRT_SOURCE_CACHE:-}" ]]; then
    mkdir -p "$OPENWRT_SOURCE_CACHE"
    cp "$stage/$file" "$OPENWRT_SOURCE_CACHE/$file.tmp.$$"
    chmod 644 "$OPENWRT_SOURCE_CACHE/$file.tmp.$$"
    mv "$OPENWRT_SOURCE_CACHE/$file.tmp.$$" "$OPENWRT_SOURCE_CACHE/$file"
  fi
}

selected_arches=()
if [[ -n "$target_arch" ]]; then
  selected_arches=("$target_arch")
else
  selected_arches=("${ALL_ARCHES[@]}")
fi

need_openwrt_base=0
need_arm64_sdk=0
need_immortal_sources=0
for arch in "${selected_arches[@]}"; do
  case "$arch" in
    mips_24kc|mipsel_24kc)
      has_sysroot_cache "$arch" || need_openwrt_base=1
      ;;
    aarch64_cortex-a53)
      need_arm64_sdk=1
      has_sysroot_cache "$arch" || need_immortal_sources=1
      ;;
  esac
done

if [[ "$need_openwrt_base" -eq 1 ]]; then
  fetch source.tar.gz "$OPENWRT_SOURCE_DIGEST" 0 "$OPENWRT_SOURCE_URL"
  fetch packages.tar.gz "$OPENWRT_PACKAGES_DIGEST" 0 "$OPENWRT_PACKAGES_URL"
fi
if [[ "$need_immortal_sources" -eq 1 ]]; then
  fetch immortal-base.tar.gz "$IMMORTAL_BASE_DIGEST" 0 "$IMMORTAL_BASE_URL"
  fetch immortal-packages.tar.gz "$IMMORTAL_PACKAGES_DIGEST" 0 "$IMMORTAL_PACKAGES_URL"
fi
if [[ "$need_arm64_sdk" -eq 1 ]]; then
  fetch "$IMMORTAL_SDK_FILE" "$IMMORTAL_SDK_DIGEST" 1 "$IMMORTAL_SDK_URL_PRIMARY" "$IMMORTAL_SDK_URL_FALLBACK"
fi

make_jobs=""
if [[ "${#selected_arches[@]}" -gt 1 ]]; then
  make_jobs=2
fi

build() {
  local image=$1 arch=$2 base=${3:-source.tar.gz} packages=${4:-packages.tar.gz} sdk_archive=${5:-}
  local sysroot_archive="" save_sysroot=0 mode="cold" start_ts end_ts
  start_ts=$(date +%s)
  if has_sysroot_cache "$arch"; then
    sysroot_archive="sysroot-${arch}.tar.zst"
    cp "$OPENWRT_DEPS_CACHE/$sysroot_archive" "$stage/$sysroot_archive"
    chmod 644 "$stage/$sysroot_archive"
    mode="cached"
  elif [[ -n "${OPENWRT_DEPS_CACHE:-}" ]]; then
    save_sysroot=1
  fi
  echo "[openwrt] arch=${arch} mode=${mode}"

  mkdir "$stage/$arch"
  chmod 777 "$stage/$arch"
  docker run --rm --platform linux/amd64 \
    -v "$recipe:/recipe:ro" -v "$source:/source:ro" \
    -v "$stage:/sources:ro" \
    -e "BASE_ARCHIVE=$base" -e "PACKAGES_ARCHIVE=$packages" -e "SDK_ARCHIVE=$sdk_archive" \
    -e "SYSROOT_ARCHIVE=$sysroot_archive" -e "SAVE_SYSROOT=$save_sysroot" \
    -e "MAKE_JOBS=$make_jobs" \
    -v "$stage/$arch:/out" \
    -e "PACKAGE_ARCH=$arch" -e "PACKAGE_VERSION=$version-r$package_release" \
    "$image" bash -euc '
      cd /builder
      if [[ -n "$SDK_ARCHIVE" ]]; then
        mkdir /tmp/immortal-sdk
        /builder/staging_dir/host/bin/zstd -dc "/sources/$SDK_ARCHIVE" |
          tar -xf - -C /tmp/immortal-sdk --strip-components=1
        cd /tmp/immortal-sdk
      fi
      mkdir -p package/homeagent-agent-openwrt
      cp -R /recipe/. package/homeagent-agent-openwrt/
      if [[ -n "$SYSROOT_ARCHIVE" ]]; then
        /builder/staging_dir/host/bin/zstd -dc "/sources/$SYSROOT_ARCHIVE" |
          tar --overwrite -xf - -C .
      else
        mkdir -p /tmp/base /tmp/packages package/homeagent-deps
        tar -xzf "/sources/$BASE_ARCHIVE" -C /tmp/base --strip-components=1
        tar -xzf "/sources/$PACKAGES_ARCHIVE" -C /tmp/packages --strip-components=1
        cp -R /tmp/base/package/libs/{libjson-c,mbedtls,zlib} package/homeagent-deps/
        cp -R /tmp/packages/net/curl /tmp/packages/libs/nghttp2 /tmp/packages/utils/zstd package/homeagent-deps/
        if [[ -n "$SDK_ARCHIVE" ]]; then
          cp -R /tmp/base/package/libs/openssl package/homeagent-deps/
        fi
      fi
      if [[ -n "$SDK_ARCHIVE" ]]; then
        # Build only this package and its dependencies. The SDK enables all
        # modules by default, including an OpenSSL engine that packages the kernel.
        printf "# CONFIG_ALL is not set\n# CONFIG_ALL_NONSHARED is not set\n# CONFIG_ALL_KMODS is not set\n# CONFIG_PACKAGE_libopenssl-afalg is not set\n" >> .config
        printf "\nCONFIG_TARGET_mediatek=y\nCONFIG_TARGET_mediatek_filogic=y\n" >> .config
      fi
      # Keep the target and subtarget supplied by the SDK.
      printf "\nCONFIG_PACKAGE_homeagent-agent-openwrt=m\n" >> .config
      make defconfig > /out/config.log 2>&1 || { tail -100 /out/config.log; exit 1; }
      jobs=${MAKE_JOBS:-$(nproc 2>/dev/null || echo 4)}
      make -j"$jobs" package/homeagent-agent-openwrt/compile V=s HOMEAGENT_SOURCE=/source \
        > /out/build.log 2>&1 || { tail -100 /out/build.log; exit 1; }
      asset="homeagent-agent-openwrt_${PACKAGE_VERSION}_${PACKAGE_ARCH}.ipk"
      archive="bin/packages/$PACKAGE_ARCH/base/$asset"
      if [[ ! -s "$archive" ]]; then
        printf "OpenWrt SDK did not produce %s\n" "$archive" >&2
        exit 1
      fi
      control=$(tar -xzOf "$archive" ./control.tar.gz | tar -xzOf - ./control)
      for expected in "Package: homeagent-agent-openwrt" "Version: ${PACKAGE_VERSION}" "Architecture: ${PACKAGE_ARCH}"; do
        if ! grep -Fq "$expected" <<<"$control"; then
          printf "IPK control metadata missing %s:\n%s\n" "$expected" "$control" >&2
          exit 1
        fi
      done
      depends_line=$(printf "%s\n" "$control" | sed -nE "s/^Depends: //p")
      for dep in libc libcurl4 libjson-c5 ca-bundle dropbear ubus; do
        if [[ ", ${depends_line}, " != *", ${dep}, "* ]]; then
          printf "IPK Depends missing %s: %s\n" "$dep" "$depends_line" >&2
          exit 1
        fi
      done
      cp "$archive" /out/package.ipk
      chmod 644 /out/package.ipk
      if [[ -z "$SYSROOT_ARCHIVE" && "$SAVE_SYSROOT" == "1" ]]; then
        tar -cf - staging_dir/target-*/usr/include staging_dir/target-*/usr/lib staging_dir/target-*/pkginfo |
          /builder/staging_dir/host/bin/zstd -T0 -3 -o /out/sysroot.tar.zst
        chmod 644 /out/sysroot.tar.zst
      fi
    '
  test -s "$stage/$arch/package.ipk"
  cp "$stage/$arch/package.ipk" "$out/homeagent-agent-openwrt-$arch.ipk"
  if [[ -s "$stage/$arch/sysroot.tar.zst" && -n "${OPENWRT_DEPS_CACHE:-}" ]]; then
    mkdir -p "$OPENWRT_DEPS_CACHE"
    cp "$stage/$arch/sysroot.tar.zst" "$OPENWRT_DEPS_CACHE/sysroot-${arch}.tar.zst.tmp.$$"
    chmod 644 "$OPENWRT_DEPS_CACHE/sysroot-${arch}.tar.zst.tmp.$$"
    mv "$OPENWRT_DEPS_CACHE/sysroot-${arch}.tar.zst.tmp.$$" "$OPENWRT_DEPS_CACHE/sysroot-${arch}.tar.zst"
  fi
  end_ts=$(date +%s)
  echo "[openwrt] arch=${arch} completed in $((end_ts - start_ts))s"
}

pids=()
for arch in "${selected_arches[@]}"; do
  case "$arch" in
    mips_24kc)
      build "$OPENWRT_BASE_IMAGE_ATH79" mips_24kc &
      pids+=($!)
      ;;
    mipsel_24kc)
      build "$OPENWRT_BASE_IMAGE_RAMIPS" mipsel_24kc &
      pids+=($!)
      ;;
    aarch64_cortex-a53)
      build "$OPENWRT_BASE_IMAGE_ATH79" aarch64_cortex-a53 immortal-base.tar.gz immortal-packages.tar.gz "$IMMORTAL_SDK_FILE" &
      pids+=($!)
      ;;
  esac
done

status=0
for pid in "${pids[@]}"; do
  wait "$pid" || status=1
done
exit "$status"
