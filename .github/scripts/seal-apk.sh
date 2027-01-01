#!/usr/bin/env bash
# Seal an APK with a password, so that only people who know it can open what is
# handed out through a public page. AES-256, and the names inside are encrypted.
# Usage: LIVE_LAUNCHER_APK_PASSWORD=... seal-apk.sh <apk> <new .7z archive>
set -euo pipefail
apk=$1
archive=$2
password=${LIVE_LAUNCHER_APK_PASSWORD:?}
export LC_ALL=C.UTF-8 # Otherwise 7z misreads passwords that are not ASCII.

if [[ -e $archive ]]; then
  echo "::error::$archive already exists." >&2
  exit 1
fi
# 7z asks for the password on standard input, which keeps it out of the process
# list. "-p" makes it ask here, but means an empty password when testing.
printf '%s\n' "$password" | 7z a -t7z -mhe=on -p -bso0 -bsp0 -- "$archive" "$apk"
printf '%s\n' "$password" | 7z t -bso0 -bsp0 -- "$archive"
