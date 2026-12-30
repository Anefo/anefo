#!/bin/sh
# Installs anefo:
#
#   curl -fsSL https://raw.githubusercontent.com/anefo/anefo/main/install.sh | sh
#
# ANEFO_VERSION=v0.1.0 chooses a version, and ANEFO_INSTALL a folder. It never uses sudo.
set -eu

fail() {
  echo "error: $1" >&2
  exit 1
}

# In a function, so that half a download does nothing.
main() {
  releases=${ANEFO_RELEASES:-https://github.com/anefo/anefo/releases}
  version=${ANEFO_VERSION:-latest}

  case $(uname -s) in
    Darwin) os=darwin ;;
    Linux) os=linux ;;
    *) fail "anefo runs on macOS and Linux, not on $(uname -s)" ;;
  esac
  case $(uname -m) in
    arm64 | aarch64) arch=arm64 ;;
    x86_64 | amd64) arch=amd64 ;;
    *) fail "there is no anefo for the processor $(uname -m)" ;;
  esac
  # A terminal for Intel programs says that this is an Intel Mac.
  if [ "$os" = darwin ] && [ "$(sysctl -in hw.optional.arm64 2>/dev/null)" = 1 ]; then arch=arm64; fi

  if [ "$version" = latest ]; then from=$releases/latest/download; else from=$releases/download/$version; fi
  file=anefo_${os}_$arch.tar.gz
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  trap 'exit 1' HUP INT TERM
  curl -fsSL --retry 3 -o "$work/$file" "$from/$file" || fail "could not download $from/$file"
  curl -fsSL --retry 3 -o "$work/checksums.txt" "$from/checksums.txt" || fail "could not download $from/checksums.txt"

  wanted=$(awk -v file="$file" '$2 == file { print $1 }' "$work/checksums.txt")
  if command -v sha256sum >/dev/null; then got=$(sha256sum "$work/$file"); else got=$(shasum -a 256 "$work/$file"); fi
  if [ -z "$wanted" ] || [ "$wanted" != "${got%% *}" ]; then fail "the download is damaged, try again"; fi
  tar -xzf "$work/$file" -C "$work" anefo

  if [ -n "${ANEFO_INSTALL:-}" ]; then folder=$ANEFO_INSTALL
  elif [ -d /usr/local/bin ] && [ -w /usr/local/bin ]; then folder=/usr/local/bin
  else folder=$HOME/.local/bin; fi
  mkdir -p "$folder"
  # First next to the old one and then in its place, because that one can be running.
  cp "$work/anefo" "$folder/.anefo.new"
  chmod 755 "$folder/.anefo.new"
  mv -f "$folder/.anefo.new" "$folder/anefo"

  echo "Installed $("$folder/anefo" --version) in $folder"
  first=$(command -v anefo || true)
  case ":$PATH:" in
    *":$folder:"*)
      # Another copy that comes first in the PATH would hide this one.
      if [ -n "$first" ] && ! [ "$first" -ef "$folder/anefo" ]; then
        echo "warning: your terminal still uses the other anefo in $first" >&2
        echo "Delete that one, or install in its folder: ANEFO_INSTALL=\"$(dirname "$first")\"" >&2
        return
      fi ;;
  esac
  case ":$PATH:" in
    *":$folder:"*) echo "Start with 'anefo init' in the folder of your app." ;;
    *)
      echo "Your terminal does not look there yet. Add this line to your ~/.zshrc or ~/.bashrc:"
      echo "  export PATH=\"$folder:\$PATH\""
      ;;
  esac
}

main
