"""Synthetic live HLS origin. It also acts as the relay's HTTP proxy.

Usage: origin.py <directory with vNNN.ts, a1_NNN.ts and a2_NNN.ts>
Offers a second resolution if the directory also has hNNN.ts.
"""
import datetime
import functools
import http.server
import os
import subprocess
import sys
import time
from urllib.parse import urlparse

KEY = bytes(range(16))
IV = "0" * 32
SEGMENTS = 75  # The ten minutes of media repeat, with a discontinuity.
SECONDS = 8
EPOCH = 1700000000
WINDOW = 12
MEDIA = {"v": "v%03d.ts", "h": "h%03d.ts", "a1": "a1_%03d.ts", "a2": "a2_%03d.ts"}
MASTER = """#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="A-440",LANGUAGE="yue",DEFAULT=YES,AUTOSELECT=YES,URI="a1.m3u8"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="a",NAME="B-880",LANGUAGE="cmn",DEFAULT=NO,AUTOSELECT=YES,URI="a2.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=400000,RESOLUTION=1280x720,CODECS="avc1.4d401e,mp4a.40.2",AUDIO="a"
v.m3u8
"""
HIGH = """#EXT-X-STREAM-INF:BANDWIDTH=4500000,RESOLUTION=1920x1080,CODECS="avc1.4d4028,mp4a.40.2",AUDIO="a"
h.m3u8
"""


def playlist(kind):
    # Like the real CDN, the audio window ends one segment before the video.
    last = int((time.time() - EPOCH) // SECONDS) - (kind not in "vh")
    first = last - WINDOW + 1
    lines = [
        "#EXTM3U",
        "#EXT-X-VERSION:3",
        f"#EXT-X-TARGETDURATION:{SECONDS}",
        f"#EXT-X-MEDIA-SEQUENCE:{first}",
        f"#EXT-X-DISCONTINUITY-SEQUENCE:{(first - 1) // SEGMENTS}",
        f'#EXT-X-KEY:METHOD=AES-128,URI="key",IV=0x{IV}',
    ]
    for i in range(first, last + 1):
        if i % SEGMENTS == 0:
            lines.append("#EXT-X-DISCONTINUITY")
        at = datetime.datetime.fromtimestamp(EPOCH + i * SECONDS, datetime.timezone.utc)
        lines.append(f"#EXT-X-PROGRAM-DATE-TIME:{at:%Y-%m-%dT%H:%M:%S}.000Z")
        lines += [f"#EXTINF:{SECONDS}.000,", MEDIA[kind] % (i % SEGMENTS)]
    return "\n".join(lines) + "\n"


@functools.lru_cache(maxsize=None)
def segment(name):
    command = ["openssl", "enc", "-aes-128-cbc", "-K", KEY.hex(), "-iv", IV, "-in", name]
    return subprocess.run(command, capture_output=True, check=True).stdout


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def do_GET(self):
        name = os.path.basename(urlparse(self.path).path)
        kind, extension = os.path.splitext(name)
        mime = "application/vnd.apple.mpegurl"
        if name == "master.m3u8":
            body = (MASTER + (HIGH if os.path.exists("h000.ts") else "")).encode()
        elif extension == ".m3u8" and kind in MEDIA:
            body = playlist(kind).encode()
        elif name == "key":
            body, mime = KEY, "application/octet-stream"
        elif extension == ".ts" and os.path.isfile(name):
            body, mime = segment(name), "video/mp2t"
        else:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Type", mime)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


os.chdir(sys.argv[1])
http.server.ThreadingHTTPServer(("127.0.0.1", 19090), Handler).serve_forever()
