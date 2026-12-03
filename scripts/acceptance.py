#!/usr/bin/env python3
"""Docker acceptance tests; standard-library Python 3 only.

The long check and the short suite can run independently. All containers have
explicit CPU/memory limits, private names and bounded working files.
"""

import argparse
import json
import pathlib
import subprocess
import tempfile
import time
import uuid


def docker(*args, timeout=60, check=True):
    return subprocess.run(
        ["docker", *args], text=True, capture_output=True, timeout=timeout, check=check
    ).stdout.strip()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", default="zen-blackhole:local")
    parser.add_argument("--soak", action="store_true", help="Run the 600-second combined check")
    parser.add_argument("--output", default="artifacts/acceptance")
    parser.add_argument("--only", help="Run a single named short-suite case")
    opts = parser.parse_args()
    output = pathlib.Path(opts.output)
    output.mkdir(parents=True, exist_ok=True)
    results = []

    def run(name, arguments, *, cpu="1", memory="128m", seconds=5,
            expected=0, readonly=False, signal=None, env=None, sample=False):
        if opts.only and name != opts.only:
            return
        container = "zen-accept-" + uuid.uuid4().hex[:12]
        started = time.monotonic()
        try:
            create = ["create", "--name", container, "--cpus=" + cpu,
                      "--memory=" + memory, "--cap-drop=ALL",
                      "--security-opt=no-new-privileges:true"]
            if readonly:
                create.append("--read-only")
            for key, value in (env or {}).items():
                create += ["-e", key + "=" + value]
            create += [opts.image, "--log-format=json", "--log-interval=10s", *arguments]
            docker(*create)
            # An existing user file must survive all normal and signal exits.
            with tempfile.TemporaryDirectory() as directory:
                sentinel = pathlib.Path(directory) / "keep.txt"
                sentinel.write_text("existing user data\n")
                if not readonly:
                    docker("cp", str(sentinel), container + ":/work/keep.txt")
                docker("start", container)
                if signal:
                    # Wait for full preparation before sending a real signal.
                    deadline = time.monotonic() + 15
                    while time.monotonic() < deadline:
                        if '"msg":"ready"' in docker("logs", container):
                            break
                        time.sleep(0.1)
                    else:
                        raise AssertionError("container did not become ready")
                    time.sleep(0.2)
                    docker("kill", "--signal=" + signal, container)
                code = int(docker("wait", container, timeout=seconds + 45))
                logs = docker("logs", container)
                (output / (name + ".log")).write_text(logs + "\n")
                assert code == expected, f"exit={code}, expected={expected}: {logs}"
                events = []
                for line in logs.splitlines():
                    if line.startswith("{"):
                        events.append(json.loads(line))
                if expected == 0:
                    assert any(e.get("msg") == "ready" for e in events), logs
                    assert any(e.get("msg") == "exited" for e in events), logs
                    docker("cp", container + ":/work/.", str(pathlib.Path(directory) / "after"))
                    after = pathlib.Path(directory) / "after"
                    assert (after / "keep.txt").read_text() == "existing user data\n"
                    assert not list(after.glob(".zen-blackhole-*")), "working file was not removed"
                statuses = [e for e in events if e.get("msg") == "status" and e["sample_seconds"] >= 1]
                result = {"name": name, "exit_code": code, "seconds": round(time.monotonic() - started, 2)}
                if sample:
                    # Discard the first status interval as warm-up.
                    statuses = statuses[1:]
                    length = sum(e["sample_seconds"] for e in statuses)
                    assert length >= 30, f"insufficient stable samples: {length}s"
                    actual = sum(e["cpu_actual_percent"] * e["sample_seconds"] for e in statuses) / length
                    target = sum(e["cpu_target_average_percent"] * e["sample_seconds"] for e in statuses) / length
                    assert abs(actual - target) <= 5, f"CPU actual={actual}, target={target}"
                    result.update(cpu_actual_percent=actual, cpu_target_percent=target, sample_seconds=length)
                if expected == 0 and "--memory=16MiB" in arguments:
                    assert any(e.get("memory_held_bytes") == 16 << 20 for e in events)
                if expected == 0 and "--disk-size=4MiB" in arguments:
                    assert any(e.get("disk_written_bytes", 0) > 0 and e.get("disk_read_bytes", 0) > 0 for e in events)
                if name == "soak-600s":
                    assert statuses[-1]["elapsed_seconds"] >= 600
                    assert statuses[-1]["rss_bytes"] < 64 << 20, "unexpected resident memory growth"
                    assert statuses[-1]["rss_bytes"] - statuses[0]["rss_bytes"] < 16 << 20
                    result.update(final_rss_bytes=statuses[-1]["rss_bytes"],
                                  disk_written_bytes=statuses[-1]["disk_written_bytes"],
                                  disk_read_bytes=statuses[-1]["disk_read_bytes"])
                results.append(result)
                print(json.dumps(result), flush=True)
        finally:
            docker("rm", "-f", "-v", container, check=False)
            (output / "results.json").write_text(json.dumps(results, indent=2) + "\n")

    if opts.soak:
        run("soak-600s", ["--cpu=20", "--memory=16MiB", "--disk-dir=/work", "--disk-size=4MiB", "--duration=600s"], seconds=600, sample=True)
        return

    run("fixed-half-core", ["--cpu=40", "--duration=45s"], cpu="0.5", seconds=45, sample=True)
    run("curve", ["--cpu-mode=curve", "--cpu-min=10", "--cpu-max=50", "--cpu-period=20s", "--duration=45s"], seconds=45, sample=True)
    run("combined", ["--cpu=30", "--memory=16MiB", "--disk-dir=/work", "--disk-size=4MiB", "--duration=45s"], seconds=45, sample=True)
    run("fixed-two-cores", ["--cpu=75", "--duration=45s"], cpu="2", seconds=45, sample=True)
    run("memory-only", ["--memory=16MiB", "--duration=2s"])
    run("disk-only", ["--disk-dir=/work", "--disk-size=4MiB", "--duration=2s"])
    run("flag-over-env", ["--cpu=20", "--duration=2s"], env={"ZEN_CPU": "invalid"})
    run("env-only", [], env={"ZEN_MEMORY": "16MiB", "ZEN_DURATION": "2s"})
    run("no-load", [], expected=2)
    run("invalid-percent", ["--cpu=NaN"], expected=2)
    run("insufficient-memory", ["--memory=120MiB"], expected=1)
    run("readonly-directory", ["--disk-dir=/work", "--disk-size=4MiB"], readonly=True, expected=1)
    run("sigterm", ["--cpu=20", "--memory=16MiB", "--disk-dir=/work", "--disk-size=4MiB"], signal="TERM")
    run("sigint", ["--disk-dir=/work", "--disk-size=4MiB"], signal="INT")


if __name__ == "__main__":
    main()
