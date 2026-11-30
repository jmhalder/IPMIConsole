# IPMI Console

A native Windows remote console for Avocent/MergePoint-based BMCs, built for the **Gigabyte MD90-FS0** (ASPEED AST2400). It replaces the BMC's Java Web Start clients (`kvm.jnlp` and `virtualmedia.jnlp`) with one small `.exe`: no Java, no browser, and no hard-coded hosts or passwords.

- Save as many BMCs as you like and open several consoles side by side.
- KVM: video that follows the host's resolution, keyboard (including Win/Alt+Tab capture), mouse, and clipboard typing.
- Virtual media: mount ISO, USB and floppy images straight from your disk. Nothing is uploaded or copied.
- Power control and boot device over IPMI.
- Passwords stay in Windows Credential Manager, and the BMC's certificate is pinned on first use.
- Light and dark themes that follow Windows.

This is an unofficial project, not affiliated with or endorsed by Gigabyte, Avocent, Vertiv or ASPEED. Those names are used only to identify the hardware it talks to. It's built on [beefkvm](https://github.com/zheng1/beefkvm) (MIT), a pure-Go implementation of Avocent's KVM protocol, and adds a native Win32 interface and fixes for the MD90-FS0.

## Download

Get `IPMIConsole.exe` from the [latest release](../../releases/latest) and run it. Nothing is installed. Settings live in `%APPDATA%\IPMIConsole`.

The executable isn't code-signed, so Windows SmartScreen may warn on first run. Choose **More info → Run anyway**, or build it yourself (below).

## Build from source

You need Windows 10 or 11 and Go 1.26 or newer.

1. Install Go: `winget install GoLang.Go`, then open a **new** terminal.
2. Clone the repo and run the build script:

   ```bat
   git clone https://github.com/jmhalder/IPMIConsole.git
   cd IPMIConsole
   build.bat
   ```

   An older Go downloads the right toolchain automatically (`GOTOOLCHAIN=auto`).

That produces two files in the repo folder:

- `IPMIConsole.exe`: the normal app.
- `IPMIConsole-debug.exe`: the same app built as a console program, for the command-line mode.

To build by hand instead:

```bat
set CGO_ENABLED=0
go build -trimpath -ldflags "-H=windowsgui -s -w" -o IPMIConsole.exe ./cmd/beefkvm
```

No C compiler or other tools are needed. The app icon comes from the precompiled `cmd/beefkvm/rsrc_windows_*.syso` files, which `go build` links automatically. To change the icon, edit `assets/app-icon.png` (or `tools/draw-icon.py`, which draws it), then run `python tools/mksyso.py`; it needs Pillow.

The code also builds on Linux and macOS. There it runs the original beefkvm browser interface.

## Use

### Connections window

1. Run `IPMIConsole.exe`.
2. Enter a name, the BMC's address, the username and the password. **New** adds another connection.
3. Optionally tick **Remember password**. It's stored in **Windows Credential Manager** (*Control Panel → Credential Manager → Windows Credentials*, entries starting `IPMIConsole/`), never in a file.
4. **IPMI login** controls power, boot device and status. It can use the console login, a separate IPMI login, or be off.
5. **Media encryption** sets how the virtual-media connection is protected. The BMC's small CPU spends much of a transfer decrypting, so less encryption means faster images:
   - **Normal** (default) uses the strongest cipher the BMC picks (AES-256).
   - **Fast** offers lighter ciphers first (RC4, then AES-128). The login stays encrypted and the certificate is still checked.
   - **None** asks for an unencrypted connection, a mode the BMC's own Java client supports. It's the fastest, but the BMC username and password cross the network unencrypted each time you mount media, so use it only on a network you trust.

   If the BMC refuses Fast or None, the app uses Normal. The log shows which was used. The video/keyboard connection is always encrypted normally.
6. Click **Connect**, press Enter, or double-click the connection. On the first connection you're shown the BMC's certificate fingerprint to confirm. After that the app refuses to connect if the certificate changes.

**Theme** (bottom left) follows the Windows light/dark setting by default. You can also pick Light or Dark.

