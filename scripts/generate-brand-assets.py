#!/usr/bin/env python3
"""Generate cohesive SVG brand assets and Android VectorDrawables for human-tracks.

Pure Python 3 standard library. Emits:
  - web/static/icons/icon.svg          (512x512 master squircle icon)
  - docs/images/icon.svg               (copy of master icon)
  - docs/images/icon-maskable.svg      (512x512 full-bleed maskable safe-zone icon)
  - docs/images/logo.svg               (800x800 stacked logo with wordmark & subtitle)
  - docs/images/social_preview.svg     (1280x640 GitHub social preview banner)
  - android/app/src/main/res/drawable/ic_launcher_background.xml
  - android/app/src/main/res/drawable/ic_launcher_foreground.xml
"""

from __future__ import annotations

import math
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent

# Brand palette
BG_DARK = "#0B1120"
BG_MID = "#0E1525"
BG_TOP = "#152238"
BORDER = "#1E293B"
CYAN = "#38BDF8"
CYAN_DEEP = "#0284C7"
AMBER = "#F59E0B"
AMBER_LIGHT = "#FBBF24"
EMERALD = "#10B981"
EMERALD_LIGHT = "#34D399"
EMERALD_DEEP = "#059669"
WHITE = "#F8FAFC"
SLATE_MUTED = "#94A3B8"


def _sample_helix(
    cx: float,
    cy: float,
    height: float,
    amp: float,
    cycles: float,
    steps: int = 240,
) -> tuple[list[tuple[float, float, float, float]], list[tuple[float, float, float, float]]]:
    """Return (strand_a_points, strand_b_points) with (x, y, z, theta)."""
    a_pts: list[tuple[float, float, float, float]] = []
    b_pts: list[tuple[float, float, float, float]] = []
    for i in range(steps + 1):
        u = i / steps
        t = (u - 0.5) * 2.0
        theta = t * cycles * math.pi
        y = cy + t * (height / 2.0)
        dx = amp * math.sin(theta)
        z = math.cos(theta)
        a_pts.append((cx + dx, y, z, theta))
        b_pts.append((cx - dx, y, -z, theta))
    return a_pts, b_pts


def _path_d(pts: list[tuple[float, float]]) -> str:
    head = f"M{pts[0][0]:.2f},{pts[0][1]:.2f}"
    tail = " ".join(f"L{x:.2f},{y:.2f}" for x, y in pts[1:])
    return f"{head} {tail}"


def _crossing_arcs(
    pts: list[tuple[float, float, float, float]],
    window_sin: float = 0.55,
) -> list[list[tuple[float, float]]]:
    """Extract short smooth arcs strictly around crossings where the strand passes in front (z > 0)."""
    segs: list[list[tuple[float, float]]] = []
    cur: list[tuple[float, float]] = []
    for x, y, z, theta in pts:
        if z > 0.35 and abs(math.sin(theta)) <= window_sin:
            cur.append((x, y))
        else:
            if len(cur) >= 3:
                segs.append(cur)
            cur = []
    if len(cur) >= 3:
        segs.append(cur)
    return segs


