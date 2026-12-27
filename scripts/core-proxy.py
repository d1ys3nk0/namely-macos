#!/usr/bin/env python3
"""Create a file Go module proxy for the pinned, unpublished Core commit."""
import io
import json
import pathlib
import subprocess
import sys
import tarfile
import zipfile

revision = "1303a34378237d9f83c9df75ddfdd01b06154ee9"
version = "v0.0.0-20261227172638-1303a3437823"
module = "github.com/d1ys3nk0/namely-core"
if len(sys.argv) != 3:
    sys.exit("usage: core-proxy.py CORE_GIT_CHECKOUT OUTPUT_PROXY")
repo, output = sys.argv[1:]
archive = subprocess.check_output(["git", "-C", repo, "archive", "--format=tar", revision])
with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
    files = [(m.name, tar.extractfile(m).read()) for m in tar if m.isfile()]
target = pathlib.Path(output) / module / "@v"
target.mkdir(parents=True, exist_ok=True)
(target / (version + ".mod")).write_bytes(dict(files)["go.mod"])
(target / (version + ".info")).write_text(json.dumps({"Version": version, "Time": "2026-12-27T17:26:38Z"}) + "\n")
with zipfile.ZipFile(target / (version + ".zip"), "w", compression=zipfile.ZIP_DEFLATED) as z:
    for name, data in files:
        z.writestr(module + "@" + version + "/" + name, data)
