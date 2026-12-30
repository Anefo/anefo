#!/bin/sh
# Tries install.sh against a release on this machine: test/install.sh dist
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
mkdir -p "$work/site/latest/download" "$work/site/download/v0.1.0" "$work/site/download/v0.0.9" "$work/home"
cp "$1"/* "$work/site/latest/download"
cp "$1"/* "$work/site/download/v0.1.0"
cp "$1"/* "$work/site/download/v0.0.9"
for file in "$work"/site/download/v0.0.9/*.tar.gz; do echo damaged >> "$file"; done
port=8765
python3 -m http.server $port --bind 127.0.0.1 --directory "$work/site" >/dev/null 2>&1 &
server=$!
trap 'kill $server; rm -rf "$work"' EXIT
for _ in 1 2 3 4 5 6 7 8 9 10; do curl -fs "http://127.0.0.1:$port/" >/dev/null && break; sleep 1; done

export ANEFO_RELEASES="http://127.0.0.1:$port" HOME="$work/home" no_proxy=127.0.0.1
expect() { # name, text that has to be there, output
  case $3 in *"$2"*) echo "ok   $1" ;; *) echo "FAIL $1: no '$2' in: $3"; exit 1 ;; esac
}

folder="$work/a folder"
expect "install" "Installed anefo v0.1.0 in $folder" "$(ANEFO_INSTALL="$folder" sh < "$here/install.sh")"
expect "it says that the PATH is missing" "export PATH=" "$(ANEFO_INSTALL="$folder" sh < "$here/install.sh")"
expect "the folder is in the PATH" "anefo init" "$(PATH="$folder:$PATH" ANEFO_INSTALL="$folder" sh < "$here/install.sh")"
mkdir -p "$work/old"
printf '#!/bin/sh\necho anefo v0.0.1\n' > "$work/old/anefo"
chmod 755 "$work/old/anefo"
expect "another copy comes first" "still uses the other anefo in $work/old/anefo" "$(PATH="$work/old:$folder:$PATH" ANEFO_INSTALL="$folder" sh < "$here/install.sh" 2>&1)"
expect "another copy comes later" "anefo init" "$(PATH="$folder:$work/old:$PATH" ANEFO_INSTALL="$folder" sh < "$here/install.sh" 2>&1)"
expect "another copy, and the folder is not in the PATH" "export PATH=" "$(PATH="$work/old:$PATH" ANEFO_INSTALL="$folder" sh < "$here/install.sh" 2>&1)"
ln -s "$folder" "$work/link"
expect "the same folder by another name" "anefo init" "$(PATH="$work/link:$folder:$PATH" ANEFO_INSTALL="$folder" sh < "$here/install.sh" 2>&1)"
expect "a version" "Installed anefo v0.1.0" "$(ANEFO_VERSION=v0.1.0 ANEFO_INSTALL="$folder" sh < "$here/install.sh")"
expect "it runs" "anefo build --project" "$("$folder/anefo" help 2>&1)"
expect "a version that does not exist" "could not download" "$(ANEFO_VERSION=v9.9.9 ANEFO_INSTALL="$folder" sh < "$here/install.sh" 2>&1 || true)"
expect "a damaged download" "the download is damaged" "$(ANEFO_VERSION=v0.0.9 ANEFO_INSTALL="$folder" sh < "$here/install.sh" 2>&1 || true)"
expect "the old one still works" "anefo v0.1.0" "$("$folder/anefo" --version)"
if ANEFO_VERSION=v0.0.9 ANEFO_INSTALL="$folder" sh < "$here/install.sh" >/dev/null 2>&1; then echo "FAIL a damaged download looks fine"; exit 1; fi
expect "half of the script does nothing" "nothing" "nothing$(head -c 1500 "$here/install.sh" | sh 2>/dev/null || true)"