def _helix_svg_group(
    cx: float = 224.0,
    cy: float = 258.0,
    height: float = 340.0,
    amp: float = 68.0,
    cycles: float = 1.50,
    tilt_deg: float = -22.0,
    stroke_w: float = 19.0,
    rung_w: float = 10.0,
    prefix: str = "g",
) -> str:
    a_pts, b_pts = _sample_helix(cx, cy, height, amp, cycles, steps=260)

    # Place crisp equalizer base-pair rungs cleanly inside the open loops.
    # For cycles=1.50, crossings occur at t = -0.667, 0.0, +0.667; wide bellies at ±0.333 and ±0.92.
    rungs: list[str] = []
    for t in (-0.90, -0.45, -0.33, -0.21, 0.21, 0.33, 0.45, 0.90):
        theta = t * cycles * math.pi
        y = cy + t * (height / 2.0)
        dx = amp * math.sin(theta)
        x1, x2 = cx - dx, cx + dx
        rungs.append(
            f'<line x1="{x1:.2f}" y1="{y:.2f}" x2="{x2:.2f}" y2="{y:.2f}" '
            f'stroke="url(#{prefix}-rung)" stroke-width="{rung_w:.1f}" stroke-linecap="round" opacity="0.90"/>'
        )

    # Split cleanly into back (z < 0, slightly dimmer/thinner) and front (z >= 0, bright & bold)
    # with smooth butt-less overlap so crossings read cleanly in 3D with zero dark halo boxes.
    def _depth_segs(pts: list[tuple[float, float, float, float]], want_front: bool) -> list[list[tuple[float, float]]]:
        segs: list[list[tuple[float, float]]] = []
        cur: list[tuple[float, float]] = []
        for x, y, z, _ in pts:
            is_f = z >= 0.0
            if is_f == want_front:
                cur.append((x, y))
            else:
                if len(cur) >= 2:
                    segs.append(cur)
                cur = []
        if len(cur) >= 2:
            segs.append(cur)
        return segs

    back_strands = "".join(
        f'<path d="{_path_d(s)}" fill="none" stroke="url(#{prefix}-amber)" opacity="0.72" '
        f'stroke-width="{stroke_w - 3.0:.1f}" stroke-linecap="round" stroke-linejoin="round"/>'
        for s in _depth_segs(b_pts, want_front=False)
    ) + "".join(
        f'<path d="{_path_d(s)}" fill="none" stroke="url(#{prefix}-cyan)" opacity="0.72" '
        f'stroke-width="{stroke_w - 3.0:.1f}" stroke-linecap="round" stroke-linejoin="round"/>'
        for s in _depth_segs(a_pts, want_front=False)
    )

    front_strands = "".join(
        f'<path d="{_path_d(s)}" fill="none" stroke="url(#{prefix}-amber)" '
        f'stroke-width="{stroke_w:.1f}" stroke-linecap="round" stroke-linejoin="round"/>'
        for s in _depth_segs(b_pts, want_front=True)
    ) + "".join(
        f'<path d="{_path_d(s)}" fill="none" stroke="url(#{prefix}-cyan)" '
        f'stroke-width="{stroke_w:.1f}" stroke-linecap="round" stroke-linejoin="round"/>'
        for s in _depth_segs(a_pts, want_front=True)
    )

    # Tiny smooth dot nodes at the rungs where they meet the strands for crisp DNA read.
    return (
        f'<g transform="rotate({tilt_deg} {cx:.1f} {cy:.1f})">'
        f"{''.join(rungs)}"
        f"{back_strands}"
        f"{front_strands}"
        f"</g>"
    )


