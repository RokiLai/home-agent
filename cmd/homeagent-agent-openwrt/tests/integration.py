"""Run against Linux builds of the C agent and, optionally, the Go agent."""
import argparse
import contextlib
import hashlib
import http.server
import io
import json
import os
from pathlib import Path
import shutil
import ssl
import subprocess
import tempfile
import tarfile
import threading
import time


parser = argparse.ArgumentParser()
parser.add_argument("agent", type=Path)
parser.add_argument("--upgrade", required=True, type=Path)
parser.add_argument("--go-agent", type=Path)
parser.add_argument("--https", action="store_true")
parser.add_argument("--openwrt-package", action="store_true")
args = parser.parse_args()
candidate = args.upgrade.read_bytes()
candidate_info = json.loads(subprocess.check_output([args.upgrade, "info"]))
package_arch = {"mips": "mips_24kc", "mipsle": "mipsel_24kc", "arm64": "aarch64_cortex-a53"}.get(candidate_info["arch"])


def archive(entries):
    output = io.BytesIO()
    with tarfile.open(fileobj=output, mode="w:gz") as tar:
        for name, contents in entries.items():
            member = tarfile.TarInfo("./" + name)
            member.size = len(contents)
            member.mode = 0o755
            tar.addfile(member, io.BytesIO(contents))
    return output.getvalue()


def packaged(arch):
    control = (f'Package: homeagent-agent-openwrt\nArchitecture: {arch}\n'
               f'Version: {candidate_info["agent_version"][1:]}-r1\n').encode()
    return archive({"control.tar.gz": archive({"control": control}),
                    "data.tar.gz": archive({"usr/sbin/homeagent-agent-openwrt": candidate})})


if args.openwrt_package:
    assert package_arch and f"DISTRIB_ARCH='{package_arch}'" in Path("/etc/openwrt_release").read_text()
upgrade_asset = packaged(package_arch) if args.openwrt_package else candidate
candidate_hash = hashlib.sha256(upgrade_asset).hexdigest()

key = "ssh-ed25519 YWJjZA=="
device = "test-router"
token = "test-only-device-token"


class State:
    def __init__(self):
        self.acks = []
        self.cursors = []
        self.facts = []
        self.prefixes = []
        self.fail_ack = set()
        self.claimed = False
        self.reject_candidate_facts = False
        self.upgrade_asset = upgrade_asset
        self.events = []


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def respond(self, code, body=None):
        encoded = json.dumps(body).encode() if body is not None else b""
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def body(self):
        length = int(self.headers.get("Content-Length", 0))
        return json.loads(self.rfile.read(length))

    def do_POST(self):
        body = self.body()
        if self.path == "/api/v1/devices/claim":
            assert self.headers["Authorization"] == "Bearer test-only-claim"
            assert body["device"]["public_key"].startswith(key)
            self.server.state.claimed = True
            self.respond(200, {"success": True, "device_id": device,
                               "device_token": token, "admin_public_key": key})
        elif self.path == f"/api/v1/devices/{device}/ack":
            assert self.headers["Authorization"] == f"Bearer {token}"
            self.server.state.acks.append(body)
            command = body.get("command_id")
            if body["status"] == "succeeded" and command in self.server.state.fail_ack:
                self.server.state.fail_ack.remove(command)
                self.respond(503)
            else:
                self.respond(200, {"success": True})
        else:
            self.respond(404)

    def do_PUT(self):
        assert self.headers["Authorization"] == f"Bearer {token}"
        body = self.body()
        if self.path == f"/api/v1/devices/{device}/facts":
            if (self.server.state.reject_candidate_facts and
                    body["agent_version"] == candidate_info["agent_version"]):
                self.respond(503)
                return
            self.server.state.facts.append(body)
        elif self.path == f"/api/v1/devices/{device}/network-state":
            pass
        elif self.path == f"/api/v1/devices/{device}/network-prefixes":
            self.server.state.prefixes.append(body)
            if body["revision"] < 30:
                self.respond(409, {"error": "revision_conflict", "current_revision": 29,
                                   "received_revision": body["revision"]})
                return
        else:
            self.respond(404)
            return
        self.respond(200, {"success": True})

    def do_GET(self):
        if self.path == f"/api/v1/devices/{device}/events":
            assert self.headers["Authorization"] == f"Bearer {token}"
            cursor = self.headers.get("Last-Event-ID")
            self.server.state.cursors.append(cursor)
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            events = self.server.state.events[:]
            for command_id, event, payload in events:
                if command_id != cursor:
                    message = f"id: {command_id}\r\nevent: {event}\r\ndata: {json.dumps(payload)}\r\n\r\n"
                    try:
                        for i in range(0, len(message), 9):
                            self.wfile.write(message[i:i + 9].encode())
                            self.wfile.flush()
                    except (BrokenPipeError, ConnectionResetError):
                        break
        elif self.path == "/candidate":
            self.send_response(200)
            payload = self.server.state.upgrade_asset
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)
        else:
            self.respond(404)


