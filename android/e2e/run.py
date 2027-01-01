"""Drives the app on a Google TV emulator against the real relay.

Usage: run.py <work directory> <home|recovery|quality|wireless|soak> [soak minutes]
"""
import base64
import http.client
import json
import os
import re
import signal
import socket
import ssl
import struct
import subprocess
import sys
import threading
import time
import traceback
import urllib.parse
import zlib
from xml.etree import ElementTree

HERE = os.path.dirname(os.path.abspath(__file__))
SDK = os.environ["ANDROID_HOME"]
ADB = f"{SDK}/platform-tools/adb"
APP = "io.github.bitterorange.livelauncher"
STOCK = "com.google.android.apps.tv.launcherx"
AVD = "e2e"

WORK, SUITE = os.path.abspath(sys.argv[1]), sys.argv[2]
SOAK_MINUTES = int(sys.argv[3]) if len(sys.argv) > 3 else 70
OUT = f"{WORK}/out"

emulator = relay = None
results, codes = [], []


def log(text):
    print(f"{time.strftime('%H:%M:%S')} {text}", flush=True)


def adb(*args, data=None, timeout=60, check=True):
    done = subprocess.run([ADB, *args], input=data, capture_output=True, timeout=timeout)
    if check and done.returncode:
        raise RuntimeError(f"adb {args[0]} failed: {(done.stdout + done.stderr).decode(errors='replace')[-400:]}")
    return done.stdout


def sh(command, **options):
    return adb("shell", command, **options).decode(errors="replace").strip()


def pid():
    return sh(f"pidof {APP}", check=False)


def focus():
    found = re.findall(r"mCurrentFocus=(.*)", sh("dumpsys window", check=False))
    return " ".join(found)


def screen():
    raw = adb("exec-out", "screencap")
    width, height = struct.unpack("<II", raw[:8])
    return width, height, raw[len(raw) - width * height * 4 :]


def crop(whole, *dp):
    """A part of a screen of 960 x 540 dp: rows of three bytes for each pixel."""
    width, _, pixels = whole
    left, top, right, bottom = (round(each * width / 960) for each in dp)
    return [b"".join(pixels[i : i + 3] for i in range((y * width + left) * 4, (y * width + right) * 4, 4)) for y in range(top, bottom)]


COLUMNS, ROWS = 8, 6


def samples():
    """Samples the screen outside its middle: a list of ((column, row), colour).

    The loader, the countdown and the ring of the long press all stay within the middle
    320 x 320 dp. The 16 cells that hold it are left out, so nothing there counts as video.
    """
    width, height, pixels = screen()
    found = []
    for i in range(0, width * height, 97):
        cell = i % width * COLUMNS // width, i // width * ROWS // height
        if not (2 <= cell[0] <= 5 and 1 <= cell[1] <= 4):
            found.append((cell, pixels[i * 4 : i * 4 + 3]))
    return found


def picture():
    """Two screens, two seconds apart: the share of samples in full colour in the duller
    one, and the number of cells, of 32, in which the picture changed."""
    before = samples()
    time.sleep(2)
    after = samples()
    vivid = min(sum(max(colour) >= 200 for _, colour in each) / len(each) for each in (before, after))
    total, changed = {}, {}
    for (cell, x), (_, y) in zip(before, after):
        total[cell] = total.get(cell, 0) + 1
        changed[cell] = changed.get(cell, 0) + (max(abs(a - b) for a, b in zip(x, y)) > 24)
    return round(vivid, 3), sum(changed[cell] >= 0.02 * total[cell] for cell in total)


def visible(name):
    # Reading the screen with uiautomator adds an "aid=..." behind the name.
    lines = re.findall(rf".*app:id/{name}[ }}].*", sh(f"dumpsys activity {APP}/.MainActivity"))
    return any(re.search(r"\{\S+ V", line) for line in lines)


def is_playing():
    # The test picture consists of full colours, and every veil over it takes them away:
    # under the lightest one no channel is above 109. A frozen picture has the colours
    # but does not move. What turns or counts down in the middle is not looked at.
    # Measured: playing at least 0.82 and 11 cells, a change of words at most 0.01 and 3.
    if APP not in focus():
        log("picture: another app is in front")
        return False
    vivid, moving = picture()
    prompt = visible("message")
    log(f"picture: {vivid} in full colour, {moving} cells move{', below a prompt' if prompt else ''}")
    return vivid >= 0.5 and moving >= 6 and not prompt


def shot(name, step=4):
    """Saves the screen, and prints a thumbnail for readers of the log alone."""
    with open(f"{OUT}/{name}.png", "wb") as file:
        file.write(adb("exec-out", "screencap", "-p"))
    width, height, pixels = screen()
    print_image(name, [
        b"".join(pixels[i : i + 3] for i in range(y * width * 4, (y + 1) * width * 4 - 3, step * 4))
        for y in range(0, height, step)])


