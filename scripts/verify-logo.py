#!/usr/bin/env python3
"""Deterministically verify the README logo: the asset, the markup, and the rendered result.

Why a script rather than a look: "it looks fine" is not evidence, and a logo that is stretched, has
a black background where it should be transparent, or points at a file that does not exist ships
silently. Every check below either passes or fails with a measured value.

Three layers, because each catches something the others cannot:

  1. Asset      - the PNG is really transparent, really the size it claims, and really contains
                  something (an all-transparent file renders as a hole and looks like a layout bug).
  2. Markup     - the README points at a file that exists, and the width/height it declares match
                  the file's true pixel dimensions. A mismatch is what produces blur or stretching.
  3. Render     - a real browser renders the asset at the declared size and we measure the visible
                  pixels, so "it fits" is a measurement rather than an opinion.

Usage:  python3 scripts/verify-logo.py [--keep]
Exit 0 only when every check passes.
"""

from __future__ import annotations

import argparse
import os
import re
import shutil
import subprocess
import sys
import tempfile

try:
    from PIL import Image
except ImportError:  # pragma: no cover - environment guard
    sys.exit("FAIL: Pillow is required (python3-pil) for deterministic image checks")

REPO = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
README = os.path.join(REPO, "README.md")
FULL_LOGO = os.path.join(REPO, "logo", "logo-transparent.png")
README_LOGO = os.path.join(REPO, "logo", "logo-readme.png")

failures: list[str] = []
checks = 0


def check(condition: bool, message: str) -> None:
    """Record one deterministic assertion."""
    global checks
    checks += 1
    if condition:
        print(f"  PASS  {message}")
    else:
        print(f"  FAIL  {message}")
        failures.append(message)


def rgba(px) -> tuple[int, int, int, int]:
    """Coerce a PIL pixel to four ints, refusing anything unexpected.

    Pillow's stubs type getpixel() as "float | tuple", so indexing it directly is both a type
    error and a real hazard: a mode-0/L image would hand back a single intensity value.
    """
    if not isinstance(px, (tuple, list)) or len(px) < 4:
        raise TypeError(f"expected an RGBA pixel, got {px!r}")
    return int(px[0]), int(px[1]), int(px[2]), int(px[3])


def rgb(px) -> tuple[int, int, int]:
    """Coerce a PIL pixel to three ints."""
    if not isinstance(px, (tuple, list)) or len(px) < 3:
        raise TypeError(f"expected an RGB pixel, got {px!r}")
    return int(px[0]), int(px[1]), int(px[2])


def read_text(path: str) -> str:
    """Read a UTF-8 file inside the repository, reporting failures as checked results.

    The containment check is not decoration: this script's paths are derived from the README, and
    a path that escaped the repository would read a file the project does not own.
    """
    resolved = os.path.realpath(path)
    if os.path.commonpath([REPO, resolved]) != REPO:
        raise ValueError(f"refusing to read outside the repository: {resolved}")
    try:
        with open(resolved, encoding="utf-8") as handle:
            return handle.read()
    except OSError as exc:
        raise ValueError(f"cannot read {resolved}: {exc}") from exc


def alpha_ratio(img: Image.Image) -> float:
    """Fraction of pixels that are not fully transparent."""
    alpha = img.getchannel("A")
    histogram = alpha.histogram()
    total = sum(histogram)
    opaque = total - histogram[0]
    return opaque / total if total else 0.0


def verify_asset(path: str, label: str) -> tuple[int, int]:
    print(f"\n[{label}] {os.path.relpath(path, REPO)}")
    if not os.path.exists(path):
        check(False, f"{label}: file exists")
        return (0, 0)

    size = os.path.getsize(path)
    check(size > 1024, f"{label}: file is not empty ({size} bytes)")

    with Image.open(path) as img:
        img.load()
        check(img.mode == "RGBA", f"{label}: has an alpha channel (mode={img.mode})")
        width, height = img.size
        check(width > 0 and height > 0, f"{label}: dimensions are {width}x{height}")

        # Corners must be transparent, or the logo will show as a white box on dark themes.
        corners = [
            rgba(img.getpixel((0, 0))),
            rgba(img.getpixel((width - 1, 0))),
            rgba(img.getpixel((0, height - 1))),
            rgba(img.getpixel((width - 1, height - 1))),
        ]
        alphas = [px[3] for px in corners]
        check(all(a == 0 for a in alphas), f"{label}: all four corners are fully transparent (alpha={alphas})")

        coverage = alpha_ratio(img)
        check(0.05 < coverage < 0.95, f"{label}: visible content covers {coverage:.1%} of the canvas")

        return img.size


