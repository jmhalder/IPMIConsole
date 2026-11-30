#!/usr/bin/env python3
"""Build the Windows icon resource for IPMI Console.

Reads assets/app-icon.png (square, transparent) and writes:
  assets/app-icon.ico                        multi-size icon (for reference)
  cmd/beefkvm/rsrc_windows_{amd64,386,arm64}.syso
      COFF objects with an RT_GROUP_ICON (ID 1) + RT_ICON resources, which
      `go build` links into the .exe automatically (Explorer/taskbar icon;
      the windows load it with LoadIcon(hInstance, 1)).

Needs Pillow. Run from the repo root:  python3 tools/mksyso.py
"""
import io, os, struct, sys
from PIL import Image

SIZES = [256, 128, 64, 48, 40, 32, 24, 20, 16]
ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def bmp_icon(img):
    """32-bit BGRA DIB + AND mask, as stored in RT_ICON / .ico."""
    w, h = img.size
    px = img.tobytes("raw", "BGRA")
    rows = [px[y * w * 4:(y + 1) * w * 4] for y in range(h)]
    xor = b"".join(reversed(rows))  # bottom-up
    stride = ((w + 31) // 32) * 4
    alpha = img.getchannel("A").tobytes()
    mask = bytearray()
    for y in reversed(range(h)):
        row = bytearray(stride)
        for x in range(w):
            if alpha[y * w + x] == 0:
                row[x // 8] |= 0x80 >> (x % 8)
        mask += row
    hdr = struct.pack("<IiiHHIIiiII", 40, w, h * 2, 1, 32, 0, len(xor) + len(mask), 0, 0, 0, 0)
    return hdr + xor + bytes(mask)


def images(master):
    out = []
    for s in SIZES:
        im = master.resize((s, s), Image.LANCZOS)
        if s >= 256:
            b = io.BytesIO(); im.save(b, "PNG", optimize=True); data = b.getvalue()
        else:
            data = bmp_icon(im)
        out.append((s, data))
    return out


def write_ico(path, imgs):
    hdr = struct.pack("<HHH", 0, 1, len(imgs))
    off = 6 + 16 * len(imgs)
    entries, blobs = b"", b""
    for s, data in imgs:
        d = 0 if s >= 256 else s
        entries += struct.pack("<BBBBHHII", d, d, 0, 0, 1, 32, len(data), off + len(blobs))
        blobs += data
    open(path, "wb").write(hdr + entries + blobs)


def group_icon(imgs):
    b = struct.pack("<HHH", 0, 1, len(imgs))
    for i, (s, data) in enumerate(imgs):
        d = 0 if s >= 256 else s
        b += struct.pack("<BBBBHHIH", d, d, 0, 0, 1, 32, len(data), i + 1)
    return b


def rsrc_section(resources):
    """resources: {type_id: {name_id: bytes}} → (section bytes, reloc offsets).

    Standard 3-level resource tree (type → id → language 0x0409). Directory
    offsets are section-relative; each data entry's OffsetToData gets an
    ADDR32NB relocation so the linker turns it into an RVA.
    """
    LANG = 0x0409
    types = sorted(resources)
    # Layout: root dir, type dirs, name dirs, lang dirs, data entries, blobs.
    def dir_size(n): return 16 + 8 * n
    pos = dir_size(len(types))
    type_dir_off = {}
    for t in types:
        type_dir_off[t] = pos; pos += dir_size(len(resources[t]))
    lang_dir_off = {}
    for t in types:
        for n in sorted(resources[t]):
            lang_dir_off[(t, n)] = pos; pos += dir_size(1)
    data_entry_off = {}
    for t in types:
        for n in sorted(resources[t]):
            data_entry_off[(t, n)] = pos; pos += 16
    blob_off = {}
    for t in types:
        for n in sorted(resources[t]):
            pos = (pos + 7) & ~7
            blob_off[(t, n)] = pos; pos += len(resources[t][n])
    size = (pos + 7) & ~7
    buf = bytearray(size)
    relocs = []

    def put_dir(off, entries):  # entries: [(id, target, is_dir)]
        struct.pack_into("<IIHHHH", buf, off, 0, 0, 0, 0, 0, len(entries))
        for i, (eid, target, is_dir) in enumerate(entries):
            struct.pack_into("<II", buf, off + 16 + 8 * i, eid, target | (0x80000000 if is_dir else 0))

    put_dir(0, [(t, type_dir_off[t], True) for t in types])
    for t in types:
        put_dir(type_dir_off[t], [(n, lang_dir_off[(t, n)], True) for n in sorted(resources[t])])
        for n in sorted(resources[t]):
            put_dir(lang_dir_off[(t, n)], [(LANG, data_entry_off[(t, n)], False)])
            de = data_entry_off[(t, n)]
            struct.pack_into("<IIII", buf, de, blob_off[(t, n)], len(resources[t][n]), 0, 0)
            relocs.append(de)  # OffsetToData → RVA
            buf[blob_off[(t, n)]:blob_off[(t, n)] + len(resources[t][n])] = resources[t][n]
    return bytes(buf), relocs


MACHINES = {  # GOARCH: (IMAGE_FILE_MACHINE, ADDR32NB relocation type)
    "amd64": (0x8664, 0x0003),
    "386": (0x014C, 0x0007),
    "arm64": (0xAA64, 0x0002),
}


def coff(machine, reloc_type, data, relocs):
    nrel = len(relocs)
    raw_off = 20 + 40
    rel_off = raw_off + len(data)
    sym_off = rel_off + 10 * nrel
    out = struct.pack("<HHIIIHH", machine, 1, 0, sym_off, 1, 0, 0)
    out += struct.pack("<8sIIIIIIHHI", b".rsrc", 0, 0, len(data), raw_off, rel_off, 0, nrel, 0, 0x40000040)
    out += data
    for r in relocs:
        out += struct.pack("<IIH", r, 0, reloc_type)
    out += struct.pack("<8sIhHBB", b".rsrc", 0, 1, 0, 3, 0)  # section symbol, IMAGE_SYM_CLASS_STATIC
    out += struct.pack("<I", 4)  # empty string table
    return out


def main():
    master = Image.open(os.path.join(ROOT, "assets", "app-icon.png")).convert("RGBA")
    imgs = images(master)
    write_ico(os.path.join(ROOT, "assets", "app-icon.ico"), imgs)
    res = {3: {i + 1: data for i, (_, data) in enumerate(imgs)}, 14: {1: group_icon(imgs)}}
    data, relocs = rsrc_section(res)
    for goarch, (machine, rtype) in MACHINES.items():
        p = os.path.join(ROOT, "cmd", "beefkvm", f"rsrc_windows_{goarch}.syso")
        open(p, "wb").write(coff(machine, rtype, data, relocs))
        print("wrote", os.path.relpath(p, ROOT), len(data), "bytes of resources")


if __name__ == "__main__":
    sys.exit(main())
