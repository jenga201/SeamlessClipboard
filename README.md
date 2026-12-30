# Seamless Clipboard

Copy on one computer, paste on another, with nothing to click. For two or more computers with Windows or Linux, on
one local network. No server, no account, no cloud.

**Status:** early. Text, formatted text and images of any size work. Files and folders are planned, not built.

## How it works

1. You copy. The program tells all your other computers: "I am the live one", with the formats and their sizes. Content
   up to 1 MB goes along at once.
2. Each computer puts that content on its own clipboard.
3. You paste. Longer content comes from the live computer at that moment, and only in the format that the application
   asks for.

The latest copy wins, on every computer. After sleep or a network break, the computers connect again and agree on the
latest copy.

- **Nothing is filtered.** Passwords are shared like all other content.
- **A cleared clipboard stays local.** Password managers clear the clipboard after a while. That clears it on one
  computer only: a password stays on the clipboard of the others until the next copy.
- **If the live computer is off**, content up to 1 MB still pastes. A paste of longer content stays empty after at most
  about 5 seconds.
- **Files that you copy** stay on that computer for now, also image files that you copy in a file manager.

| Format | Between computers | Linux | Windows |
|---|---|---|---|
| Plain text | UTF-8 | all usual types | `CF_UNICODETEXT` |
| Formatted text | HTML and RTF | `text/html`, `text/rtf` | `HTML Format`, `Rich Text Format` |
| Image | PNG, no quality loss | `image/png`. An application that only has JPEG, BMP or GIF: changed to PNG | `PNG` and bitmaps |

Formats that only one application understands stay on that computer. An old Windows application that has no transparency
gets the image on white.

## Install

For x86-64 computers. It installs for your user only and needs no administrator. It starts now and at each login.

**Windows**, in PowerShell:

```
irm https://github.com/jenga201/SeamlessClipboard/releases/latest/download/install.ps1 | iex
```

**Linux**, in a terminal on the desktop:

```
curl -fsSL https://github.com/jenga201/SeamlessClipboard/releases/latest/download/install.sh | sh
```

Then, on each computer:

1. The command prints the path of the config file and the fingerprint of the computer.
2. Add all other computers to the config file, with their fingerprints. The program sees the change by itself.
3. If Windows asks whether the program can use the network, allow it for private networks. It asks only on a computer
   that listens.

```json
{
  "listen": "192.168.1.10:7719",
  "inline_limit": 1048576,
  "peers": [
    {"name": "laptop", "address": "192.168.1.11:7719", "fingerprint": "64 hexadecimal digits"}
  ]
}
```

| Setting | Meaning |
|---|---|
| `listen` | Address of this computer. Leave it empty if this computer only connects to others, for example behind a closed firewall |
| `inline_limit` | Content up to this many bytes goes to all computers at once, the smallest formats first. At most 16 MB |
| `address` | Address of the other computer. Leave it empty if only the other computer can connect |
| `auto_update` | `false` turns automatic updates off |

Turn off other tools that share the clipboard, such as the clipboard plugin of KDE Connect.

| | Windows | Linux |
|---|---|---|
| Program | `%LOCALAPPDATA%\SeamlessClipboard` | `~/.local/bin/seamless-clipboard` |
| Log, at most 2 MB | the same folder, `log.txt` | `~/.local/state/seamless-clipboard/log.txt` |
| Start at login | registry, `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` | `~/.config/autostart` |
| Config and key | `%APPDATA%\seamless-clipboard` | `~/.config/seamless-clipboard` |

Sway and other window managers without autostart: run `seamless-clipboard start` from their config.

**Uninstall:** run `seamless-clipboard uninstall`, with the full path of the program. The key and the config stay.

## Updates

The program asks GitHub for a new version at each start and once a day.

- Each release is signed. The program refuses a file without the right signature, and any version that is not newer.
- It counts the day by the clock, so a computer that slept asks soon after it wakes up.
- It waits for running transfers, at most 30 seconds, and then starts the new version. That takes about a second. The
  clipboard goes on as before.
- If the new version ends in its first minute, the old version comes back. The broken one is not tried again.

This is the only contact with the internet. GitHub sees the address of your network, as for every download. The
first installation is not checked with the signature: it trusts GitHub.

## Build it yourself

This makes the programs for Linux and Windows in `bin/`. They have no version and do not update themselves.