def print_image(name, rows):
    """Puts a picture into the log: rows of three bytes for each pixel."""
    chunk = lambda kind, body: struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body))
    png = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", len(rows[0]) // 3, len(rows), 8, 2, 0, 0, 0))
    png += chunk(b"IDAT", zlib.compress(b"".join(b"\0" + row for row in rows), 9)) + chunk(b"IEND", b"")
    print(f"::group::Thumbnail\nimage {name} {base64.b64encode(png).decode()}\n::endgroup::", flush=True)


def wait_playing(limit, since=None):
    start = since or time.time()
    while time.time() - start < limit:
        if is_playing():
            return round(time.time() - start)
        time.sleep(1)
    raise AssertionError(f"no moving picture after {limit} s: focus={focus()!r}, picture={picture()}, prompt={visible('message')}, pid={pid()!r}")


def survive():
    """Lets the start count as healthy, so that the next kill does not lead to safe mode."""
    time.sleep(95)


# Environment


def start_relay():
    global relay
    relay = subprocess.Popen([f"{WORK}/relay", "-config", f"{WORK}/relay.json"], stdout=open(f"{OUT}/relay.log", "a"), stderr=subprocess.STDOUT)
    time.sleep(1)
    assert relay.poll() is None, "the relay did not start"


class SlowLink:
    """Sits between the app and the relay and limits the bytes per second."""

    rate = None

    def __init__(self):
        server = socket.create_server(("127.0.0.1", 8443))
        self.lock, self.free = threading.Lock(), 0.0
        self.start(self.accept, server)

    def start(self, action, *arguments):
        threading.Thread(target=action, args=arguments, daemon=True).start()

    def accept(self, server):
        while True:
            app = server.accept()[0]
            relayed = socket.create_connection(("127.0.0.1", 8444))
            self.start(self.copy, app, relayed, False)
            self.start(self.copy, relayed, app, True)

    def copy(self, source, target, limited):
        try:
            while data := source.recv(16384):
                if limited and self.rate:
                    with self.lock:
                        self.free = max(self.free, time.time()) + len(data) / self.rate
                        wait = self.free - time.time()
                    time.sleep(max(wait, 0))
                target.sendall(data)
        except OSError:
            pass
        for end in source, target:
            try:
                end.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass


link = None


def stop_relay():
    relay.terminate()
    relay.wait(20)


def devices(*args):
    """The command with which the owner invites, adds and revokes TVs."""
    done = subprocess.run([f"{WORK}/relay", "devices", "-config", f"{WORK}/relay.json", *args], capture_output=True, text=True, timeout=30)
    assert done.returncode == 0, f"devices {args[0]} failed: {done.stderr[-400:]}"
    return done.stdout


def bind_page(method, target, **form):
    """Uses the page of the relay as a phone does. Returns the status and the page."""
    trust = ssl.create_default_context(cafile=f"{WORK}/ca.pem")
    connection = http.client.HTTPSConnection("relay.test", 8443)
    # Connected here, because only the emulator knows this name.
    connection.sock = trust.wrap_socket(socket.create_connection(("127.0.0.1", 8443), 20), server_hostname="relay.test")
    connection.request(method, target, urllib.parse.urlencode(form), {"Content-Type": "application/x-www-form-urlencoded"})
    answer = connection.getresponse()
    page = answer.read().decode()
    connection.close()
    return answer.status, page


def boot():
    global emulator
    start = time.time()
    emulator = subprocess.Popen(
        [f"{SDK}/emulator/emulator", "-avd", AVD, "-no-window", "-no-audio", "-no-boot-anim", "-accel", "on",
         "-gpu", "swiftshader_indirect", "-no-snapshot", "-no-metrics", "-dns-server", "127.0.0.1"],
        stdout=open(f"{OUT}/emulator.log", "a"), stderr=subprocess.STDOUT, start_new_session=True)
    while time.time() - start < 400:
        assert emulator.poll() is None, "the emulator exited"
        try:
            if sh("getprop sys.boot_completed", timeout=10, check=False) == "1":
                # Followed all the time, since a power cut loses the device's own buffer.
                subprocess.Popen([ADB, "logcat", "-b", "all", "-v", "time"], stdout=open(f"{OUT}/logcat.txt", "a"))
                return round(time.time() - start)
        except subprocess.TimeoutExpired:
            pass
        time.sleep(2)
    raise RuntimeError("the emulator did not boot")


def cut_power():
    os.killpg(emulator.pid, signal.SIGKILL)
    emulator.wait()
    subprocess.run([ADB, "kill-server"], capture_output=True)
    time.sleep(3)