def _emblem_inner(prefix: str = "em") -> str:
    """Core DNA helix + music notes + checkmark emblem in 512x512 coordinates."""
    helix = _helix_svg_group(
        cx=226.0,
        cy=258.0,
        height=340.0,
        amp=68.0,
        cycles=1.50,
        tilt_deg=-22.0,
        stroke_w=19.0,
        rung_w=10.0,
        prefix=prefix,
    )

    # Crisp white beamed eighth notes (upper right) with midnight separation halo.
    beamed_notes = f"""
    <g transform="translate(314, 58) rotate(7 56 56)">
      <path d="M38 92 L38 22 L100 8 L100 78" fill="none" stroke="{BG_MID}" stroke-width="22" stroke-linecap="round" stroke-linejoin="round"/>
      <ellipse cx="22" cy="94" rx="20" ry="15" transform="rotate(-18 22 94)" fill="{BG_MID}" stroke="{BG_MID}" stroke-width="12"/>
      <ellipse cx="84" cy="80" rx="20" ry="15" transform="rotate(-18 84 80)" fill="{BG_MID}" stroke="{BG_MID}" stroke-width="12"/>
      <path d="M38 92 L38 20 L100 6 L100 78" fill="none" stroke="{WHITE}" stroke-width="12" stroke-linecap="round" stroke-linejoin="round"/>
      <path d="M38 20 L100 6 L100 25 L38 39 Z" fill="{WHITE}"/>
      <ellipse cx="22" cy="94" rx="19" ry="14" transform="rotate(-18 22 94)" fill="{WHITE}"/>
      <ellipse cx="84" cy="80" rx="19" ry="14" transform="rotate(-18 84 80)" fill="{WHITE}"/>
    </g>"""

    # Secondary floating cyan eighth note (upper left, cleanly separated from helix).
    single_note = f"""
    <g transform="translate(52, 168) rotate(-14 28 42)">
      <path d="M34 62 L34 10 C46 15 57 22 55 37 C49 29 43 26 34 24" fill="none" stroke="{BG_MID}" stroke-width="16" stroke-linecap="round" stroke-linejoin="round"/>
      <ellipse cx="20" cy="64" rx="15" ry="11" transform="rotate(-18 20 64)" fill="{BG_MID}" stroke="{BG_MID}" stroke-width="10"/>
      <path d="M34 62 L34 10 C46 15 57 22 55 37 C49 29 43 26 34 24" fill="none" stroke="{CYAN}" stroke-width="8.5" stroke-linecap="round" stroke-linejoin="round"/>
      <path d="M34 10 C47 16 58 24 55 38 C49 29 42 26 34 24 Z" fill="{CYAN}"/>
      <ellipse cx="20" cy="64" rx="14" ry="10.5" transform="rotate(-18 20 64)" fill="{CYAN}"/>
    </g>"""

    # Emerald verification checkmark badge (lower right).
    badge = f"""
    <g>
      <circle cx="378" cy="374" r="88" fill="{BG_MID}"/>
      <circle cx="378" cy="374" r="74" fill="url(#{prefix}-emerald)"/>
      <circle cx="378" cy="374" r="69" fill="none" stroke="#FFFFFF" stroke-opacity="0.22" stroke-width="3"/>
      <path d="M343 375 L367 399 L415 349" fill="none" stroke="#FFFFFF" stroke-width="20" stroke-linecap="round" stroke-linejoin="round"/>
    </g>"""

    return f"{helix}{single_note}{beamed_notes}{badge}"


def _emblem_defs(prefix: str = "em") -> str:
    return f"""
    <linearGradient id="{prefix}-bg" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="{BG_TOP}"/>
      <stop offset="55%" stop-color="{BG_MID}"/>
      <stop offset="100%" stop-color="{BG_DARK}"/>
    </linearGradient>
    <radialGradient id="{prefix}-glow-cyan" cx="38%" cy="42%" r="52%">
      <stop offset="0%" stop-color="{CYAN}" stop-opacity="0.18"/>
      <stop offset="100%" stop-color="{CYAN}" stop-opacity="0"/>
    </radialGradient>
    <radialGradient id="{prefix}-glow-em" cx="76%" cy="76%" r="36%">
      <stop offset="0%" stop-color="{EMERALD}" stop-opacity="0.22"/>
      <stop offset="100%" stop-color="{EMERALD}" stop-opacity="0"/>
    </radialGradient>
    <linearGradient id="{prefix}-cyan" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="{CYAN}"/>
      <stop offset="100%" stop-color="{CYAN_DEEP}"/>
    </linearGradient>
    <linearGradient id="{prefix}-amber" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="{AMBER_LIGHT}"/>
      <stop offset="100%" stop-color="{AMBER}"/>
    </linearGradient>
    <linearGradient id="{prefix}-rung" gradientUnits="userSpaceOnUse" x1="158" y1="0" x2="294" y2="0">
      <stop offset="0%" stop-color="{CYAN}"/>
      <stop offset="50%" stop-color="{EMERALD_LIGHT}"/>
      <stop offset="100%" stop-color="{AMBER_LIGHT}"/>
    </linearGradient>
    <linearGradient id="{prefix}-emerald" x1="0" y1="0" x2="1" y2="1">
      <stop offset="0%" stop-color="{EMERALD_LIGHT}"/>
      <stop offset="100%" stop-color="{EMERALD_DEEP}"/>
    </linearGradient>"""


