#!/usr/bin/env python3
"""テスト用の偽の cloudflared。--metrics のポートで /ready を返し、SIGTERM で止まる。
FAKE_CF_MODE: ok（0.3 秒後に接続）/ fail（すぐ異常終了）/ never（接続しない）/ die（接続の 0.5 秒後に異常終了）
FAKE_CF_LOG: 起動・接続・停止の記録を置くディレクトリ（なければ記録しない）。起動は starts.jsonl、停止は stops.jsonl に 1 行ずつ足す"""
import json
import os
import signal
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, HTTPServer

log = os.environ.get("FAKE_CF_LOG", "")
mode = os.environ.get("FAKE_CF_MODE", "ok")


def mark(name):
    if log:
        open(os.path.join(log, name), "w").close()


token_file = sys.argv[sys.argv.index("--token-file") + 1] if "--token-file" in sys.argv else ""
if log:
    with open(os.path.join(log, "starts.jsonl"), "a") as f:
        f.write(json.dumps({
            "argv": sys.argv,
            "has_token": bool(os.environ.get("TUNNEL_TOKEN")),
            "token_file": token_file,
            "token_file_readable": bool(token_file) and os.access(token_file, os.R_OK),
        }) + "\n")
if mode == "fail":
    print("ERR failed to connect: fake reason", file=sys.stderr)
    sys.exit(1)
host, port = sys.argv[sys.argv.index("--metrics") + 1].rsplit(":", 1)
ready = threading.Event()


class H(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200 if self.path == "/ready" and ready.is_set() else 503)
        self.end_headers()

    def log_message(self, *a):
        pass


def stop(*_):
    mark("stopped")
    if log:
        with open(os.path.join(log, "stops.jsonl"), "a") as f:
            f.write("{}\n")
    os._exit(0)


signal.signal(signal.SIGTERM, stop)
threading.Thread(target=HTTPServer((host, int(port)), H).serve_forever, daemon=True).start()
if mode in ("ok", "die"):
    time.sleep(0.3)
    mark("ready")
    ready.set()
if mode == "die":
    time.sleep(0.5)
    print("ERR connection lost: fake reason", file=sys.stderr, flush=True)
    os._exit(1)
while True:
    time.sleep(1)