def wait_for(predicate, message):
    deadline = time.monotonic() + 18
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.05)
    raise AssertionError(message)


def final_acks(state, command, status):
    return [ack for ack in state.acks if ack.get("command_id") == command and ack["status"] == status]


def assert_runtime_facts(body):
    rt = body.get("runtime")
    assert isinstance(rt, dict), f"missing runtime facts: {body}"
    assert isinstance(rt.get("observed_at"), str) and rt["observed_at"].endswith("Z"), rt
    assert isinstance(rt.get("logical_cpu_count"), int) and rt["logical_cpu_count"] >= 1, rt
    assert isinstance(rt.get("uptime_seconds"), int) and rt["uptime_seconds"] >= 1, rt
    assert isinstance(rt.get("load_1"), (int, float)) and rt["load_1"] >= 0, rt
    assert isinstance(rt.get("memory_total_bytes"), int) and isinstance(rt.get("memory_available_bytes"), int), rt
    assert rt["memory_total_bytes"] >= rt["memory_available_bytes"] > 0, rt
    assert isinstance(rt.get("disk_total_bytes"), int) and isinstance(rt.get("disk_available_bytes"), int), rt
    assert rt["disk_total_bytes"] >= rt["disk_available_bytes"] >= 0, rt
    assert isinstance(rt.get("disk_mount"), str) and rt["disk_mount"], rt


def script(path, source):
    path.write_text("#!/bin/sh\n" + source)
    path.chmod(0o755)


@contextlib.contextmanager
def run_daemon(binary, config, keys, env):
    with subprocess.Popen([binary, "daemon", "--config", config, "--authorized-keys", keys],
                          env=env) as daemon:
        try:
            yield daemon
        finally:
            if daemon.poll() is None:
                daemon.terminate()
                try:
                    daemon.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    daemon.kill()
                    daemon.wait()


