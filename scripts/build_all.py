#!/usr/bin/env python3
"""Unified deterministic packager for all KernelSU modules in ksu-modules."""

import json
import os
import re
import zipfile

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DIST_DIR = os.path.join(REPO_ROOT, "dist")
UPDATE_DIR = os.path.join(REPO_ROOT, "update")
GITHUB_REPO = os.environ.get("GITHUB_REPOSITORY", "SatenRuiko-Lv0/ksu-modules")

STANDARD_UPDATE_BINARY = b"""#!/sbin/sh
umask 022
ui_print() { echo "$1"; }
require_new_magisk() {
  ui_print "*******************************"
  ui_print " Please install Magisk v20.4+! "
  ui_print "*******************************"
  exit 1
}
OUTFD=$2
ZIPFILE=$3
mount /data 2>/dev/null
[ -f /data/adb/magisk/util_functions.sh ] || require_new_magisk
. /data/adb/magisk/util_functions.sh
[ $MAGISK_VER_CODE -lt 20400 ] && require_new_magisk
install_module
exit 0
"""

STANDARD_UPDATER_SCRIPT = b"#MAGISK\n"

TEXT_EXTS = (
    ".sh", ".prop", ".conf", ".yaml", ".example", ".xml", ".c",
    ".go", ".mod", ".java", ".html", ".md", ".py", ".json", ".inotify", ".service",
)


def parse_prop(prop_path):
    props = {}
    with open(prop_path, "r", encoding="utf-8") as f:
        for line in f:
            line = line.strip()
            if "=" in line and not line.startswith("#"):
                k, v = line.split("=", 1)
                props[k.strip()] = v.strip()
    return props


def add_entry(zf, arcname, data, mode=0o644):
    zi = zipfile.ZipInfo(arcname)
    zi.create_system = 3  # Unix
    zi.external_attr = (mode & 0xFFFF) << 16
    zi.compress_type = zipfile.ZIP_DEFLATED
    zf.writestr(zi, data)


def pack_module(src_dir, zip_name, extra_roots=None, skip_dirs=()):
    os.makedirs(DIST_DIR, exist_ok=True)
    os.makedirs(UPDATE_DIR, exist_ok=True)

    prop_path = os.path.join(src_dir, "module.prop")
    props = parse_prop(prop_path)
    mod_id = props["id"]
    ver = props.get("version", "v1.0")
    vcode = int(re.sub(r"[^0-9]", "", props.get("versionCode", "1")) or "1")

    zip_path = os.path.join(DIST_DIR, zip_name)
    added = set()

    with zipfile.ZipFile(zip_path, "w", zipfile.ZIP_DEFLATED) as zf:
        roots = [src_dir] + (extra_roots or [])
        for root in roots:
            if not os.path.isdir(root):
                continue
            for dirpath, dirnames, filenames in os.walk(root):
                dirnames[:] = [d for d in sorted(dirnames) if d not in skip_dirs and d != "__pycache__"]
                for fn in sorted(filenames):
                    full = os.path.join(dirpath, fn)
                    rel = os.path.relpath(full, root).replace("\\", "/")
                    if rel in added:
                        continue
                    with open(full, "rb") as f:
                        data = f.read()
                    if rel.endswith(TEXT_EXTS) or fn in ("update-binary", "updater-script", "LICENSE"):
                        data = data.replace(b"\r\n", b"\n")
                    is_exec = (
                        rel.endswith((".sh", ".inotify", ".service"))
                        or rel.startswith(("bin/", "system/bin/"))
                        or rel.endswith("/update-binary")
                    )
                    add_entry(zf, rel, data, 0o755 if is_exec else 0o644)
                    added.add(rel)

        if "META-INF/com/google/android/update-binary" not in added:
            add_entry(zf, "META-INF/com/google/android/update-binary", STANDARD_UPDATE_BINARY, 0o755)
        if "META-INF/com/google/android/updater-script" not in added:
            add_entry(zf, "META-INF/com/google/android/updater-script", STANDARD_UPDATER_SCRIPT, 0o644)

    # Write KernelSU updateJson manifest
    update_obj = {
        "version": ver,
        "versionCode": vcode,
        "zipUrl": f"https://github.com/{GITHUB_REPO}/releases/latest/download/{zip_name}",
        "changelog": f"https://raw.githubusercontent.com/{GITHUB_REPO}/main/README.md",
    }
    update_path = os.path.join(UPDATE_DIR, f"{mod_id}.json")
    with open(update_path, "w", encoding="utf-8", newline="\n") as f:
        json.dump(update_obj, f, indent=2, ensure_ascii=False)
        f.write("\n")

    print(f"PACKED {zip_name:32s} ({os.path.getsize(zip_path)/1024:7.1f} KB)  id={mod_id} ver={ver}({vcode})")


def main():
    specs = [
        ("sys-tweaks", "sys-tweaks.zip", None, ()),
        ("lite-battery-sim", "lite-battery-sim.zip", None, ("src",)),
        (os.path.join("coreproxy", "src"), "coreproxy-scripts.zip", None, ()),
        (os.path.join("tg-guard", "src"), "tg-guard.zip", None, ()),
        (os.path.join("v6punch", "src"), "v6punch.zip", None, ()),
        (os.path.join("eth-tether", "src"), "eth-tether.zip", None, ()),
        (os.path.join("lannas", "src"), "lannas.zip", None, ()),
        (os.path.join("ddnsgo", "src"), "ddnsgo.zip", [os.path.join(REPO_ROOT, "ddnsgo", "assets")], ()),
    ]
    for rel_src, zip_name, extra, skips in specs:
        src_dir = os.path.join(REPO_ROOT, rel_src)
        if os.path.isdir(src_dir):
            pack_module(src_dir, zip_name, extra, skips)


if __name__ == "__main__":
    main()
