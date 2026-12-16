#!/usr/bin/env python3
"""Classify a narrow release-notes successor; never publish or certify it."""
import importlib.util
from pathlib import Path
import subprocess
import sys

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("release_train_qualify", Path(__file__).with_name("release-train-qualify.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

if __name__ == "__main__":
    try:
        if len(sys.argv) != 3:
            raise ValueError("usage: release-notes-delta.py PARENT CANDIDATE")
        import json
        print(json.dumps(module.classify(*sys.argv[1:]), sort_keys=True))
    except (ValueError, OSError, subprocess.TimeoutExpired) as error:
        print(f"release notes delta: {error}", file=sys.stderr)
        sys.exit(1)