def setup():
    # The emulator trusts the adb key that exists when it starts.
    key = os.path.expanduser("~/.android/adbkey")
    if not os.path.exists(key):
        os.makedirs(os.path.dirname(key), exist_ok=True)
        subprocess.run([ADB, "keygen", key], check=True)
    subprocess.Popen([sys.executable, f"{HERE}/origin.py", f"{WORK}/media"])
    subprocess.Popen(["sudo", sys.executable, f"{HERE}/dns.py"])
    if SUITE == "quality":
        global link
        with open(f"{WORK}/relay.json") as file:
            config = json.load(file)
        config["listen_port"] = 8444
        with open(f"{WORK}/relay.json", "w") as file:
            json.dump(config, file)
        link = SlowLink()
    start_relay()
    log(f"booted in {boot()} s")
    time.sleep(60)  # First-boot work of the system.
    # Step 3 of the deployment guide: no standby after hours without a key press.
    log(f"attentive timeout was {sh('settings get secure attentive_timeout')}")
    sh("settings put secure attentive_timeout -1")
    adb("install", "-r", f"{WORK}/app.apk", timeout=300)
    sh(f"am start -W -n {APP}/.MainActivity")
    # Nobody presses a key from here until the picture moves.
    tv = wait_unbound(60)
    shot("setup-unbound")
    code = re.search(r"\b\w{4}-\w{4}-\w{4}\b", devices("invite", "mum"))[0]
    codes.append(code)
    for _ in range(10):  # The relay looks for its first devices file once per second.
        status, page = bind_page("GET", f"/bind?d={tv['device']}")
        if status == 200:
            break
        time.sleep(0.5)
    assert status == 200 and tv["device"] in page, f"no form: {status}"
    form = {"device": tv["device"], "code": code}
    wrong = f"{(int(tv['check_code']) + 1) % 1_000_000:06d}"
    status, _ = bind_page("POST", "/bind", check=wrong, **form)
    assert status == 403 and tv["device"] not in devices("list"), f"a wrong check code was not refused: {status}"
    status, _ = bind_page("POST", "/bind", check=tv["check_code"], **form)
    assert status == 200 and tv["device"] in devices("list"), f"not bound: {status}"
    seconds = wait_playing(90)
    assert provision()["state"] == "bound", provision()
    shot("setup-playing")
    return f"playing {seconds} s after a phone bound the TV"


def provision():
    """What the app tells adb: state, device and check_code."""
    row = sh(f"content query --uri content://{APP}.provision/status")
    found = dict(re.findall(r"(\w+)=([^,\s]*)", row))
    assert found.keys() == {"state", "device", "check_code"} and found["device"], row
    return found


def wait_unbound(limit):
    """Waits for the screen with the check code."""
    start = time.time()
    while (tv := provision())["state"] != "unbound" or not shows(tv["check_code"]):
        assert time.time() - start < limit, f"no check code on the screen: {tv['state']}, {list(texts())}"
        time.sleep(2)
    return tv


def shows(check_code):
    return any(f"{check_code[:3]} {check_code[3:]}" in text for text in texts())


# Checks. Each one starts and ends with playback on screen.


def disable_stock(cold):
    sh(f"pm enable {STOCK}")
    time.sleep(3)
    sh(f"am start -W -a android.intent.action.MAIN -c android.intent.category.HOME {STOCK}")
    time.sleep(15)
    assert STOCK in focus(), f"the stock launcher did not open: {focus()}"
    if cold:
        sh(f"am force-stop {APP}")
        time.sleep(2)
    before = pid()
    sh(f"pm disable-user --user 0 {STOCK}")
    seconds = wait_playing(90)  # Nobody presses HOME.
    if not cold:
        assert pid() == before, "the app was restarted"
    return seconds


def replace_stock_launcher():
    warm = [disable_stock(cold=False) for _ in range(5)]
    survive()
    cold = []
    for _ in range(4):
        cold.append(disable_stock(cold=True))
        survive()
    return f"playing after {warm} s (app running) and {cold} s (app stopped)"


def home_and_back_keys():
    before = pid()
    sh("input keyevent " + " ".join(["4"] * 20))
    sh("input keyevent 3 3 3")
    wait_playing(15)
    assert pid() == before, "the app was restarted"
    instances = len(set(re.findall(r"Hist +#\d+: (ActivityRecord\{\S+ \S+ " + re.escape(APP) + ")", sh("dumpsys activity activities"))))
    assert instances == 1, f"{instances} instances"
    return "20x BACK and 3x HOME without an interruption"


def other_keys():
    before = pid()
    # Digits, media keys, menu, channel and volume keys, colours, guide.
    sh("input keyevent 7 8 16 82 85 86 126 127 87 88 89 90 166 167 24 25 183 184 185 186 172 165 23 66")
    wait_playing(20)
    assert pid() == before, "the app was restarted"
    return "24 other keys have no effect"


def system_settings():
    sh("am start -W -a android.settings.SETTINGS")
    time.sleep(5)
    assert APP not in focus(), focus()
    shot("home-settings")
    sh("input keyevent 3")
    return f"playing {wait_playing(30)} s after HOME"


def maintenance_visible():
    return visible("maintenance")