def build_icon_svg(maskable: bool = False) -> str:
    prefix = "mk" if maskable else "ic"
    if maskable:
        bg = f'<rect width="512" height="512" fill="url(#{prefix}-bg)"/>'
        inner = (
            f'<g transform="translate(256, 256) scale(0.75) translate(-256, -256)">'
            f"{_emblem_inner(prefix)}</g>"
        )
    else:
        bg = (
            f'<rect x="12" y="12" width="488" height="488" rx="108" fill="url(#{prefix}-bg)" '
            f'stroke="{BORDER}" stroke-width="4"/>'
            f'<rect x="12" y="12" width="488" height="488" rx="108" fill="url(#{prefix}-glow-cyan)"/>'
            f'<rect x="12" y="12" width="488" height="488" rx="108" fill="url(#{prefix}-glow-em)"/>'
        )
        inner = _emblem_inner(prefix)

    return f"""<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" width="512" height="512">
  <defs>{_emblem_defs(prefix)}
  </defs>
  {bg}
  {inner}
</svg>
"""


def _corner_brackets(x: float, y: float, size: float, arm: float = 64.0, r: float = 28.0, stroke_w: float = 12.0) -> str:
    x2 = x + size
    y2 = y + size
    return f"""
  <g fill="none" stroke="{CYAN}" stroke-width="{stroke_w}" stroke-linecap="round" stroke-linejoin="round" opacity="0.92">
    <path d="M{x} {y + arm} L{x} {y + r} Q{x} {y} {x + r} {y} L{x + arm} {y}"/>
    <path d="M{x2 - arm} {y} L{x2 - r} {y} Q{x2} {y} {x2} {y + r} L{x2} {y + arm}"/>
    <path d="M{x} {y2 - arm} L{x} {y2 - r} Q{x} {y2} {x + r} {y2} L{x + arm} {y2}"/>
    <path d="M{x2 - arm} {y2} L{x2 - r} {y2} Q{x2} {y2} {x2} {y2 - r} L{x2} {y2 - arm}"/>
  </g>"""


def build_logo_svg() -> str:
    font = "Liberation Sans, DejaVu Sans, Montserrat, Inter, system-ui, sans-serif"
    return f"""<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 800 800" width="800" height="800">
  <defs>{_emblem_defs("lg")}
  </defs>
  <rect width="800" height="800" fill="url(#lg-bg)"/>
  <rect width="800" height="800" fill="url(#lg-glow-cyan)"/>
  <rect width="800" height="800" fill="url(#lg-glow-em)"/>
  {_corner_brackets(168, 76, 464, arm=74, r=32, stroke_w=13)}
  <g transform="translate(400, 308) scale(0.76) translate(-256, -256)">
    {_emblem_inner("lg")}
  </g>
  <text x="400" y="652" text-anchor="middle" font-family="{font}" font-size="88" font-weight="bold" letter-spacing="4">
    <tspan fill="{WHITE}">HUMAN </tspan><tspan fill="{EMERALD}">TRACKS</tspan>
  </text>
  <text x="400" y="708" text-anchor="middle" font-family="{font}" font-size="25" font-weight="normal" letter-spacing="6" fill="{SLATE_MUTED}">
    REAL ARTISTS  •  ZERO AI SLOP
  </text>
</svg>
"""


