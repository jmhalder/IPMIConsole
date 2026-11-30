# Avocent client protocol notes (MD90-FS0 / AST2400)

These notes cover what IPMI Console does differently from upstream beefkvm and why. They were worked out by reading the vendor's Java clients with `javap` (no vendor code is included in this repository) and checked against a Gigabyte MD90-FS0 BMC (KVM protocol v2.34).

## Transport

- TCP 2068, followed by an in-band upgrade to TLS 1.0 with a self-signed certificate. IPMI Console pins the certificate's SHA-256 on first use.
- KVM traffic uses AVPT framing (`0xBEEF` magic). Virtual media uses AVMP framing: a 10-byte header holding the magic, the length, then the message type at bytes 8–9.

## Video

- **ASPEED video (packet 134):** header bytes 4–5 are the screen height and bytes 6–7 the width. The framebuffer is resized whenever these change, which is how BIOS modes like 720×400 and 800×600 display correctly.
- **Dispatch IDs:**

| ID | Packet |
|---|---|
| 129, 130, 131, 138 | Video packet |
| 134 | ASPEED video |
| 135 | Text-mode video |
| 136 | Colour palette |
| 137 | Font table |
| 139 | RLE video |

The 0x86xx variants map the same way. Text-mode and RLE packets aren't decoded as pixels.

- **Other IDs:**

| ID | Name |
|---|---|
| 132 | Video connect status |
| 133 | Video stopped |
| 769 | Screen refresh |
| 770 | Set display area |
| 772 | Set scale mode 1:1 |
| 782 | Video enable |
| 784 | Set video parameters |
| 33280 / 33286 | Input resolution response |
| 33281 | Display resolution response |
| 33282 | Video setup data |

## Virtual media

### Slot discovery

The client sends **GET_VDISK_INFO** (0x200) with disk −1 and waits for **VDISK_INFO** (0x8200). Payload bytes 2–3 hold the slot count, followed by four bytes per slot: `{type, status, capabilities (BE16)}`.

- Slot types: 1 = removable (USB), 2 = CD/DVD, 4 = floppy, 8 = smart card. Status 0 means free.
- On the MD90-FS0 the first list is a placeholder (`{0,2,1}` ×3). The real list follows: CD `{2,0,1}`, USB `{1,0,1}`, floppy `{4,0,1}`.
- The client maps to the first free slot of the right type: CD for an ISO, removable for a disk image, or floppy for images of 2.88 MB or less when the user picks floppy.

### Mapping a CD image: VDISK_REQUEST 0x210

| Payload bytes | Field |
|---|---|
| 0–1 | disk (slot) |
| 2–5 | block size (2048) |
| 6–9 | number of blocks |
| 10 | 1 (read-only) |
| 11 | min(blocks, 255) |
| 12–13 | TOC length |
| 14+ | TOC |

For an ISO image the TOC is a fixed 20 bytes:

```
00 12 01 01  00 14 01 00 00 00 00 00  00 14 AA 00 00 11 76 E0
```

### Mapping a USB or floppy image: VDISK_REQUEST2 0x211

| Payload bytes | Field |
|---|---|
| 0–1 | disk (slot) |
| 2–5 | block size |
| 6–9 | number of blocks |
| 10 | read-only flag |
| 11 | min(blocks, 255) |
| 12–13 | cylinders |
| 14 | heads |
| 15 | sectors per track |

Geometry: heads and sectors come from the image's boot sector (BPB offsets 0x18 and 0x1A) when they're valid, otherwise 255/63. Cylinders = blocks / (heads × sectors). Images over 8 GB use 16383/16/63. Standard floppy sizes use their fixed geometry.

### Messages

- **Client → BMC:**
  - 0x200 GET_VDISK_INFO
  - 0x210 / 0x211 map
  - 0x220 release
  - 0x300 read data
  - 0x410 client status (0 OK, 2 error, 3 denied)
  - 0x120 preempt response
- **BMC → client:**
  - 0x8200 VDISK_INFO
  - 0x8410 DEVICE_STATUS
  - 0x8300 read request
  - 0x8310 write request
  - 0x8110 disconnect
  - 0x8240 release mapping
  - 0x8430 config option
- **DEVICE_STATUS codes:**
  - 2: read failed
  - 4: USB not connected
  - 5: drive already attached
  - 6: unknown drive
  - 8: mapping failed
  - 9: seen on the MD90-FS0, but not in the Java client's table

### Differences from upstream beefkvm

Upstream beefkvm had five differences from the Java client:

- It put the block count in the block-size field.
- It sent the file name where the TOC belongs.
- It always used slot 0.
- It always used 0x210, even for USB and floppy images.
- It re-sent the mapping request on every VDISK_INFO.

On the MD90-FS0 the BMC then answered "drive already attached" (5), followed by status 9, and never read the image. IPMI Console follows the Java client's sequence instead.
