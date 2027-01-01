#!/usr/bin/env bash
# Builds everything the emulator test needs in a work directory: test media, a
# throwaway CA, the relay with one Basic account, and the release build of the app.
# The app trusts system certificates only, so this build adds the test CA. It is
# made from a copy of the sources and must never be published.
# Usage: prepare.sh <work directory> [suite]
set -euo pipefail

work=$(mkdir -p "$1" && cd "$1" && pwd)
repo=$(cd "$(dirname "$0")/../.." && pwd)
cd "$work"

mkdir -p media
quality=720p
pids=()
# run.py recognises playback by a source of full colours that moves in most of the
# picture. Another source than testsrc2 needs new limits there.
video() { # <name> <size> <bit rate> [filter]
  ffmpeg -v error -y -f lavfi -i "testsrc2=size=$2:rate=25${4:+,$4}" -t 600 \
    -c:v libx264 -preset ultrafast -profile:v main -g 200 -keyint_min 200 -sc_threshold 0 \
    -b:v "$3" -minrate "$3" -maxrate "$3" -bufsize "$3" -x264-params nal-hrd=cbr \
    -f segment -segment_time 8 -segment_format mpegts "media/$1%03d.ts" &
  pids+=($!)
}
if [[ ${2:-} == quality ]]; then
  quality=auto
  # Two opposite corners show which resolution they come from.
  corners() { echo "drawbox=0:0:iw/5:ih/5:$1:fill,drawbox=iw*4/5:ih*4/5:iw/5:ih/5:$1:fill"; }
  video v 1280x720 1000k "$(corners lime)"
  video h 1920x1080 4000k "$(corners magenta)"
else
  video v 640x360 300k
fi
for track in 1:440 2:880; do
  ffmpeg -v error -y -f lavfi -i "sine=frequency=${track#*:}:sample_rate=48000" -t 600 \
    -c:a aac -b:a 64k -f segment -segment_time 8 -segment_format mpegts "media/a${track%:*}_%03d.ts" &
  pids+=($!)
done
for pid in "${pids[@]}"; do wait "$pid"; done

openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=E2E Test CA" -addext keyUsage=critical,keyCertSign \
  -keyout ca.key -out ca.pem 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=relay.test" -keyout leaf.key -out leaf.csr 2>/dev/null
printf 'subjectAltName=DNS:relay.test\nextendedKeyUsage=serverAuth\n' > leaf.ext
openssl x509 -req -in leaf.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 2 -extfile leaf.ext -out leaf.pem 2>/dev/null
cat leaf.pem ca.pem > chain.pem

(cd "$repo" && CGO_ENABLED=0 go build -trimpath -o "$work/relay" .)
cat > relay.json <<J
{"listen_host": "127.0.0.1", "listen_port": 8443, "proxy": "http://127.0.0.1:19090",
 "source": "http://upstream.test/master.m3u8", "quality": "$quality", "live_delay": "30s",
 "tls": {"enabled": true, "server_name": "relay.test", "cert_file": "chain.pem", "key_file": "leaf.key"},
 "auth": {"enabled": true, "users_file": "users-e2e.json"}}
J
# The first start needs an account, since no TV is bound yet. Nobody uses it. The
# relay reads passwords from a terminal only.
python3 - <<'P'
import os, pty, sys, time
password = os.urandom(16).hex().encode() + b"\n"
pid, fd = pty.fork()
if pid == 0:
    os.execv("./relay", ["./relay", "users", "-config", "relay.json", "add", "viewer"])
for _ in range(2):
    time.sleep(1)
    os.write(fd, password)
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
P

rm -rf app
mkdir app
(cd "$repo/android" && git ls-files -z | tar --null -T - -c) | tar -x -C app
main=app/app/src/main/res
mkdir -p "$main/raw"
cp ca.pem "$main/raw/e2e_ca.pem"
sed -i 's#<certificates src="system" />#&<certificates src="@raw/e2e_ca" />#' "$main/xml/network_security_config.xml"
grep -q e2e_ca "$main/xml/network_security_config.xml"
export LIVE_LAUNCHER_KEYSTORE=$work/throwaway.jks LIVE_LAUNCHER_KEYSTORE_PASSWORD=throwaway LIVE_LAUNCHER_KEY_ALIAS=throwaway
export LIVE_LAUNCHER_ORIGIN=relay.test:8443
rm -f throwaway.jks
keytool -genkeypair -keystore throwaway.jks -storepass throwaway -alias throwaway \
  -keyalg RSA -keysize 2048 -validity 2 -dname CN=throwaway
(cd app && ./gradlew --no-daemon -q :app:assembleRelease -PliveLauncher.version=1.2.3)
cp app/app/build/outputs/apk/release/app-release.apk app.apk
