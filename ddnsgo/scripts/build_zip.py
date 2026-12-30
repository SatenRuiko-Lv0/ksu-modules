#!/usr/bin/env python3
"""Build flashable DDNS-Go Magisk/KernelSU/APatch module zip."""

from __future__ import annotations

import os
import sys
import time
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
SRC_DIR = ROOT / "src"
ASSETS_DIR = ROOT / "assets"
DIST_DIR = ROOT / "dist"

TEXT_EXTENSIONS = {".sh", ".prop", ".md", ".txt"}
TEXT_NAMES = {"update-binary", "updater-script"}
EXEC_NAMES = {
    "update-binary",
    "customize.sh",
    "ddnsgo.sh",
    "get_wan_ipv6.sh",
    "inotify.sh",
    "service.sh",
    "action.sh",
    "uninstall.sh",
    "ddns-go",
}


def read_module_version() -> str:
    prop = SRC_DIR / "module.prop"
    for line in prop.read_text(encoding="utf-8").splitlines():
        if line.startswith("version="):
            return line.split("=", 1)[1].strip()
    return "v1.0"


def is_text_file(rel_posix: str) -> bool:
    p = Path(rel_posix)
    return p.suffix.lower() in TEXT_EXTENSIONS or p.name in TEXT_NAMES


def is_executable(rel_posix: str) -> bool:
    return Path(rel_posix).name in EXEC_NAMES


def add_file(zf: zipfile.ZipFile, src_path: Path, arc_name: str) -> int:
    data = src_path.read_bytes()
    if is_text_file(arc_name) and b"\r\n" in data:
        data = data.replace(b"\r\n", b"\n")
    mode = 0o100755 if is_executable(arc_name) else 0o100644
    zi = zipfile.ZipInfo(arc_name)
    zi.compress_type = zipfile.ZIP_DEFLATED
    zi.create_system = 3  # Unix
    zi.external_attr = mode << 16
    t = time.localtime(src_path.stat().st_mtime)
    zi.date_time = (max(1980, t.tm_year), t.tm_mon, t.tm_mday, t.tm_hour, t.tm_min, t.tm_sec)
    zf.writestr(zi, data, compress_type=zipfile.ZIP_DEFLATED)
    return len(data)


def collect(base: Path) -> list[tuple[Path, str]]:
    out: list[tuple[Path, str]] = []
    if not base.exists():
        return out
    for root, dirs, files in os.walk(base):
        dirs.sort()
        for name in sorted(files):
            fp = Path(root) / name
            out.append((fp, fp.relative_to(base).as_posix()))
    return out


def main() -> int:
    version = read_module_version()
    DIST_DIR.mkdir(parents=True, exist_ok=True)
    out_path = DIST_DIR / f"ddnsgo_{version}.zip"

    entries = collect(SRC_DIR) + collect(ASSETS_DIR)
    raw_bytes = 0
    with zipfile.ZipFile(out_path, "w", compression=zipfile.ZIP_DEFLATED, compresslevel=6) as zf:
        for fp, rel in entries:
            raw_bytes += add_file(zf, fp, rel)

    with zipfile.ZipFile(out_path, "r") as zf:
        bad = zf.testzip()
        if bad is not None:
            print(f"ERROR: zip integrity failed on {bad}", file=sys.stderr)
            return 1
        entry_count = len(zf.infolist())

    zip_bytes = out_path.stat().st_size
    print(f"Built: {out_path}")
    print(f"Entries: {entry_count}, Raw: {raw_bytes / 1024 / 1024:.2f} MiB, Zip: {zip_bytes / 1024 / 1024:.2f} MiB")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
