#!/usr/bin/env python3
"""Copy a docker-archive from stdin to stdout and give its only image one new name.

The qualification host then gets no image without the prefix of this harness, and no
name has to be removed on either host.
"""
import io
import json
import sys
import tarfile


def rename(source, target, name):
    renamed = False
    with tarfile.open(fileobj=source, mode="r|") as old, \
            tarfile.open(fileobj=target, mode="w|", format=tarfile.PAX_FORMAT) as new:
        for member in old:
            if member.name == "repositories":
                continue  # The old form of the same names.
            content = old.extractfile(member) if member.isreg() else None
            if member.name == "manifest.json":
                manifest = json.load(content)
                if len(manifest) != 1:
                    raise SystemExit("the archive must hold exactly one image")
                manifest[0]["RepoTags"] = [name]
                data = json.dumps(manifest).encode()
                member.size, content, renamed = len(data), io.BytesIO(data), True
            new.addfile(member, content)
    if not renamed:
        raise SystemExit("the archive has no manifest.json")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: rename_archive.py NAME <OLD >NEW")
    rename(sys.stdin.buffer, sys.stdout.buffer, sys.argv[1])