def build_social_preview_svg() -> str:
    font = "Liberation Sans, DejaVu Sans, Montserrat, Inter, system-ui, sans-serif"
    pills = [
        (556, "FOSS • AGPL-3.0", 204, EMERALD),
        (776, "ZERO TELEMETRY", 198, CYAN),
        (990, "ANDROID + GO", 174, AMBER_LIGHT),
    ]
    pill_svg = "".join(
        f'<g>'
        f'<rect x="{px}" y="442" width="{pw}" height="46" rx="23" fill="{color}" fill-opacity="0.14" stroke="{color}" stroke-width="2" stroke-opacity="0.65"/>'
        f'<text x="{px + pw / 2:.1f}" y="472" text-anchor="middle" font-family="{font}" font-size="18" font-weight="bold" letter-spacing="1.5" fill="{color}">{label}</text>'
        f'</g>'
        for px, label, pw, color in pills
    )

    return f"""<?xml version="1.0" encoding="UTF-8"?>
<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1280 640" width="1280" height="640">
  <defs>{_emblem_defs("sp")}
    <linearGradient id="sp-divider" x1="0" y1="0" x2="1" y2="0">
      <stop offset="0%" stop-color="{CYAN}"/>
      <stop offset="50%" stop-color="{EMERALD}"/>
      <stop offset="100%" stop-color="{AMBER}"/>
    </linearGradient>
  </defs>
  <rect width="1280" height="640" fill="url(#sp-bg)"/>
  <rect width="1280" height="640" fill="url(#sp-glow-cyan)"/>
  <rect width="1280" height="640" fill="url(#sp-glow-em)"/>
  <rect x="28" y="28" width="1224" height="584" rx="24" fill="none" stroke="{BORDER}" stroke-width="2"/>
  {_corner_brackets(92, 112, 416, arm=66, r=28, stroke_w=12)}
  <g transform="translate(300, 320) scale(0.68) translate(-256, -256)">
    {_emblem_inner("sp")}
  </g>
  <text x="556" y="232" font-family="{font}" font-size="73" font-weight="bold" letter-spacing="3">
    <tspan fill="{WHITE}">HUMAN </tspan><tspan fill="{EMERALD}">TRACKS</tspan>
  </text>
  <text x="556" y="284" font-family="{font}" font-size="28" font-weight="bold" letter-spacing="4.5" fill="{CYAN}">
    AUTHENTIC MUSIC GUARD
  </text>
  <rect x="556" y="310" width="608" height="4" rx="2" fill="url(#sp-divider)" opacity="0.85"/>
  <text x="556" y="362" font-family="{font}" font-size="24" fill="{WHITE}" opacity="0.92">
    Open-source AI music filter &amp; auto-skipper for
  </text>
  <text x="556" y="400" font-family="{font}" font-size="20.5" fill="{SLATE_MUTED}">
    Android Auto  •  YouTube Music  •  Google Home Cast  •  Home Assistant
  </text>
  {pill_svg}
</svg>
"""


def _rotate_pt(x: float, y: float, cx: float, cy: float, deg: float) -> tuple[float, float]:
    rad = math.radians(deg)
    dx, dy = x - cx, y - cy
    return cx + dx * math.cos(rad) - dy * math.sin(rad), cy + dx * math.sin(rad) + dy * math.cos(rad)


def _android_path_d(pts: list[tuple[float, float]]) -> str:
    return f"M{pts[0][0]:.2f},{pts[0][1]:.2f} " + " ".join(f"L{x:.2f},{y:.2f}" for x, y in pts[1:])


