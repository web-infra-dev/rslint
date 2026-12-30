"""Run one Linux CI command and report its write load without touching stdout."""

# cspell:ignore wbytes
import json
import os
from pathlib import Path
import subprocess
import sys
import time

MIB = 1024 * 1024


def process_io():
    # Linux includes children after wait(), even if their temp files are gone.
    fields = dict(line.split(": ") for line in Path("/proc/self/io").read_text().splitlines())
    return {key: int(fields[key]) for key in ("write_bytes", "cancelled_write_bytes")}


def cgroup_path():
    for line in Path("/proc/self/cgroup").read_text().splitlines():
        if line.startswith("0::/"):
            path = Path(line[4:])
            if ".." not in path.parts:
                return Path("/sys/fs/cgroup") / path
    return None


def sample(group):
    writes = {}
    dirty = None
    if group is not None:
        io = group / "io.stat"
        memory = group / "memory.stat"
        if os.access(io, os.R_OK):
            for line in io.read_text().splitlines():
                device, *fields = line.split()
                for field in fields:
                    if field.startswith("wbytes="):
                        writes[device] = int(field.split("=")[1])
        if os.access(memory, os.R_OK):
            for line in memory.read_text().splitlines():
                if line.startswith("file_dirty "):
                    dirty = int(line.split()[1])
    return writes, dirty


def measure(label, command):
    group = cgroup_path()
    initial, dirty = sample(group)
    peak_dirty = dirty
    previous = initial
    peaks = {}
    before = process_io()
    start = last = time.monotonic()
    with subprocess.Popen(command) as child:
        while True:
            try:
                child.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
            current, dirty = sample(group)
            now = time.monotonic()
            if dirty is not None:
                peak_dirty = dirty if peak_dirty is None else max(peak_dirty, dirty)
            for device, total in current.items():
                delta = total - previous.get(device, 0)
                peaks[device] = max(peaks.get(device, 0), delta / (now - last))
            if child.returncode is not None:
                break
            last, previous = now, current

    after = process_io()
    result = {
        "step": label,
        "GOMAXPROCS": int(os.environ["GOMAXPROCS"]),
        "seconds": round(now - start, 2),
        "process_MiB": {k: round((after[k] - before[k]) / MIB, 2) for k in before},
        "peak_dirty_MiB": None if peak_dirty is None else round(peak_dirty / MIB, 2),
        # Keep device counters separate to avoid adding stacked block devices.
        "cgroup_devices": {
            dev: {
                "written_MiB": round((total - initial.get(dev, 0)) / MIB, 2),
                "peak_MiB_s": round(peaks[dev] / MIB, 2),
            }
            for dev, total in current.items()
        },
    }
    print("CI I/O:", json.dumps(result), file=sys.stderr)
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as summary:
        print("###", label, "\n\n```json", file=summary)
        print(json.dumps(result, indent=2), file=summary)
        print("```", file=summary)
    return child.returncode


if __name__ == "__main__":
    sys.exit(measure(sys.argv[1], sys.argv[2:]))
