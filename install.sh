#!/usr/bin/env sh
set -eu

REPO="${REPO:-hzcht/librewrap}"
VERSION="${VERSION:-latest}"
INSTALL_DIR="${INSTALL_DIR:-$HOME/.local/bin}"

os="$(uname -s | tr '[:upper:]' '[:lower:]')"
arch="$(uname -m)"

case "$os" in
  linux)
    case "$arch" in
      x86_64|amd64) asset_arch="x64" ;;
      i386|i686) asset_arch="x32" ;;
      aarch64|arm64) asset_arch="arm64" ;;
      armv6l) asset_arch="armv6" ;;
      armv7l|armv7*) asset_arch="armv7" ;;
      *) echo "Unsupported Linux architecture: $arch" >&2; exit 1 ;;
    esac
    ;;
  darwin)
    case "$arch" in
      x86_64|amd64) asset_arch="x64" ;;
      arm64|aarch64) asset_arch="arm64" ;;
      *) echo "Unsupported macOS architecture: $arch" >&2; exit 1 ;;
    esac
    ;;
  *)
    echo "Unsupported OS: $os" >&2
    exit 1
    ;;
esac

if [ "$VERSION" = "latest" ]; then
  release_json="$(curl -fsSL -H "User-Agent: librewrap-installer" "https://api.github.com/repos/${REPO}/releases/latest")"
  tag="$(printf '%s' "$release_json" | sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)"
  if [ -z "$tag" ]; then
    echo "Could not determine the latest release tag" >&2
    exit 1
  fi
else
  tag="$VERSION"
fi
version="${tag#v}"
asset="librewrap_${version}_${os}_${asset_arch}.zip"
base_url="https://github.com/${REPO}/releases/download/${tag}"

tmp_dir="$(mktemp -d 2>/dev/null || mktemp -d -t librewrap)"
trap 'rm -rf "$tmp_dir"' EXIT
zip_path="${tmp_dir}/${asset}"

curl -fsSL -H "User-Agent: librewrap-installer" -o "$zip_path" "${base_url}/${asset}"
curl -fsSL -H "User-Agent: librewrap-installer" -o "${tmp_dir}/checksums.txt" "${base_url}/checksums.txt"

expected="$(grep -E "[[:space:]]${asset}\$" "${tmp_dir}/checksums.txt" | awk '{print $1}' | head -n 1)"
if [ -z "$expected" ]; then
  echo "No checksum entry for ${asset}" >&2
  exit 1
fi
if command -v sha256sum >/dev/null 2>&1; then
  actual="$(sha256sum "$zip_path" | awk '{print $1}')"
else
  actual="$(shasum -a 256 "$zip_path" | awk '{print $1}')"
fi
if [ "$actual" != "$expected" ]; then
  echo "Checksum mismatch for ${asset}" >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"
if command -v unzip >/dev/null 2>&1; then
  unzip -qo "$zip_path" -d "$INSTALL_DIR"
elif command -v python3 >/dev/null 2>&1; then
  python3 -m zipfile -e "$zip_path" "$INSTALL_DIR"
else
  echo "unzip or python3 is required to install ${asset}" >&2
  exit 1
fi
chmod +x "${INSTALL_DIR}/librewrap"
echo "Installed librewrap ${tag} to ${INSTALL_DIR}/librewrap"
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *) echo "Add ${INSTALL_DIR} to PATH to run librewrap directly." ;;
esac
