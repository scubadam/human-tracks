#!/usr/bin/env python3
"""Resize, validate, and optimize generated documentation screenshots."""

import argparse
import sys
from pathlib import Path

from PIL import Image

EXPECTED_FILES = [
    "android-dashboard-dark.png",
    "android-dashboard-light.png",
    "android-lists-dark.png",
    "android-lists-light.png",
    "android-policy-dark.png",
    "android-policy-light.png",
    "web-dashboard-dark.png",
    "web-dashboard-light.png",
]


def has_multiple_colors(img: Image.Image) -> bool:
    rgb = img.convert("RGB")
    colors = set()
    for gx in range(1, 5):
        for gy in range(1, 6):
            x = (rgb.width * gx) // 5
            y = (rgb.height * gy) // 6
            colors.add(rgb.getpixel((x, y)))
            if len(colors) >= 2:
                return True
    return False


def optimize_one(src: Path, dst: Path) -> None:
    name = src.name
    max_width = 540 if name.startswith("android-") else 1280
    with Image.open(src) as img:
        if not has_multiple_colors(img):
            raise ValueError(f"{src} appears blank/uniform")
        if img.width > max_width:
            ratio = max_width / float(img.width)
            new_size = (max_width, max(1, int(round(img.height * ratio))))
            img = img.resize(new_size, Image.Resampling.LANCZOS)
        dst.parent.mkdir(parents=True, exist_ok=True)
        img.save(dst, format="PNG", optimize=True)

    size = dst.stat().st_size
    if size <= 5000:
        raise ValueError(f"{dst} is unexpectedly small ({size} bytes)")
    with Image.open(dst) as out_img:
        print(f"Optimized {dst.name}: {out_img.width}x{out_img.height} ({size:,} bytes)")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("input_dir", type=Path)
    parser.add_argument("output_dir", type=Path)
    parser.add_argument("--require-all", action="store_true")
    args = parser.parse_args()

    found = sorted(args.input_dir.rglob("*.png"))
    if not found:
        print(f"ERROR: No PNG files found under {args.input_dir}", file=sys.stderr)
        return 1

    by_name = {}
    for src in found:
        by_name[src.name] = src

    args.output_dir.mkdir(parents=True, exist_ok=True)
    for name, src in sorted(by_name.items()):
        optimize_one(src, args.output_dir / name)

    if args.require_all:
        missing = [f for f in EXPECTED_FILES if not (args.output_dir / f).is_file()]
        if missing:
            print(f"ERROR: Missing required screenshots: {', '.join(missing)}", file=sys.stderr)
            return 1
        print(f"All {len(EXPECTED_FILES)} required screenshots present and valid.")

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