While a console is open, **Connect** becomes **Show console**, and **Disconnect** ends that session. Closing the Connections window leaves open consoles running.

### Console window

- **Power:** On, Shut down (ACPI), Reset, Power cycle, Power off (hard), and **Next boot from** (PXE, CD/DVD, hard disk, BIOS setup). Disruptive actions ask first.
- **Keyboard:**
  - **Send** Ctrl+Alt+Del, Alt+Tab, Alt+F4, the Windows key, Ctrl+Esc, Print Screen, Ctrl+Alt+Backspace and Ctrl+Alt+F1–F7.
  - **Type clipboard text** types the clipboard's text on the server.
  - **Capture Windows key, Alt+Tab, Alt+Esc, Ctrl+Esc** is on by default. While the console is the active window, those keys go to the server, so click another window with the mouse to switch away.
  - Ctrl+Alt+Del can't be intercepted by any Windows program, so use the menu item for it.
- **Media:** mount a CD/DVD, USB disk or floppy image with the normal file dialog. USB and floppy images are write-protected unless you choose a **writable** entry. **Recent images** remounts in one click.
- **View:**
  - **Fit to window** (default) scales the screen to the window, keeping the aspect ratio. **Actual size** uses whole-number scaling.
  - **Refresh screen** asks the BMC to repaint.
  - **Open log** shows this connection's log.
  - **Theme** sets light or dark.

The BMC allows **one console session at a time**. If a console keeps showing "Reconnecting…", check that another IPMI Console window, a Java client or the BMC web page's console isn't already connected.

### Where things live

| What | Where |
|---|---|
| Saved connections (no passwords) | `%APPDATA%\IPMIConsole\connections.json` |
| Passwords | Windows Credential Manager, `IPMIConsole/<id>/bmc` and `/ipmi` |
| Settings and recent images | `%APPDATA%\IPMIConsole\*.json` |
| Logs, one per connection | `%APPDATA%\IPMIConsole\logs\` |

Network access needed to each BMC: **TCP 2068** (KVM and virtual media) and **UDP 623** (IPMI).

### Command line

`IPMIConsole.exe --web` starts the browser-based manager from beefkvm instead of the native window. The debug build also takes beefkvm's original flags:

```
IPMIConsole-debug.exe --host 10.0.0.5 --user admin --pass ... --pin <sha256>
```

That serves the browser console on `127.0.0.1:8080`.

## Status

Tested on one Gigabyte MD90-FS0 (AST2400, BMC firmware with KVM protocol v2.34).

| Area | Status |
|---|---|
| Login, TLS and certificate pinning | Working |
| Video, including BIOS and boot modes and resolution changes | Working |
| Keyboard, power control, power status | Working |
| Connections window, native console, dark mode | Working |
| Virtual media (CD/USB/floppy) | Rewritten to match the Avocent client's protocol; awaiting a full hardware test |
| Mouse | Implemented, not fully verified |
| Text-mode (VGA text) video | Not implemented; the BMC normally sends pixels |

If something doesn't work, open the connection's log (**View → Open log**) and include it in an issue. **Remove hostnames and passwords from it first.**

## Security

- If you used the Java clients, delete the `.jnlp` files and change the BMC password: those files contain it in plain text.
- The native app opens no network ports. `--web` listens on `127.0.0.1` only, with a random per-run token.
- **Media encryption: None** sends the BMC login in the clear along with the image data. Fast and Normal keep it encrypted.
- The BMC only speaks TLS 1.0 with a self-signed certificate. Certificate pinning is the real protection, so don't accept a "certificate has changed" warning unless you know why it changed.

## Docs

- [docs/avocent-protocol-notes.md](docs/avocent-protocol-notes.md): virtual media and video details learned from the Avocent client, as implemented here.
- [docs/apcp-protocol.md](docs/apcp-protocol.md): beefkvm's description of the APCP/AVPT wire protocol.
- [docs/beefkvm-README.md](docs/beefkvm-README.md): the upstream beefkvm README.

## License

MIT. See [LICENSE](LICENSE). IPMI Console is based on beefkvm, © Zhengyi Lai. The app icon is original to this project. No vendor code, JARs or firmware are included.