with tempfile.TemporaryDirectory() as folder:
    root = Path(folder)
    tools = root / "bin"
    tools.mkdir()
    script(tools / "dropbearkey", f"""case "$1" in
    -t) umask 077; touch "$4";;
    -y) echo '{key} test';;
    *) exit 1;;
esac
""")
    script(tools / "ubus", """[ "$*" = "-t 5 call network.interface.lan status" ] || exit 2
echo '{"ipv6-prefix-assignment":[{"address":"2001:db8:1234:56::abcd","mask":64,"valid":600},{"address":"fd00::1","mask":64}]}'
""")
    env = dict(os.environ, PATH=f"{tools}:{os.environ['PATH']}")
    config = root / "device.json"
    keys = root / "authorized_keys"
    keys.write_text("# personal key entry\n")
    binary = root / "homeagent-agent"
    shutil.copy2(args.agent, binary)
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    server.state = State()
    if args.https:
        cert = root / "server.pem"
        private_key = root / "server.key"
        subprocess.run(
            ["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
             "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
             "-keyout", private_key, "-out", cert],
            check=True, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        )
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(cert, private_key)
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server_thread = threading.Thread(target=server.serve_forever, daemon=True)
    server_thread.start()
    scheme = "https" if args.https else "http"
    url = f"{scheme}://127.0.0.1:{server.server_port}"
    try:
        claim = [binary, "claim", "--server", url, "--claim-token", "test-only-claim",
                 "--config", config, "--authorized-keys", keys]
        if args.https:
            reject = dict(env)
            reject.pop("SSL_CERT_FILE", None)
            assert subprocess.run(claim, env=reject).returncode != 0
            assert not server.state.claimed and not config.exists()
            env["SSL_CERT_FILE"] = str(cert)
        subprocess.run(claim, env=env, check=True)
        assert server.state.claimed and config.stat().st_mode & 0o777 == 0o600
        assert json.loads(config.read_text())["device_token"] == token
        assert "# personal key entry" in keys.read_text() and "homeagent-admin" in keys.read_text()

        state = server.state
        state.events = [("key-1", "key_sync", {"version": 7, "hash": "fixture",
                         "keys": [{"device_id": "other", "public_key": key}]})]
        state.fail_ack.add("key-1")
        with run_daemon(binary, config, keys, env):
            wait_for(lambda: len(final_acks(state, "key-1", "succeeded")) >= 2, "ACK retry")
            wait_for(lambda: "key-1" in state.cursors, "SSE cursor after reconnect")
        assert "# personal key entry\n" in keys.read_text()
        assert f"{key} other\n" in keys.read_text() and "homeagent-admin" not in keys.read_text()
        assert state.facts[-1]["control_protocols"] == [1]
        assert_runtime_facts(state.facts[-1])
        assert [item["revision"] for item in state.prefixes][:2] == [1, 30]
        assert state.prefixes[1]["prefixes"][0]["prefix"] == "2001:db8:1234:56::/64"
        assert len(state.prefixes[1]["prefixes"]) == 1

        invalid = {"target_version": candidate_info["agent_version"], "url": "/candidate", "sha256": "0" * 64}
        if args.openwrt_package:
            invalid["openwrt_package_arch"] = package_arch
        state.events = [("bad-update", "upgrade", invalid)]
        with run_daemon(binary, config, keys, env):
            wait_for(lambda: final_acks(state, "bad-update", "failed"), "bad checksum was not rejected")
        assert binary.read_bytes() == args.agent.read_bytes()

        good = dict(invalid, sha256=candidate_hash)
        if args.openwrt_package:
            assert state.facts[-1]["openwrt"] == {"package_arch": package_arch, "kind": "c"}
            raw = {"target_version": good["target_version"], "url": "/candidate",
                   "sha256": hashlib.sha256(candidate).hexdigest()}
            state.upgrade_asset = candidate
            state.events = [("raw-upgrade", "upgrade", raw)]
            with run_daemon(binary, config, keys, env):
                wait_for(lambda: final_acks(state, "raw-upgrade", "failed"), "raw upgrade bypassed the package channel")
            assert binary.read_bytes() == args.agent.read_bytes()

            state.upgrade_asset = packaged("wrong_arch")
            wrong_arch = dict(good, sha256=hashlib.sha256(state.upgrade_asset).hexdigest())
            state.events = [("wrong-arch", "upgrade", wrong_arch)]
            with run_daemon(binary, config, keys, env):
                wait_for(lambda: final_acks(state, "wrong-arch", "failed"), "wrong package ABI accepted")
            assert binary.read_bytes() == args.agent.read_bytes()

            state.upgrade_asset = upgrade_asset
            state.reject_candidate_facts = True
            state.events = [("probe-failure", "upgrade", good)]
            with run_daemon(binary, config, keys, env):
                wait_for(lambda: final_acks(state, "probe-failure", "failed"), "failed probe did not reject upgrade")
            assert binary.read_bytes() == args.agent.read_bytes()
            state.reject_candidate_facts = False

        state.events = [("upgrade-1", "upgrade", good)]
        state.fail_ack.add("upgrade-1")
        with run_daemon(binary, config, keys, env) as daemon:
            wait_for(lambda: final_acks(state, "upgrade-1", "succeeded"), "upgrade ACK")
            assert daemon.wait(timeout=5) == 0
        assert binary.read_bytes() == candidate
        assert (root / "homeagent-agent.old").read_bytes() == args.agent.read_bytes()

        state.events = []
        with run_daemon(binary, config, keys, env):
            wait_for(lambda: "upgrade-1" in state.cursors, "cursor after new process")
            assert len(final_acks(state, "upgrade-1", "succeeded")) >= 2
        assert state.prefixes[-1]["revision"] > 30
        assert state.facts[-1]["agent_version"] == candidate_info["agent_version"]
        assert_runtime_facts(state.facts[-1])

        if args.go_agent:
            shutil.copy2(args.go_agent, binary)
            state.events = [("go-to-c", "upgrade", good)]
            with run_daemon(binary, config, keys, env) as daemon:
                wait_for(lambda: final_acks(state, "go-to-c", "succeeded"), "Go-to-C upgrade ACK")
                assert daemon.wait(timeout=8) == 0
            assert binary.read_bytes() == candidate
            state.events = []
            previous = len(state.facts)
            with run_daemon(binary, config, keys, env):
                wait_for(lambda: len(state.facts) > previous, "migrated agent facts")
            assert state.facts[-1]["agent_version"] == candidate_info["agent_version"]
            assert_runtime_facts(state.facts[-1])
        print("claim, prefixes, key sync, command replay, upgrade and restart passed")
    finally:
        server.shutdown()
        server.server_close()
        server_thread.join()
