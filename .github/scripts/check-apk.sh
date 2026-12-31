#!/usr/bin/env bash
# Check a signed release APK: signature, package, version, the HOME role and the
# server it is built for. That address is private, so it is never printed.
# Usage: check-apk.sh <apk> <version> <host[:port]>
set -euo pipefail
apk=$1
version=$2
origin=$3
tools="$ANDROID_HOME/build-tools/36.0.0"

certificates=$("$tools/apksigner" verify --print-certs "$apk")
if grep -q 'CN=Android Debug' <<< "$certificates"; then
  echo "::error::The APK is signed with a debug key." >&2
  exit 1
fi

badging=$("$tools/aapt2" dump badging "$apk")
IFS=. read -r major minor patch <<< "$version"
code=$((major * 1000000 + minor * 1000 + patch))
expected="package: name='io.github.bitterorange.livelauncher' versionCode='$code' versionName='$version'"
if [[ $badging != "$expected"* ]]; then
  echo "::error::Expected $expected, got $(head -n 1 <<< "$badging")" >&2
  exit 1
fi
manifest=$("$tools/aapt2" dump xmltree --file AndroidManifest.xml "$apk")
if ! grep -q 'android.intent.category.HOME' <<< "$manifest"; then
  echo "::error::The APK does not declare HOME, so it cannot be the launcher." >&2
  exit 1
fi
# The value follows the name in the next line.
built=$(sed -n '/="io\.github\.bitterorange\.livelauncher\.ORIGIN"/{n;s/.*:value([^)]*)="\([^"]*\)".*/\1/p;}' <<< "$manifest")
if [[ -z $origin || $built != "$origin" ]]; then
  echo "::error::The APK is not built for the expected server." >&2
  exit 1
fi

echo "$expected"
grep 'certificate SHA-256 digest' <<< "$certificates"