def build_android_vector_drawables() -> tuple[str, str]:
    """Build 108dp VectorDrawables keeping foreground geometry inside [21, 87] safe circle."""
    bg_xml = f"""<?xml version="1.0" encoding="utf-8"?>
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <path
        android:fillColor="{BG_MID}"
        android:pathData="M0,0h108v108h-108z" />
</vector>
"""
    scale = 0.125
    cx_a, cy_a = 50.25, 54.25
    a_pts, b_pts = _sample_helix(cx_a, cy_a, height=42.5, amp=8.5, cycles=1.50, steps=140)
    rot = lambda p: _rotate_pt(p[0], p[1], cx_a, cy_a, -22.0)

    rungs_xml: list[str] = []
    for t in (-0.90, -0.45, -0.33, -0.21, 0.21, 0.33, 0.45, 0.90):
        theta = t * 1.50 * math.pi
        y = cy_a + t * 21.25
        dx = 8.5 * math.sin(theta)
        p1 = rot((cx_a - dx, y))
        p2 = rot((cx_a + dx, y))
        rungs_xml.append(
            f'    <path android:fillColor="#00000000" android:strokeColor="{EMERALD_LIGHT}" '
            f'android:strokeWidth="1.25" android:strokeLineCap="round" '
            f'android:pathData="M{p1[0]:.2f},{p1[1]:.2f} L{p2[0]:.2f},{p2[1]:.2f}" />'
        )

    def _depth_segs_a(pts: list[tuple[float, float, float, float]], want_front: bool) -> list[list[tuple[float, float]]]:
        segs: list[list[tuple[float, float]]] = []
        cur: list[tuple[float, float]] = []
        for x, y, z, _ in pts:
            if (z >= 0.0) == want_front:
                cur.append(rot((x, y)))
            else:
                if len(cur) >= 2:
                    segs.append(cur)
                cur = []
        if len(cur) >= 2:
            segs.append(cur)
        return segs

    def strand_depth_xml(pts: list[tuple[float, float, float, float]], color: str, want_front: bool) -> list[str]:
        width = "2.4" if want_front else "2.0"
        alpha = "" if want_front else ' android:strokeAlpha="0.72"'
        return [
            f'    <path android:fillColor="#00000000" android:strokeColor="{color}"{alpha} '
            f'android:strokeWidth="{width}" android:strokeLineCap="round" android:strokeLineJoin="round" '
            f'android:pathData="{_android_path_d(seg)}" />'
            for seg in _depth_segs_a(pts, want_front)
        ]

    def m(x: float, y: float) -> tuple[float, float]:
        return 54.0 + (x - 256.0) * scale, 54.0 + (y - 256.0) * scale

    bx, by = m(378.0, 374.0)
    br_outer = 11.2
    br_inner = 9.4
    c1, c2, c3 = m(344.0, 375.0), m(367.0, 398.0), m(414.0, 350.0)
    n1, n2, n3, n4 = m(352.0, 152.0), m(352.0, 82.0), m(414.0, 68.0), m(414.0, 138.0)

    fg_parts = [
        *rungs_xml,
        *strand_depth_xml(b_pts, AMBER, False),
        *strand_depth_xml(a_pts, CYAN, False),
        *strand_depth_xml(b_pts, AMBER, True),
        *strand_depth_xml(a_pts, CYAN, True),
        # White beamed note (upper right)
        f'    <path android:fillColor="#00000000" android:strokeColor="{BG_MID}" android:strokeWidth="3.2" android:strokeLineCap="round" android:strokeLineJoin="round" android:pathData="M{n1[0]:.2f},{n1[1]:.2f} L{n2[0]:.2f},{n2[1]:.2f} L{n3[0]:.2f},{n3[1]:.2f} L{n4[0]:.2f},{n4[1]:.2f}" />',
        f'    <path android:fillColor="#00000000" android:strokeColor="{WHITE}" android:strokeWidth="1.8" android:strokeLineCap="round" android:strokeLineJoin="round" android:pathData="M{n1[0]:.2f},{n1[1]:.2f} L{n2[0]:.2f},{n2[1]:.2f} L{n3[0]:.2f},{n3[1]:.2f} L{n4[0]:.2f},{n4[1]:.2f}" />',
        f'    <path android:fillColor="{WHITE}" android:pathData="M{n2[0]:.2f},{n2[1]:.2f} L{n3[0]:.2f},{n3[1]:.2f} L{n3[0]:.2f},{n3[1]+2.3:.2f} L{n2[0]:.2f},{n2[1]+2.3:.2f} Z" />',
        f'    <path android:fillColor="{WHITE}" android:pathData="M{n1[0]-2.6:.2f},{n1[1]+0.3:.2f} a2.6,1.9 0 1,0 5.2,0 a2.6,1.9 0 1,0 -5.2,0" />',
        f'    <path android:fillColor="{WHITE}" android:pathData="M{n4[0]-2.6:.2f},{n4[1]+0.3:.2f} a2.6,1.9 0 1,0 5.2,0 a2.6,1.9 0 1,0 -5.2,0" />',
        # Cyan floating note (left)
        f'    <path android:fillColor="#00000000" android:strokeColor="{CYAN}" android:strokeWidth="1.4" android:strokeLineCap="round" android:pathData="M31.5,51.5 L31.5,43.0 L36.0,45.5" />',
        f'    <path android:fillColor="{CYAN}" android:pathData="M27.6,51.8 a2.2,1.6 0 1,0 4.4,0 a2.2,1.6 0 1,0 -4.4,0" />',
        # Emerald checkmark badge (lower right)
        f'    <path android:fillColor="{BG_MID}" android:pathData="M{bx-br_outer:.2f},{by:.2f} a{br_outer:.2f},{br_outer:.2f} 0 1,0 {br_outer*2:.2f},0 a{br_outer:.2f},{br_outer:.2f} 0 1,0 -{br_outer*2:.2f},0" />',
        f'    <path android:fillColor="{EMERALD}" android:pathData="M{bx-br_inner:.2f},{by:.2f} a{br_inner:.2f},{br_inner:.2f} 0 1,0 {br_inner*2:.2f},0 a{br_inner:.2f},{br_inner:.2f} 0 1,0 -{br_inner*2:.2f},0" />',
        f'    <path android:fillColor="#00000000" android:strokeColor="#FFFFFF" android:strokeWidth="2.8" android:strokeLineCap="round" android:strokeLineJoin="round" android:pathData="M{c1[0]:.2f},{c1[1]:.2f} L{c2[0]:.2f},{c2[1]:.2f} L{c3[0]:.2f},{c3[1]:.2f}" />',
    ]

    fg_xml = (
        '<?xml version="1.0" encoding="utf-8"?>\n'
        '<vector xmlns:android="http://schemas.android.com/apk/res/android"\n'
        '    android:width="108dp"\n'
        '    android:height="108dp"\n'
        '    android:viewportWidth="108"\n'
        '    android:viewportHeight="108">\n'
        + "\n".join(fg_parts)
        + "\n</vector>\n"
    )
    return bg_xml, fg_xml