def open_maintenance():
    """Enters the hidden sequence, which needs a key held down for seconds."""
    device = {"id": 1, "command": "register", "name": "E2E Remote", "vid": 0x18D1, "pid": 0x2C42, "bus": "bluetooth",
              "configuration": [{"type": 100, "data": [1]}, {"type": 101, "data": [103, 108, 105, 106, 28, 353, 158]}]}
    steps = [device, {"id": 1, "command": "delay", "duration": 4000}]
    for key, hold in [(103, 60), (103, 60), (108, 60), (108, 60), (105, 60), (106, 60), (105, 60), (106, 60), (28, 4000)]:
        for value, delay in (1, hold), (0, 150):
            steps.append({"id": 1, "command": "inject", "events": [1, key, value, 0, 0, 0]})
            steps.append({"id": 1, "command": "delay", "duration": delay})
    steps.append({"id": 1, "command": "delay", "duration": 3000})
    assert not maintenance_visible(), "the page was open before"
    sh("uinput -", data="\n".join(map(json.dumps, steps)).encode())
    time.sleep(2)
    assert maintenance_visible(), "the page did not open"


def maintenance_page():
    open_maintenance()
    shot("home-maintenance")
    choose("绑定电视")
    shot("home-binding")
    code = provision()["check_code"]
    wait_text(f"{code[:3]} {code[3:]}")
    sh("input keyevent 3")
    time.sleep(2)
    assert not maintenance_visible(), "HOME did not close the page"
    wait_playing(20)
    return "opened by the hidden sequence, shows the check code, closed by HOME"


def pick(option, *results):
    """Chooses on the page of the display, and waits for what has to be there then."""
    # Only keys postpone the closing of the page. Nothing lies to the left. The
    # first key after a tap is used up by leaving the touch mode.
    sh("input keyevent 21 21")
    choose(f"(✓ )?{option}")
    for text in results:
        wait_text(text)


def preview_of_phases():
    """Eight pictures of the moon, spread evenly over its period. Returns their lit pixels."""
    sh("input keyevent 21")
    step, start, frames = 6.4 / 8, time.time(), {}
    for i in range(8):
        # Three steps at a time, because a screenshot may take longer than one.
        time.sleep(max(0, start + 3 * step * i - time.time()))
        frames[3 * i % 8] = screen()
    parts = [crop(each, 600, 126, 712, 234) for _, each in sorted(frames.items())]
    print_image("home-display-phases", [b"".join(rows) for rows in zip(*parts)])
    return [sum(min(row[i : i + 3]) > 200 for row in part for i in range(0, len(row), 3)) for part in parts]


def display_page():
    default, elder = "服务器暂时没有信号", "节目信号暂时断了"
    open_maintenance()
    choose("显示")
    wait_text("✓ 加载动画：月行")
    pick("加载动画：盈亏", "✓ 加载动画：盈亏")
    shot("home-display-phase")
    lit = preview_of_phases()
    assert max(lit) > 2 * min(lit) > 0, f"the moon does not wax and wane: {lit} lit pixels"
    pick("加载动画：潮线", "✓ 加载动画：潮线")
    shot("home-display-tide")
    pick("加载动画：每次随机", "✓ 加载动画：每次随机")
    pick("文字：长者版", "✓ 文字：长者版", elder)
    shot("home-display-elder")
    pick("文字：默认版", "✓ 文字：默认版", default)
    pick("加载动画：月行", "✓ 加载动画：月行")
    sh("input keyevent 3")
    wait_playing(20)
    return f"every choice works at once, {lit} lit pixels in one period of the moon"


def interruption():
    """Without the relay, the loader stands on the dimmed picture."""
    before = pid()
    stop_relay()
    start = time.time()
    try:
        while not (visible("message") and visible("prompt_loader")):
            assert time.time() - start < 120, "no loader"
            time.sleep(0.5)
        seconds = round(time.time() - start)
        time.sleep(2)  # Until nothing fades any more.
        shot("home-interruption")
        is_moon = lambda colour: max(abs(a - b) for a, b in zip(colour, (0xD9, 0x77, 0x57))) < 12
        rows = crop(screen(), 432, 252, 528, 348)
        moon = sum(is_moon(row[i : i + 3]) for row in rows for i in range(0, len(row), 3))
        colours = [max(colour) - min(colour) for _, colour in samples()]
        dimmed = sum(15 < colour < 120 for colour in colours) / len(colours)
        log(f"loader after {seconds} s: {moon} pixels of the moon, {dimmed:.3f} of the samples in dimmed colour")
        assert moon > 20, "the moon of the loader is not on the screen"
        assert dimmed > 0.5, "the picture behind the loader is not a dimmed one"
        assert not is_playing(), "counts as playing below the loader"
    finally:
        start_relay()
    back = wait_playing(120)
    assert pid() == before, "the app was restarted"
    return f"loader {seconds} s after the relay stopped, playing {back} s after its return"


def leave_by_menu():
    """Offered only while the stock launcher is still the home screen."""
    sounding = lambda: re.findall(rf"AudioPlaybackConfiguration .*/{pid()}\b.*state:started", sh("dumpsys audio"))
    assert sounding(), "no sound before"
    open_maintenance()
    choose("退出直播桌面", scrolls=2)
    time.sleep(3)
    assert APP not in focus(), f"still in front: {focus()}"
    assert not pid() or not sounding(), "still playing"
    shot("home-left")
    sh(f"am start -W -n {APP}/.MainActivity")
    return f"left, playing {wait_playing(30)} s after starting it again"


