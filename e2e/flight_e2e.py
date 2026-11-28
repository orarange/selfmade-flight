r"""飛行ツールの通し確認。本物の Paper 1.21.1（圧縮あり）の前にこのツールを置いて、小さなクライアントでつなぐ。

確かめること
- オフのあいだは、サーバーの Player Abilities がそのまま届く（飛んでよいの印なし）
- 窓で f を入れると、すぐに「飛んでよい」（0x04）が届く
- 飛んでいるあいだに 10 ブロック降りて着地しても、落下のダメージを受けない
- オフにすると、「飛んでよい」が消える
- 圧縮ありでも、ログイン・設定・遊ぶまでふつうに進む（中継が壊さない）

使い方：python flight_e2e.py <Paper のフォルダ> <java.exe> <selfmade-flight.exe>
Paper のフォルダはテスト専用のもの（server-port=25567・online-mode=false・allow-flight=true・
network-compression-threshold=256・level-type=minecraft:flat）。plugins/ は空にする。
"""
import asyncio, glob, re, shutil, struct, subprocess, sys, threading, time, uuid, zlib
from pathlib import Path

SERVER_DIR = Path(sys.argv[1])
JAVA = sys.argv[2]
TOOL = sys.argv[3]
SERVER_PORT, PROXY_PORT = 25567, 25570
Y = 100


def varint(n):
    n &= 0xFFFFFFFF
    out = b""
    while True:
        b = n & 0x7F
        n >>= 7
        if n:
            out += bytes([b | 0x80])
        else:
            return out + bytes([b])


def parse_varint(buf, i=0):
    v = shift = 0
    while True:
        b = buf[i]
        i += 1
        v |= (b & 0x7F) << shift
        if not b & 0x80:
            return v, i
        shift += 7


async def read_varint(reader):
    v = shift = 0
    while True:
        b = (await reader.readexactly(1))[0]
        v |= (b & 0x7F) << shift
        if not b & 0x80:
            return v
        shift += 7


def hp(line):
    """data get の行から体力を読む（色の印を取る）"""
    if not line:
        return None
    m = re.search(r"entity data: ([0-9.]+)", re.sub(r"\x1b\[[0-9;]*m", "", line))
    return float(m.group(1)) if m else None


def mcstr(s):
    b = s.encode()
    return varint(len(b)) + b


class Client:
    """圧縮に対応した、小さなクライアント。Player Abilities と システムメッセージをためる"""

    def __init__(self, name):
        self.name = name
        self.threshold = -1
        self.abilities: list[int] = []
        self.ready = asyncio.Event()

    async def send(self, pid, payload=b""):
        body = varint(pid) + payload
        if self.threshold >= 0:
            body = varint(0) + body  # 小さいものだけ送るので、圧縮しない
        self.writer.write(varint(len(body)) + body)
        await self.writer.drain()

    async def connect(self, port):
        self.reader, self.writer = await asyncio.open_connection("127.0.0.1", port)
        await self.send(0x00, varint(767) + mcstr("127.0.0.1") + struct.pack(">H", port) + varint(2))
        await self.send(0x00, mcstr(self.name) + uuid.uuid3(uuid.NAMESPACE_OID, "OfflinePlayer:" + self.name).bytes)
        self.task = asyncio.create_task(self.loop())
        await asyncio.wait_for(self.ready.wait(), 60)

    async def loop(self):
        state = "login"
        while True:
            length = await read_varint(self.reader)
            data = await self.reader.readexactly(length)
            if self.threshold >= 0:
                dlen, i = parse_varint(data)
                data = zlib.decompress(data[i:]) if dlen else data[i:]
            pid, i = parse_varint(data)
            data = data[i:]
            if state == "login":
                if pid == 0x00:
                    raise RuntimeError("ログインで外されました")
                if pid == 0x03:
                    self.threshold, _ = parse_varint(data)
                elif pid == 0x02:
                    await self.send(0x03)
                    state = "config"
            elif state == "config":
                if pid == 0x03:
                    await self.send(0x03)
                    state = "play"
                    self.ready.set()
                elif pid == 0x04:
                    await self.send(0x04, data)
                elif pid == 0x0E:
                    await self.send(0x07, varint(0))
            else:
                if pid == 0x26:
                    await self.send(0x18, data)
                elif pid == 0x40:
                    tid, _ = parse_varint(data, 33)
                    await self.send(0x00, varint(tid))
                elif pid == 0x38:
                    self.abilities.append(data[0])

    async def pos(self, x, y, z, ground):
        await self.send(0x1A, struct.pack(">ddd?", x, y, z, ground))

    async def flying(self, on):
        await self.send(0x23, bytes([0x02 if on else 0]))


