#!/usr/bin/env python3
"""Fail packaging if a shipped executable does not match the app's macOS floor."""
import subprocess
import sys


def verify(path, arch):
    arches = subprocess.check_output(["/usr/bin/lipo", "-archs", path], text=True).split()
    if arches != [arch]:
        raise ValueError(f"{path}: expected architecture {arch}, got {arches}")
    output = subprocess.check_output(["/usr/bin/xcrun", "vtool", "-show-build", path], text=True)
    fields = [line.split() for line in output.splitlines()]
    platforms = [line[1] for line in fields if len(line) == 2 and line[0] == "platform"]
    minimums = [line[1] for line in fields if len(line) == 2 and line[0] == "minos"]
    if platforms != ["MACOS"] or minimums != ["13.0"]:
        raise ValueError(f"{path}: expected MACOS 13.0, got platforms={platforms} minimums={minimums}")


def main(args):
    if len(args) < 2:
        raise ValueError("expected architecture and at least one executable")
    for path in args[1:]:
        verify(path, args[0])


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except (OSError, subprocess.CalledProcessError, ValueError) as error:
        print(f"macOS executable validation failed: {error}", file=sys.stderr)
        sys.exit(1)