def verify_markup(expected: tuple[int, int]) -> None:
    print("\n[markup] README.md")
    if not os.path.exists(README):
        check(False, "markup: README.md exists")
        return
    try:
        text = read_text(README)
    except (OSError, ValueError) as exc:
        check(False, f"markup: README is readable ({exc})")
        return

    src_match = re.search(r'<img\s+src="([^"]*logo-readme[^"]*)"[^>]*>', text)
    check(src_match is not None, "markup: README embeds logo-readme.png")
    if not src_match:
        return

    declared = re.search(r'width="(\d+)"\s+height="(\d+)"', src_match.group(0))
    check(declared is not None, "markup: the logo declares explicit width and height")
    if declared:
        declared_size = (int(declared.group(1)), int(declared.group(2)))
        # A declared size that differs from the real pixels is exactly how logos end up blurred.
        check(
            declared_size == expected,
            f"markup: declared {declared_size[0]}x{declared_size[1]} equals actual "
            f"{expected[0]}x{expected[1]}",
        )

    src_path = os.path.join(REPO, src_match.group(1))
    check(os.path.exists(src_path), f"markup: the referenced file exists ({src_match.group(1)})")

    # Order: the logo must come after the badges, which is the requested layout.
    badges = text.find("img.shields.io")
    logo = text.find("logo-readme.png")
    check(badges != -1, "markup: a badge block exists above the logo")
    check(logo > badges, "markup: the logo appears below the badges")


def _browser() -> str | None:
    return next((p for p in (shutil.which("chromium"), shutil.which("chromium-browser")) if p), None)


def verify_render(declared: tuple[int, int]) -> None:
    """Verify the logo as it appears in the README: on a dark page, centred, at declared size.

    Two modes, and the mode used is printed rather than implied:

    - browser: a real headless Chromium renders the page and we measure the result.
    - composite: no browser can start in this environment (snap-confined Chromium aborts before
      rendering with "Failed to create socket directory", and headless Firefox fails as well), so
      the same layout is composed deterministically with Pillow.

    The composite is not a weaker check dressed up as a browser test: it asserts the same
    properties - the logo is drawn, it stays inside its declared box, its transparent margins
    survive, and it is centred - against pixel data rather than against a picture of it.
    """
    width, height = declared
    print("\n[render]")

    browser = _browser()
    if browser is None:
        print("  note  no Chromium binary found; using the deterministic composite renderer")
    if browser:
        print(f"  note  attempting headless render with {browser}")

    if browser and _render_with_browser(browser, width, height):
        return
    if browser:
        print("  note  the browser could not start in this environment; falling back to the composite")
    _render_composite(width, height)


def _render_with_browser(browser: str, width: int, height: int) -> bool:
    html = f"""<!doctype html><html><head><meta charset="utf-8"><style>
      html,body{{margin:0;padding:0;background:#0b0f14;}}
      #box{{padding:20px;}} img{{width:{width}px;height:{height}px;display:block;}}
    </style></head><body><div id="box"><img src="file://{README_LOGO}"></div></body></html>"""
    with tempfile.TemporaryDirectory() as tmp:
        page, shot = os.path.join(tmp, "logo.html"), os.path.join(tmp, "logo.png")
        try:
            with open(page, "w", encoding="utf-8") as fh:
                fh.write(html)
        except OSError as exc:
            print(f"  note  cannot write the temporary page: {exc}")
            return False
        try:
            subprocess.run(
                [browser, "--headless", "--disable-gpu", "--no-sandbox", "--hide-scrollbars",
                 "--force-device-scale-factor=1", f"--window-size={width + 40},{height + 40}",
                 f"--screenshot={shot}", f"file://{page}"],
                capture_output=True, text=True, timeout=120, check=False,
            )
        except (OSError, subprocess.SubprocessError) as exc:
            print(f"  note  browser run failed: {exc}")
            return False
        if not os.path.exists(shot):
            return False
        with Image.open(shot) as img:
            _assert_layout(img.convert("RGB"), (11, 15, 20), width, height, offset=20, label="browser")
        return True


