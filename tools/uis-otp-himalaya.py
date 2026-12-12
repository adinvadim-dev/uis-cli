#!/usr/bin/env python3
"""otp_process helper: read the UIS login code from a mailbox with himalaya.

Usage in config.toml:
  [accounts.NAME.otp_process]
  command = ["/path/to/uis-otp-himalaya.py", "--mail-account", "MAILBOX"]

Waits for a UIS message sent after UIS_OTP_SINCE and prints only
{"schemaVersion":"uis.otp-process/v1","code":"..."}. Messages stay unread.
"""
import argparse
import datetime
import email.utils
import json
import os
import re
import subprocess
import sys
import time

SENDER = "info@uiscom.ru"
CODE = re.compile(r"код:\s*(\d{4,10})\b", re.I)


def himalaya(*args):
    return subprocess.run(["himalaya", *args], capture_output=True, text=True, timeout=40).stdout


def fresh_code(message, since):
    """The code of a message sent at or after since, else None."""
    head = re.search(r"^Date:\s*(.+)$", message, re.M)
    code = CODE.search(message)
    if not head or not code:
        return None
    sent = email.utils.parsedate_to_datetime(head.group(1).strip())
    return code.group(1) if sent >= since else None


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--mail-account", required=True)
    parser.add_argument("--wait", type=int, default=100, help="seconds to wait for the message")
    args = parser.parse_args()
    since = datetime.datetime.fromisoformat(os.environ["UIS_OTP_SINCE"].replace("Z", "+00:00"))
    deadline = time.monotonic() + args.wait
    stale = set()
    while True:
        listed = himalaya("envelope", "list", "-a", args.mail_account, "-s", "10", "-o", "json")
        for item in json.loads(listed or "[]"):
            if (item.get("from") or {}).get("addr") != SENDER or item["id"] in stale:
                continue
            message = himalaya("message", "read", "--preview", "-H", "Date", "-a", args.mail_account, str(item["id"]))
            if not message:  # a failed read says nothing about the message
                continue
            code = fresh_code(message, since)
            if code:
                print(json.dumps({"schemaVersion": "uis.otp-process/v1", "code": code}))
                return 0
            stale.add(item["id"])
        if time.monotonic() >= deadline:
            print("no fresh UIS login code in the mailbox", file=sys.stderr)
            return 3
        time.sleep(3)


if __name__ == "__main__":
    sys.exit(main())
