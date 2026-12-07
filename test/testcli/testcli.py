#!/usr/bin/env python3
"""askpw の確認用 CLI。シナリオごとに違う形で入力を求める。

成功なら "RESULT OK" を出して 0、失敗なら "RESULT NG" を出して 1 で終わる。
"""
import argparse
import getpass
import select
import signal
import sys
import termios
import time


def read_noecho(prompt, stream=sys.stdout, flush=True):
    """stdin からエコーオフで 1 行読む（bash の read -s 相当。getpass と違い /dev/tty を開かない）。"""
    stream.write(prompt)
    if flush:
        stream.flush()
    fd = sys.stdin.fileno()
    old = termios.tcgetattr(fd)
    new = termios.tcgetattr(fd)
    new[3] &= ~termios.ECHO
    termios.tcsetattr(fd, termios.TCSAFLUSH, new)
    try:
        return sys.stdin.readline().rstrip("\n")
    finally:
        termios.tcsetattr(fd, termios.TCSAFLUSH, old)
        stream.write("\n")
        stream.flush()


def result(ok):
    print("RESULT OK" if ok else "RESULT NG", flush=True)
    return 0 if ok else 1


def login():
    """ユーザ名（エコーオン）→ パスワード → OTP（エコーオン）の 3 段階。"""
    u = input("Username: ")
    p = getpass.getpass("Password: ")
    o = input("OTP code: ")
    return result((u, p, o) == ("alice", "pw", "123456"))


def retry():
    """間違えると聞き直す PIN。"""
    for _ in range(3):
        if getpass.getpass("PIN: ") == "1234":
            return result(True)
        print("Invalid PIN, try again.", flush=True)
    return result(False)


def slow():
    """プロンプトの間に時間のかかる処理と出力が挟まる。"""
    a = getpass.getpass("Password: ")
    for i in range(1, 4):
        print(f"processing {i}/3 secret-in-output", flush=True)
        time.sleep(1)
    b = getpass.getpass("Passphrase for second key: ")
    return result((a, b) == ("pw", "key2"))


def ansi():
    """色付きのプロンプト。"""
    return result(getpass.getpass("\x1b[1;33mPassword:\x1b[0m ") == "pw")


def multiline():
    """複数行の説明のあとにプロンプト（gpg 風）。"""
    print('Please enter the passphrase to unlock the OpenPGP secret key:\n'
          '"Alice <alice@example.com>"\n255-bit EDDSA key, ID 0123ABCD,', flush=True)
    return result(getpass.getpass("Passphrase: ") == "pw")


def stdin_noecho():
    """stdin をエコーオフにして読む（bash の read -s 相当）。"""
    return result(read_noecho("Password: ") == "pw")


def stderr():
    """プロンプトを stderr に出す。"""
    return result(read_noecho("Password: ", sys.stderr) == "pw")


def chunked():
    """プロンプトが途中で途切れて届く。"""
    sys.stdout.write("Pass")
    sys.stdout.flush()
    time.sleep(1)
    return result(getpass.getpass("word: ") == "pw")


def self_timeout():
    """コマンド自身がプロンプトの待ちを 3 秒で諦める（sudo の passwd_timeout 相当）。"""
    def give_up(*_):
        print("\ntimed out waiting for password", flush=True)
        sys.exit(2)
    signal.signal(signal.SIGALRM, give_up)
    signal.alarm(3)
    return result(getpass.getpass("Password: ") == "pw")


def give_up_then_confirm():
    """パスワードの待ちを 2 秒で諦め、echo を戻して確認の質問を読む（遅れた答えが届いてはいけない）。"""
    class TimedOut(Exception):
        pass

    def give_up(*_):
        raise TimedOut

    signal.signal(signal.SIGALRM, give_up)
    signal.alarm(2)
    try:
        getpass.getpass("Password: ")  # getpass turns echo back on as the exception leaves it
        return 1
    except TimedOut:
        print("\ntimed out waiting for password", flush=True)
    signal.signal(signal.SIGALRM, signal.SIG_DFL)
    sys.stdout.write("Continue? [y/N] ")
    sys.stdout.flush()
    ready, _, _ = select.select([sys.stdin], [], [], 6)
    print("got " + (sys.stdin.readline().strip() if ready else "(nothing)"), flush=True)
    return 0


def japanese():
    """日本語のプロンプト。"""
    return result(getpass.getpass("パスワード: ") == "pw")


def no_colon():
    """コロンで終わらないプロンプト。"""
    return result(getpass.getpass("Enter PIN> ") == "1234")


def no_flush():
    """プロンプトを出したあと flush せずに読む（プロンプトが端末に出ない）。"""
    return result(read_noecho("Password: ", flush=False) == "pw")


def confirm():
    """確認（エコーオン）のあとにパスワード。"""
    if input("Overwrite existing file? [y/N]: ").strip().lower() != "y":
        return result(False)
    return result(getpass.getpass("Password: ") == "pw")


def curses_ui():
    """curses の全画面 UI の中でパスワードを聞く。"""
    import curses

    def main(scr):
        scr.addstr(0, 0, "Backup tool v1.0")
        scr.addstr(1, 0, "status: ready")
        scr.addstr(3, 0, "Password: ")
        scr.refresh()
        return scr.getstr(3, 10).decode()

    return result(curses.wrapper(main) == "pw")


def _ticker(interval, text):
    import threading

    def run():
        n = 0
        while True:
            time.sleep(interval)
            n += 1
            sys.stdout.write(text(n))
            sys.stdout.flush()
    threading.Thread(target=run, daemon=True).start()


def spinner():
    """プロンプトの後ろでスピナーを回し続ける（同じ行を \\r で上書き）。"""
    sys.stdout.write("Password: ")
    sys.stdout.flush()
    _ticker(0.1, lambda n: "\rPassword: " + "|/-\\"[n % 4] + "\b")
    return result(getpass.getpass("") == "pw")


def noisy():
    """プロンプトを出したあとも、別スレッドがログを 1 秒ごとに出し続ける。"""
    _ticker(1, lambda n: f"\n[log] heartbeat {n}\n")
    return result(getpass.getpass("Password: ") == "pw")


def long_wait():
    """2 つのプロンプトの間に 35 秒の処理が挟まる（ロングポーリングの繋ぎ直しの確認用）。"""
    a = getpass.getpass("Password: ")
    time.sleep(35)
    b = getpass.getpass("Passphrase for second key: ")
    return result((a, b) == ("pw", "key2"))


SCENARIOS = {f.__name__.replace("_", "-"): f for f in (
    login, retry, slow, ansi, multiline, stdin_noecho, stderr, chunked, self_timeout, give_up_then_confirm,
    japanese, no_colon, no_flush, confirm, curses_ui, spinner, noisy, long_wait)}

if __name__ == "__main__":
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("scenario", choices=SCENARIOS)
    sys.exit(SCENARIOS[ap.parse_args().scenario]())
