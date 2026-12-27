"""Wait until a string is in the System event log file.

Windows writes new events to the .evtx file about 30 seconds after they
happened. The golden tests parse the file itself, so they have to wait.

usage: wait_for_event_log.py STRING
"""
import sys
import time

LOG = r"C:\Windows\System32\winevt\Logs\System.evtx"
needle = sys.argv[1].encode("utf-16-le")
start = time.time()

while time.time() - start < 120:
    with open(LOG, "rb") as fd:
        if needle in fd.read():
            print("Found %s after %d seconds" % (
                sys.argv[1], time.time() - start))
            sys.exit(0)
    time.sleep(1)

sys.exit("%s is still not in %s" % (sys.argv[1], LOG))