def standby():
    before = pid()
    sh("input keyevent 223")
    time.sleep(75)
    assert "mWakefulness=Awake" not in sh("dumpsys power"), "the device did not sleep"
    sh("input keyevent 224")
    seconds = wait_playing(40)
    return f"playing {seconds} s after waking up" + ("" if pid() == before else " (new process)")


def power_cuts():
    times = []
    for _ in range(2):
        survive()
        cut_power()
        start = time.time()
        booted = boot()
        total = wait_playing(400, since=start)
        times.append(f"{total - booted} s after boot")
        assert STOCK in sh("pm list packages -d"), "the stock launcher is enabled again"
        shot(f"recovery-power-{len(times)}")
    return "playing " + ", ".join(times)


def crash():
    survive()
    before = pid()
    sh(f"am crash {APP}")
    seconds = wait_playing(60)
    assert pid() != before, "the app did not crash"
    return f"playing {seconds} s after the crash"


def crash_loop():
    survive()
    # The first crash ends a healthy run and does not count. The next three end
    # starts that are only seconds old, and only then safe mode begins.
    for crashes in range(1, 4):
        before = pid()
        sh(f"am crash {APP}")
        log(f"crash {crashes}: playing after {wait_playing(30)} s")
        assert pid() != before, "the app did not crash"
    sh(f"am crash {APP}")
    time.sleep(12)
    shot("recovery-safe-mode")
    assert APP in focus() and not is_playing(), "no safe mode after three early crashes"
    return f"safe mode, then playing by itself after {wait_playing(150)} s"


def server_restart():
    before = pid()
    stop_relay()
    time.sleep(100)
    shot("recovery-server-down")
    assert not is_playing(), "still playing without a server"
    start_relay()
    seconds = wait_playing(120)
    assert pid() == before, "the app was restarted"
    return f"playing {seconds} s after the server returned"


def network_outage():
    before = pid()
    rule = ["OUTPUT", "-o", "lo", "-p", "tcp", "--dport", "8443", "-j", "DROP"]
    subprocess.run(["sudo", "iptables", "-I", *rule], check=True)
    try:
        time.sleep(360)
        shot("recovery-outage")
        assert not is_playing(), "still playing without a network"
    finally:
        subprocess.run(["sudo", "iptables", "-D", *rule], check=True)
    seconds = wait_playing(150)
    assert pid() == before, "the app was restarted"
    return f"playing {seconds} s after a 6 min outage"


def revoke():
    before = pid()
    devices("revoke", "mum")
    start = time.time()
    tv = wait_unbound(75)
    seconds = round(time.time() - start)
    shot("recovery-revoked")
    devices("add", "mum", tv["device"])
    back = wait_playing(60)
    assert provision()["state"] == "bound", provision()
    assert pid() == before, "the app was restarted"
    return f"check code on the screen after {seconds} s, playing {back} s after the TV was added again"


def update():
    survive()
    adb("install", "-r", f"{WORK}/app.apk", timeout=300)
    return f"playing {wait_playing(60)} s after installing over the running app"


# Wireless debugging