```
docker run --rm -u $(id -u):$(id -g) -e HOME=/tmp -e CGO_ENABLED=0 -v "$PWD":/src -w /src golang:1.27-alpine \
    sh -c 'go build -trimpath -o bin/ ./cmd/... && GOOS=windows go build -trimpath -o bin/ ./cmd/...'
```

A fork that wants its own updates needs its own signing key, and its own address in `scripts/build.sh`,
`scripts/release.sh` and `cmd/seamless-clipboard/start.go`. `go run ./cmd/release -key <file> new-key` makes the key.
Keep it off GitHub, and keep a backup: without it, every computer needs a new installation by hand.

## Network traffic

The program sends short content to all computers. It sends longer content only to a computer where something asks for
it. That is normally a paste, but some desktops ask as soon as there is new content, because they keep a copy for
the time after an application closes, or for a clipboard history. The program cannot tell this from a paste.

| Who asks without a paste | For what | State |
|---|---|---|
| GNOME | Text of any size. It keeps at most 4 MB, but this program gets the whole text for it | Tested, 20 MB on GNOME 50 |
| Cinnamon | Text | Tested on Cinnamon 6.4 with X11, up to 50 MB |
| GNOME | One image, if there is no text. It keeps at most 200 MB | Tested, 25 MB on GNOME 50. The limit is from its source code. The transfer stops when GNOME stops |
| KDE clipboard history (Klipper) | Text | Tested on Plasma 5.27, with short text |
| KDE clipboard history (Klipper) | Images: no, unless you change its settings | Expected, from its source code |
| Windows clipboard history (Win+V) | Content over `inline_limit` is marked so that the history leaves it out | The mark is tested, the history itself is not |
| Sway, KDE without the history, and X11 without a desktop | Nothing | Tested |

**Worst case:** the size of the content, times the number of other computers. Examples for one Windows computer and
three GNOME computers, when you copy on Windows:

| You copy | Sent at once, without a paste |
|---|---|
| A sentence | Less than 1 KB to each computer |
| 1 MB of text | 3 MB |
| 20 MB of text | 60 MB |
| A 200 MB image inside an application | 600 MB |
| A 200 MB file, or 100 GB of files (not built yet) | Only names and sizes. The content goes to the computer where you paste |

Each format is fetched once for each computer, also if you paste it several times.

## Security

- All connections use TLS 1.3. Both sides must show a key from the config of the other. A computer with another key is
  refused before any clipboard data is sent.
- The program only listens on one fixed address, and only talks to private network addresses.
- On Windows, shared content is marked so that Windows does not upload it to Microsoft's cloud clipboard.
- The log has sizes and computer names, never content.
- Other programs of the same user can read the clipboard, as on every desktop.

## Local copy and paste

The program works next to the clipboard of the system and its history tools. Copy and paste between local
applications keeps working while it runs, and after it crashes. If it crashes while shared content is on the clipboard,
GNOME keeps text. On the other Linux desktops the clipboard is empty until the next copy.

While an application waits for long content from another computer, it can look frozen.

A large image takes time to change to PNG when you copy it, on Windows and for JPEG or BMP on Linux. Measured with
noise, the worst case: half a second for a 4K image of 25 MB, 5 seconds for 100 megapixels. The paste of that 4K image
from Linux to Windows took 0.1 seconds, on a virtual network inside one computer.

## Desktops

| Desktop | How it works |
|---|---|
| Windows 11 | Clipboard listener and delayed rendering |
| X11, also Cinnamon 6.4 | XFixes |
| Sway 1.9, KDE Plasma 5.27 | `wlr-data-control-unstable-v1` |
| Sway 1.11, KDE Plasma 6.6 | `ext-data-control-v1` |
| GNOME 46 and 50 on Wayland | XFixes through Xwayland. GNOME has no data-control protocol |

`clipprobe test` checks a desktop, step by step. It replaces the content of the clipboard.

## Tests

| Command | What it checks |
|---|---|
| `go test -race ./...` | Which copy wins, echo loops, reconnect, refused computers |
| `test/run.sh` | The clipboard on each Linux desktop, on Ubuntu 24.04 and 26.04, in Docker |
| `test/group.sh` | Four computers in Docker: X11, KDE and GNOME, and one with version 0.1.1 |
| `test/install.sh` | Installation, start after a crash, update, and the way back from a broken version |
| `GOOS=windows go test -c ./internal/clip` | Makes a program that tests the clipboard on Windows. It uses a clipboard of its own, not yours |

On GNOME, the tests copy and paste through the shell, not through an application window.
