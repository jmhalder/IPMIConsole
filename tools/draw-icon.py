#!/usr/bin/env python3
"""Draw assets/app-icon.png, the IPMI Console app icon (a monitor showing a
terminal prompt). Then run tools/mksyso.py to rebuild the Windows resources.

Needs Pillow. Run from anywhere:  python3 tools/draw-icon.py
"""
import os
from PIL import Image, ImageDraw

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OUT = os.path.join(ROOT, "assets", "app-icon.png")

S = 2048  # supersampled canvas; the saved master is 1024x1024
k = S / 1024
im = Image.new("RGBA", (S, S), (0, 0, 0, 0))
d = ImageDraw.Draw(im)


def R(x0, y0, x1, y1):
    return [x0 * k, y0 * k, x1 * k, y1 * k]


# stand
d.rounded_rectangle(R(432, 780, 592, 880), radius=10 * k, fill=(52, 60, 72, 255))
d.rounded_rectangle(R(300, 860, 724, 930), radius=35 * k, fill=(66, 76, 90, 255))
# monitor body
d.rounded_rectangle(R(72, 150, 952, 800), radius=90 * k, fill=(40, 46, 56, 255))
# screen with a vertical blue gradient
sw, sh = int(800 * k), int(570 * k)
scr = Image.new("RGBA", (sw, sh))
sd = ImageDraw.Draw(scr)
for y in range(sh):
    t = y / sh
    sd.line([(0, y), (sw, y)], fill=(int(18 - 8 * t), int(120 - 42 * t), int(215 - 55 * t), 255))
mask = Image.new("L", (sw, sh), 0)
ImageDraw.Draw(mask).rounded_rectangle([0, 0, sw - 1, sh - 1], radius=48 * k, fill=255)
im.paste(scr, (int(112 * k), int(190 * k)), mask)
# prompt: ">" chevron with round ends, then the "_" cursor
w = 74 * k
white = (255, 255, 255, 255)
pts = [(250, 330), (430, 465), (250, 600)]
d.line([(x * k, y * k) for x, y in pts], fill=white, width=int(w), joint="curve")
for x, y in pts:
    d.ellipse([x * k - w / 2, y * k - w / 2, x * k + w / 2, y * k + w / 2], fill=white)
d.rounded_rectangle(R(500, 560, 760, 634), radius=37 * k, fill=white)

im.resize((1024, 1024), Image.LANCZOS).save(OUT)