def texts():
    """The texts on the screen, each with the middle of its place."""
    found = {}
    sh("uiautomator dump /data/local/tmp/ui.xml", check=False)
    source = sh("cat /data/local/tmp/ui.xml; rm -f /data/local/tmp/ui.xml", check=False)
    try:
        nodes = ElementTree.fromstring(source.encode()).iter("node")
    except ElementTree.ParseError as error:
        log(f"the screen could not be read ({error}): {source[:200]!r}")
        return found
    for node in nodes:
        text = node.get("text")
        left, top, right, bottom = map(int, re.findall(r"-?\d+", node.get("bounds")))
        if text and bottom > top:
            found.setdefault(text, ((left + right) // 2, (top + bottom) // 2))
    return found


def wait_text(wanted, limit=10):
    """Waits for a text that contains this one."""
    start = time.time()
    while wanted not in "\0".join(shown := texts()):
        assert time.time() - start < limit, f"no {wanted!r} on the screen: {list(shown)}"
        time.sleep(1)


def focused():
    """The texts of the entry that has the focus of the remote control."""
    sh("uiautomator dump /data/local/tmp/ui.xml", check=False)
    source = sh("cat /data/local/tmp/ui.xml; rm -f /data/local/tmp/ui.xml", check=False)
    try:
        nodes = ElementTree.fromstring(source.encode()).iter("node")
    except ElementTree.ParseError:
        return []
    return [inner.get("text") for node in nodes if node.get("focused") == "true" for inner in node.iter("node") if inner.get("text")]


def press(text, limit=60):
    """Goes down to this entry and presses OK, as with the remote control. Some lists of
    the system now and then ignore a tap."""
    start = time.time()
    while text not in (found := focused()):
        assert time.time() - start < limit, f"no focus on {text!r}: {found}"
        sh("input keyevent 20")
        time.sleep(1)
    sh("input keyevent 23")


def choose(pattern, scrolls=0, limit=40):
    """Taps the entry with this text, after moving down the list if necessary."""
    start = time.time()
    while time.time() - start < limit:
        shown = texts()
        for text, (x, y) in shown.items():
            if re.fullmatch(pattern, text):
                sh(f"input tap {x} {y}")
                time.sleep(3)
                return text
        if scrolls:
            sh("input keyevent 20 20 20 20")
            scrolls -= 1
        time.sleep(1)
    raise AssertionError(f"no {pattern!r} on the screen: {list(shown)}")


class Phone:
    """Uses the page as the phone does, but from a shell on the device."""

    def __init__(self, url):
        self.host, self.port, self.path = re.fullmatch(r"http://([\d.]+):(\d+)(/\w+/)", url).groups()

    def ask(self, name="status", body=None):
        head = f"GET {self.path}{name} HTTP/1.1\r\n\r\n"
        if body is not None:
            head = f"POST {self.path}{name} HTTP/1.1\r\nContent-Length: {len(body)}\r\n\r\n{body}"
        # Through standard input, so that no code gets into a process list.
        answer = sh(f"nc -w 5 {self.host} {self.port}", data=head.encode(), check=False)
        return answer.partition("\r\n\r\n")[2] or answer.partition("\n\n")[2]

    def act(self, name, body="", limit=60):
        """Starts an action and waits for its end."""
        state = json.loads(self.ask(name, body))
        start = time.time()
        while state["busy"]:
            assert time.time() - start < limit, f"{name} did not end: {state}"
            time.sleep(1)
            state = json.loads(self.ask())
        log(f"{name}: {state['step']} {state['text']!r}")
        return state


def to_front():
    """Also closes the page. The HOME key leads elsewhere while the stock launcher is enabled."""
    sh(f"am start -W -n {APP}/.MainActivity")


def connect_wifi():
    # Without a way out the system leaves a Wi-Fi, unless it does not look.
    sh("settings put global captive_portal_mode 0")
    sh("settings put global development_settings_enabled 1")
    sh("svc wifi disable")
    time.sleep(3)
    sh("svc wifi enable")
    connected = lambda: "inet " in sh("ip -4 addr show wlan0", check=False)
    start = time.time()
    while not connected() and time.time() - start < 60:
        time.sleep(2)
    if not connected():
        sh("am start -W -a android.settings.WIFI_SETTINGS")
        choose("AndroidWifi", scrolls=2)
        time.sleep(5)
        if "Connect" in texts():
            choose("Connect")
        start = time.time()
        while not connected():
            assert time.time() - start < 60, "no Wi-Fi"
            time.sleep(2)
    to_front()
    return f"connected, playing {wait_playing(60)} s later"


def open_home_setup():
    open_maintenance()
    choose("设为默认桌面")
    url = next(text for text in texts() if text.startswith("http://"))
    return Phone(url)


def open_pairing():
    """From the button of the app to the pairing code of the system."""
    choose("打开开发者选项")
    time.sleep(3)
    choose("Wireless debugging", scrolls=8, limit=90)
    if "Pair device with pairing code" not in texts():
        choose("Enabled")
        if "Allow" in texts():
            choose("Always allow on this network")
            choose("Allow")
    press("Pair device with pairing code")
    time.sleep(4)
    if code := next((text for text in texts() if re.fullmatch(r"\d{6}", text)), None):
        return code
    report("logcat.txt", r"(?i)^(?!.*NodeInfoDumper).*(adbdebugging|adbd|pairing|tv\.settings|inputdispatcher)", 80)
    raise AssertionError(f"no pairing code: {list(texts())}")


def wait_for_window(phone):
    start = time.time()
    while "正在显示配对码" not in json.loads(phone.ask())["text"]:
        assert time.time() - start < 40, "the app did not find the pairing window"
        time.sleep(1)


def quick_visits():
    """Leaves at once, while the service of the page is still starting."""
    before = pid()
    for _ in range(3):
        open_maintenance()
        x, y = texts()["设为默认桌面"]
        sh(f"input tap {x} {y}; am start -n {APP}/.MainActivity")
        time.sleep(12)
    assert pid() == before, "the app was restarted"
    assert not maintenance_visible(), "still open"
    wait_playing(20)
    return "3x"


def disable_by_phone():
    before = pid()
    phone = open_home_setup()
    shot("wireless-page", step=2)
    page = phone.ask("")
    assert "pm disable-user --user 0 " + STOCK in page and "{{" not in page, "no commands on the page"
    assert STOCK not in sh("pm list packages -d")
    code = open_pairing()
    shot("wireless-code")
    wait_for_window(phone)
    wrong = f"{(int(code) + 1) % 1_000_000:06d}"
    assert phone.act("pair", f"code={wrong}")["step"] == "pair", "a wrong code was accepted"
    # Nothing works before the pairing.
    phone.act("disable")
    assert STOCK not in sh("pm list packages -d"), "disabled without a pairing"
    state = phone.act("pair", f"code={code}")
    assert state["step"] == "choose", state
    assert STOCK not in sh("pm list packages -d"), "disabled without a confirmation"
    state = phone.act("disable")
    if state["risk"]:
        state = phone.act("disable", "risk=1")
    assert state["step"] == "done", state
    assert STOCK in sh("pm list packages -d"), "the stock launcher is still enabled"
    sh("input keyevent 3")
    wait_playing(30)
    assert pid() == before, "the app was restarted"
    # A finished visit offers nothing more, so opening the page again starts a new one.
    again = open_home_setup()
    assert json.loads(again.ask())["step"] == "pair", again.ask()
    sh("input keyevent 3")
    wait_playing(30)
    # The first page is gone at once, the second when the menu was closed.
    time.sleep(75)
    assert not phone.ask() and not again.ask(), "a page still answers"
    assert "HomeSetupService" not in sh(f"dumpsys activity services {APP}"), "the service is still running"
    return "wrong code refused, stock launcher disabled, HOME plays"


def restore_by_phone():
    phone = open_home_setup()
    code = open_pairing()
    wait_for_window(phone)
    # Does the code stay valid while another screen is in front?
    sh("am start -W -a android.settings.SETTINGS")
    time.sleep(5)
    state = phone.act("pair", f"code={code}")
    kept = state["step"] == "choose"
    if not kept:
        sh("input keyevent 4")
        time.sleep(3)
        if "Pair device with pairing code" in texts():
            choose("Pair device with pairing code")
            time.sleep(4)
        code = next(text for text in texts() if re.fullmatch(r"\d{6}", text))
        wait_for_window(phone)
        state = phone.act("pair", f"code={code}")
    assert state["step"] == "choose", state
    state = phone.act("restore")
    assert state["step"] == "done", state
    assert STOCK not in sh("pm list packages -d"), "the stock launcher is still disabled"
    sh(f"am start -W -n {APP}/.MainActivity")
    wait_playing(30)
    return f"restored; the code {'stayed valid' if kept else 'became invalid'} behind another screen"


def corners():
    """The colours of two opposite corners, which name the resolution."""
    width, height, pixels = screen()
    found = []
    for x, y in (width // 10, height // 10), (width * 9 // 10, height * 9 // 10):
        at = (y * width + x) * 4
        found.append(tuple(pixels[at : at + 3]))
    return found


def quality_changes():
    before, seen, torn = pid(), [], []
    # Magenta or lime, also through every veil that is not solid.
    kind = lambda colour: "high" if colour[0] - colour[1] > 6 else "low" if colour[1] - colour[0] > 6 else None
    for rate in (None, 250_000, None, 250_000, None):
        link.rate, wanted = rate, "low" if rate else "high"
        start, since = time.time(), None
        while since is None or time.time() - since < 6:
            assert time.time() - start < 180, f"still {corners()} with a limit of {rate} bytes/s, seen {seen}"
            first, last = corners()
            if None not in (kind(first), kind(last)) and kind(first) != kind(last):
                torn.append((first, last))
                if len(torn) in (1, 4):
                    shot(f"quality-torn-{len(torn)}")
            if since is None and kind(first) == wanted:
                since = time.time()
                seen.append(round(since - start))
        assert is_playing(), "the picture stands still"
        shot(f"quality-{len(seen)}-{wanted}")
    assert pid() == before, "the app was restarted"
    assert not torn, f"{len(torn)} screens mixed two resolutions: {torn[:3]}"
    return f"4 changes, on screen after {seen[1:]} s"


def soak():
    before, end = pid(), time.time() + SOAK_MINUTES * 60
    samples, misses, memory = 0, [], []
    while time.time() < end:
        samples += 1
        if not is_playing():
            misses.append(time.strftime("%H:%M:%S"))
            shot(f"soak-miss-{len(misses)}")
        if samples % 20 == 1:
            found = re.search(r"TOTAL PSS:\s+(\d+)", sh(f"dumpsys meminfo {APP}"))
            memory.append(int(found[1]) // 1024 if found else 0)
        time.sleep(15)
    assert pid() == before, "the app was restarted"
    assert not misses, f"{len(misses)} of {samples} samples without a moving picture: {misses[:10]}"
    return f"{SOAK_MINUTES} min, {samples} samples, memory {memory} MiB"


def logcat():
    with open(f"{OUT}/logcat.txt", errors="replace") as file:
        return file.read()


def no_secret_in_log():
    text = logcat()
    for code in codes:
        assert code not in text and code.replace("-", "") not in text, "an invitation code is in logcat"
    assert "Bearer " not in text and "TVB-Device" not in text, "an authorization header is in logcat"
    # Tokens, keys and nonces look like this. Only the lines of the app count.
    pids = set(re.findall(rf"am_proc_start.*?\[\d+,(\d+),\d+,{re.escape(APP)},", text))
    assert pids, "logcat does not know the app"
    lines = re.findall(rf"^[^(\n]*\( *(?:{'|'.join(pids)})\): (.*)", text, re.M)
    for word in re.findall(r"[\w-]{43,}", "\n".join(lines), re.A):
        assert not (re.search("[a-z]", word) and re.search("[A-Z]", word) and re.search("[0-9]", word)), f"a token or key is in logcat: {word}"
    return f"{text.count(chr(10))} lines checked, {len(lines)} of them by the app"


def no_anr():
    lines = re.findall(rf".*ANR in {re.escape(APP)}.*", logcat())
    assert not lines, "\n".join(lines[:5])
    return "none"


def no_home_loop():
    """A home screen that ends as soon as it starts is started again at once, without an end."""
    lines = logcat().splitlines()
    starts = []
    for number, line in enumerate(lines):
        found = re.match(rf"\S+ (\d+):(\d+):(\d+\.\d+) .*START u0 .*category\.HOME.*{re.escape(APP)}/", line)
        if found:
            hours, minutes, seconds = found.groups()
            starts.append((int(hours) * 3600 + int(minutes) * 60 + float(seconds), number))
    most, first = 0, 0
    for i, (begin, number) in enumerate(starts):
        count = sum(1 for moment, _ in starts[i:] if 0 <= moment - begin <= 5)
        if count > most:
            most, first = count, number
    if most > 10:
        system = [line[:260] for line in lines[max(0, first - 400):first + 400]
                  if re.search(r"/(ActivityManager|ActivityTaskManager|AndroidRuntime|am_|wm_)", line)]
        print("::group::around the first starts", *system[:160], "::endgroup::", sep="\n", flush=True)
    assert most <= 10, f"the home screen was started {most} times in 5 s"
    return f"at most {most} starts of the home screen in 5 s, {len(starts)} in all"


SUITES = {
    "home": [leave_by_menu, replace_stock_launcher, home_and_back_keys, other_keys, system_settings, maintenance_page,
             display_page, interruption, standby],
    "recovery": [lambda: f"playing after {disable_stock(cold=False)} s", power_cuts, crash, crash_loop,
                 server_restart, network_outage, revoke, update],
    "quality": [quality_changes],
    "wireless": [connect_wifi, quick_visits, disable_by_phone, restore_by_phone],
    "soak": [lambda: f"playing after {disable_stock(cold=False)} s", soak],
}


def report(name, pattern, count):
    """Prints the last matching lines of a log file."""
    try:
        with open(f"{OUT}/{name}", errors="replace") as file:
            lines = [line.rstrip()[:240] for line in file if re.search(pattern, line)]
    except FileNotFoundError:
        lines = ["(no such file)"]
    print(f"::group::{name}", *lines[-count:], "::endgroup::", sep="\n", flush=True)


def check(name, action):
    log(f"--- {name}")
    try:
        detail, passed = action(), True
    except Exception as error:
        traceback.print_exc()
        detail, passed = f"{type(error).__name__}: {error}", False
        slug = name.replace(" ", "-")
        report("emulator.log", r".", 25)
        report("logcat.txt", rf"ANR in|FATAL|Force stopping {APP}|am_(kill|crash|anr|proc_died)|livelauncher.*(START|died|Start proc)", 40)
        try:
            shot(f"failed-{slug}")
        except Exception as problem:
            log(f"no screenshot: {problem}")
        for file, command in {
            "activity.txt": ("shell", f"dumpsys activity activities; dumpsys window; dumpsys activity {APP}/.MainActivity"),
        }.items():
            try:
                with open(f"{OUT}/failed-{slug}.{file}", "wb") as target:
                    target.write(adb(*command, timeout=90, check=False))
            except Exception as problem:
                log(f"could not save {file}: {problem}")
    results.append((name, passed, detail))
    log(f"{'PASS' if passed else 'FAIL'} {name}: {detail}")
    return passed


def main():
    os.makedirs(OUT, exist_ok=True)
    if check("setup", setup):
        for action in SUITES[SUITE]:
            name = action.__name__.replace("_", " ")
            check("disable stock launcher" if "lambda" in name else name, action)
        check("no secret in log", no_secret_in_log)
        check("no anr", no_anr)
        check("no home loop", no_home_loop)
    summary = [f"### Emulator test: {SUITE}", "", "| Check | Result | Detail |", "| --- | --- | --- |"]
    summary += [f"| {n} | {'pass' if ok else '**FAIL**'} | {' '.join(d.split())[:300].replace('|', '/')} |" for n, ok, d in results]
    with open(os.environ.get("GITHUB_STEP_SUMMARY", f"{OUT}/summary.md"), "a") as file:
        file.write("\n".join(summary) + "\n")
    if emulator and emulator.poll() is None:
        cut_power()
    sys.exit(not all(ok for _, ok, _ in results))


main()