class Server:
    def __init__(self):
        jar = glob.glob(str(SERVER_DIR / "paper-*.jar"))[0]
        self.lines: list[str] = []
        self.p = subprocess.Popen([JAVA, "-Xmx2G", "-Dfile.encoding=UTF-8", "-jar", jar, "--nogui"], cwd=SERVER_DIR,
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        threading.Thread(target=self._read, daemon=True).start()

    def _read(self):
        for raw in self.p.stdout:
            self.lines.append(raw.decode("utf-8", "replace").rstrip())

    def cmd(self, text):
        self.p.stdin.write((text + "\n").encode())
        self.p.stdin.flush()

    async def wait(self, words, since=0, timeout=120):
        end = time.time() + timeout
        while time.time() < end:
            for line in self.lines[since:]:
                if all(w in line for w in words):
                    return line
            await asyncio.sleep(0.3)
        return None

    def stop(self):
        try:
            self.cmd("stop")
            self.p.wait(60)
        except Exception:
            self.p.kill()


async def main():
    for name in ("world", "world_nether", "world_the_end", "plugins"):
        shutil.rmtree(SERVER_DIR / name, ignore_errors=True)
    server = Server()
    tool = subprocess.Popen([TOOL, "-server", f"127.0.0.1:{SERVER_PORT}", "-listen", f"127.0.0.1:{PROXY_PORT}"],
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    tool_out: list[str] = []
    threading.Thread(target=lambda: [tool_out.append(l.decode("utf-8", "replace")) for l in tool.stdout], daemon=True).start()
    results = []

    def check(name, ok):
        results.append(bool(ok))
        print(("OK  " if ok else "NG  ") + name, flush=True)

    def tool_cmd(text):
        tool.stdin.write((text + "\n").encode())
        tool.stdin.flush()

    try:
        assert await server.wait(["Done (", "For help"], timeout=240), "サーバーが起動しません"
        mark = len(server.lines)
        server.cmd("forceload add -16 -16 15 15")
        server.cmd(f"fill -10 {Y - 1} -10 10 {Y - 1} 10 minecraft:stone")
        assert await server.wait(["Successfully filled"], since=mark, timeout=20)
        a = Client("Alice")
        await a.connect(PROXY_PORT)
        check("圧縮ありで、中継を通って遊ぶところまで入れる", a.threshold == 256)
        await asyncio.sleep(2)
        server.cmd("gamemode survival Alice")
        await asyncio.sleep(1)
        check("オフのあいだは「飛んでよい」がない", a.abilities and all(f & 0x04 == 0 for f in a.abilities))

        n = len(a.abilities)
        tool_cmd("f")
        await asyncio.sleep(1)
        check("f で、すぐに「飛んでよい」が届く", len(a.abilities) > n and a.abilities[-1] & 0x04)

        # 飛んで上がって、10 ブロック降りて着地する（ゲームは「地面にいない」と送る）
        mark = len(server.lines)
        server.cmd(f"tp Alice 0 {Y} 0")
        assert await server.wait(["Teleported Alice"], since=mark, timeout=10)
        await asyncio.sleep(1)
        await a.flying(True)
        y = float(Y)
        for _ in range(20):
            y += 0.5
            await a.pos(0, y, 0, False)
            await asyncio.sleep(0.05)
        for _ in range(20):
            y -= 0.5
            await a.pos(0, max(y, Y), 0, False)
            await asyncio.sleep(0.05)
        await a.flying(False)
        for _ in range(5):
            await a.pos(0, Y, 0, True)
            await asyncio.sleep(0.1)
        mark = len(server.lines)
        server.cmd("data get entity Alice Health")
        health = await server.wait(["Alice has the following entity data"], since=mark, timeout=5)
        check("飛んで降りても、落下のダメージを受けない", hp(health) == 20.0)

        # くらべるため：飛ばずに（ゲームが「飛んでいない」まま）10 ブロック落ちると、ダメージを受ける
        mark = len(server.lines)
        server.cmd(f"tp Alice 3 {Y + 10} 3")
        assert await server.wait(["Teleported Alice"], since=mark, timeout=10)
        await asyncio.sleep(1)
        y = float(Y + 10)
        while y > Y:
            y = max(Y, y - 0.5)
            await a.pos(3, y, 3, y <= Y)
            await asyncio.sleep(0.05)
        await asyncio.sleep(0.5)
        mark = len(server.lines)
        server.cmd("data get entity Alice Health")
        health = await server.wait(["Alice has the following entity data"], since=mark, timeout=5)
        check("（くらべる）飛ばずに落ちると、ダメージを受ける", hp(health) is not None and hp(health) < 20.0)

        n = len(a.abilities)
        tool_cmd("f")
        await asyncio.sleep(1)
        check("もう一度 f で、「飛んでよい」が消える", len(a.abilities) > n and a.abilities[-1] & 0x04 == 0)
        check("サーバーが外していない", not any("lost connection" in l and "Alice" in l for l in server.lines))
    finally:
        tool.kill()
        server.stop()
    print("ツールの窓:", "".join(tool_out)[-300:].replace("\n", " / "), flush=True)
    print(f"\n{sum(results)}/{len(results)} OK", flush=True)
    sys.exit(0 if all(results) else 1)


asyncio.run(main())