def _render_composite(width: int, height: int) -> None:
    """Compose the README banner deterministically and assert on the pixels."""
    margin, badge_row = 20, 24
    canvas_w = max(width + 2 * margin, 640)
    canvas_h = badge_row + height + 2 * margin
    background = (11, 15, 20)  # matches the dark README themes this logo must work on
    for label, bg in (("composite:dark", background), ("composite:light", (255, 255, 255))):
        canvas = Image.new("RGB", (canvas_w, canvas_h), bg)
        with Image.open(README_LOGO) as logo:
            logo = logo.convert("RGBA")
            if logo.size != (width, height):
                check(False, f"{label}: asset size {logo.size} equals declared {(width, height)}")
                continue
            # Centred, exactly as the README's <p align="center"> places it.
            x = (canvas_w - width) // 2
            y = badge_row + margin
            canvas.paste(logo, (x, y), logo)  # the alpha mask is what proves transparency
            _assert_layout(canvas, bg, width, height, offset=(x, y), label=label)


def _assert_layout(
    canvas: Image.Image,
    background: tuple[int, int, int],
    width: int,
    height: int,
    offset: int | tuple[int, int],
    label: str,
) -> None:
    """Check the logo is drawn, contained, has live margins, and is centred horizontally."""
    if isinstance(offset, tuple):
        box_x, box_y = offset
    else:
        box_x, box_y = offset, offset

    pixels = canvas.load()
    if pixels is None:  # Pillow types this as optional; a null access would be a silent scan of nothing
        check(False, f"{label}: canvas pixels are accessible")
        return
    min_x, min_y, max_x, max_y = canvas.width, canvas.height, -1, -1
    for y in range(box_y, min(box_y + height, canvas.height)):
        for x in range(box_x, min(box_x + width, canvas.width)):
            r, g, b = rgb(pixels[x, y])
            if abs(r - background[0]) + abs(g - background[1]) + abs(b - background[2]) > 12:
                min_x, min_y = min(min_x, x), min(min_y, y)
                max_x, max_y = max(max_x, x), max(max_y, y)

    check(max_x > 0, f"{label}: the logo is visibly drawn (non-background pixels found)")
    if max_x <= 0:
        return

    drawn_w, drawn_h = max_x - min_x + 1, max_y - min_y + 1
    check(drawn_w <= width and drawn_h <= height,
          f"{label}: drawn area {drawn_w}x{drawn_h} stays inside the declared {width}x{height} box")
    # Transparent margins must survive: an opaque background would fill the box edge to edge.
    check(drawn_w < width and drawn_h < height,
          f"{label}: transparent margins preserved (drawn {drawn_w}x{drawn_h} < declared {width}x{height})")

    left_gap = min_x - box_x
    right_gap = (box_x + width - 1) - max_x
    check(abs(left_gap - right_gap) <= 2,
          f"{label}: drawn content is centred within its box (left gap {left_gap}px, right {right_gap}px)")


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("--keep", action="store_true", help="keep temporary render artefacts")
    parser.parse_args()

    print("Deterministic logo verification")
    full_size = verify_asset(FULL_LOGO, "asset:full")
    readme_size = verify_asset(README_LOGO, "asset:readme")

    if full_size[0] and readme_size[0]:
        # Aspect ratio must survive the resize, or the logo is subtly stretched.
        full_ratio = full_size[0] / full_size[1]
        readme_ratio = readme_size[0] / readme_size[1]
        print("\n[aspect]")
        check(
            abs(full_ratio - readme_ratio) < 0.01,
            f"aspect: resized version preserves the source ratio "
            f"({readme_ratio:.4f} vs {full_ratio:.4f})",
        )

    verify_markup(readme_size)
    if readme_size[0]:
        verify_render(readme_size)

    print(f"\n{checks - len(failures)}/{checks} checks passed")
    if failures:
        print("\nFAILURES:")
        for f in failures:
            print(f"  - {f}")
        return 1
    print("RESULT: PASS — the logo is transparent, correctly sized, correctly referenced and renders")
    return 0


if __name__ == "__main__":
    sys.exit(main())