def main() -> None:
    icons_dir = REPO_ROOT / "web" / "static" / "icons"
    docs_img_dir = REPO_ROOT / "docs" / "images"
    android_draw_dir = REPO_ROOT / "android" / "app" / "src" / "main" / "res" / "drawable"
    for d in (icons_dir, docs_img_dir, android_draw_dir):
        d.mkdir(parents=True, exist_ok=True)

    icon_svg = build_icon_svg(maskable=False)
    maskable_svg = build_icon_svg(maskable=True)
    logo_svg = build_logo_svg()
    social_svg = build_social_preview_svg()
    bg_xml, fg_xml = build_android_vector_drawables()

    (icons_dir / "icon.svg").write_text(icon_svg, encoding="utf-8")
    (docs_img_dir / "icon.svg").write_text(icon_svg, encoding="utf-8")
    (docs_img_dir / "icon-maskable.svg").write_text(maskable_svg, encoding="utf-8")
    (docs_img_dir / "logo.svg").write_text(logo_svg, encoding="utf-8")
    (docs_img_dir / "social_preview.svg").write_text(social_svg, encoding="utf-8")
    (android_draw_dir / "ic_launcher_background.xml").write_text(bg_xml, encoding="utf-8")
    (android_draw_dir / "ic_launcher_foreground.xml").write_text(fg_xml, encoding="utf-8")
    print("Generated SVGs and Android VectorDrawables successfully.")


if __name__ == "__main__":
    main()
